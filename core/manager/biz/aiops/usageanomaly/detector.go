// Package usageanomaly is the AI cost-anomaly detector over the usage
// ledger (ai-observability 4.6): it compares the rolling current
// window's cost against a trailing baseline and records an alert when
// the jump crosses a threshold.
//
// The detector is a pure evaluation like usagebudget: no goroutine, no
// ticker, no state between calls. EvaluateOnce is one pass the
// composition root's loop calls on its own clock. An alert goes through
// the same alert.Usecase.RecordFiring path the budget evaluator and the
// scheduler-missed rule use, so the existing notify / acknowledge /
// resolve / silence loop owns it (D6: 不新建执行器).
//
// What "anomalous" means (the whole rule, no hidden knobs):
//
//	current = ledger cost (reported preferred, computed fallback) over
//	          [now-Window, now)                       (default 24h)
//	baseline = mean daily cost over the BaselineDays before that window
//	           (default 7 days)
//	anomalous when baseline > 0, current >= MinCurrentCostUSD, and
//	          current / baseline >= RatioThreshold    (default 2.0)
//
// The baseline-zero case is not anomalous: a deployment's first day has
// nothing to be "a spike relative to". The MinCurrentCostUSD floor keeps
// a cent-level blip from opening an incident.
package usageanomaly

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/notify"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/alert"
	alertmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/alert"
)

const (
	// AlertRule is the incident Rule a cost-anomaly alert is recorded under.
	AlertRule = "ai_cost_anomaly"
	// AlertRunbook points at the manual section for a cost anomaly.
	AlertRunbook = "docs/operations-manual.md#ai-cost-anomaly"

	// DimensionModel and DimensionSession are the two breakdowns the
	// alert details name (突增的主要贡献模型 / 会话). They are the store's
	// TopCostContributors vocabulary, defined here so the caller and the
	// query spell them one way.
	DimensionModel   = "model"
	DimensionSession = "session"

	// Defaults for Config's zero values.
	DefaultWindow            = 24 * time.Hour
	DefaultBaselineDays      = 7
	DefaultRatioThreshold    = 2.0
	DefaultMinCurrentCostUSD = 1.0
)

// Contribution is one bucket of the top-cost breakdown (a model name or
// a session id) and its USD cost in the window.
type Contribution struct {
	Key     string  `json:"key"`
	CostUSD float64 `json:"cost_usd"`
}

// Ledger is the read-only ledger query the detector needs. Implemented
// by the aiops usage repo.
type Ledger interface {
	// CostWindow sums the ledger cost in [from, to) (reported preferred,
	// computed fallback — the ledger's own cost rule, D4).
	CostWindow(ctx context.Context, from, to time.Time) (float64, error)
	// TopCostContributors returns the largest cost buckets in [from, to)
	// for one dimension (DimensionModel | DimensionSession), cost desc.
	TopCostContributors(ctx context.Context, dimension string, from, to time.Time, limit int) ([]Contribution, error)
}

// AlertRecorder is the existing alert loop's entry point, satisfied by
// *alert.Usecase — the same shape usagebudget declares.
type AlertRecorder interface {
	RecordFiring(ctx context.Context, in alert.FiringInput) (*alert.FiringResult, error)
}

// Config tunes the detector. Zero values pick the package defaults.
type Config struct {
	// Window is the current period compared (default 24h): the rolling
	// window that ends at EvaluateOnce's now.
	Window time.Duration
	// BaselineDays is how many days before the window form the baseline
	// (default 7); the baseline is the mean daily cost over them.
	BaselineDays int
	// RatioThreshold is the multiple of the baseline that counts as a
	// spike (default 2.0 = +100%).
	RatioThreshold float64
	// MinCurrentCostUSD is the absolute floor: a current cost below it is
	// never anomalous, however large the ratio (default 1.0 USD).
	MinCurrentCostUSD float64
}

func (c Config) withDefaults() Config {
	if c.Window <= 0 {
		c.Window = DefaultWindow
	}
	if c.BaselineDays <= 0 {
		c.BaselineDays = DefaultBaselineDays
	}
	if c.RatioThreshold <= 0 {
		c.RatioThreshold = DefaultRatioThreshold
	}
	if c.MinCurrentCostUSD <= 0 {
		c.MinCurrentCostUSD = DefaultMinCurrentCostUSD
	}
	return c
}

// Result is one evaluation pass. The windows and numbers are filled even
// when not anomalous so a caller (or a test) can see what was compared.
type Result struct {
	WindowFrom   time.Time
	WindowTo     time.Time
	BaselineFrom time.Time
	BaselineTo   time.Time
	// CurrentUSD is the ledger cost in the current window.
	CurrentUSD float64
	// BaselineUSD is the mean DAILY cost over the baseline days.
	BaselineUSD float64
	// Ratio is CurrentUSD / BaselineUSD; 0 when the baseline is zero.
	Ratio float64
	// Anomalous reports whether the threshold was crossed and at least
	// one alert was recorded or attempted.
	Anomalous bool
	// Alerted is true once the alert recorder accepted the incident.
	Alerted bool
	// Skipped names why no alert could be recorded (recorder not wired).
	Skipped string
	// TopModel / TopSession are the largest contributors in the window
	// when anomalous; nil otherwise.
	TopModel   *Contribution
	TopSession *Contribution
}

// Usecase is the detector facade.
type Usecase struct {
	ledger Ledger
	alerts AlertRecorder
	cfg    Config
	log    *slog.Logger
}

// NewUsecase wires the ledger read and the threshold config. cfg zero
// values take the package defaults.
func NewUsecase(ledger Ledger, cfg Config, log *slog.Logger) *Usecase {
	if log == nil {
		log = slog.Default()
	}
	return &Usecase{ledger: ledger, cfg: cfg.withDefaults(), log: log}
}

// SetAlertRecorder attaches the alert loop. nil-safe: without it an
// anomalous pass reports Skipped and does not fail.
func (u *Usecase) SetAlertRecorder(a AlertRecorder) { u.alerts = a }

// AlertDedupeKey is the dedupe key of a cost-anomaly incident: rule plus
// the UTC date the pass ran on. The window is rolling, so every pass
// during the same day bumps the same incident (RecordFiring semantics);
// the next day opens a new one.
func AlertDedupeKey(now time.Time) string {
	return fmt.Sprintf("%s:%s", AlertRule, now.UTC().Format("2006-01-02"))
}

// EvaluateOnce runs one pass at now and returns what it compared.
func (u *Usecase) EvaluateOnce(ctx context.Context, now time.Time) (Result, error) {
	if u == nil || u.ledger == nil {
		return Result{}, nil
	}
	now = now.UTC()
	res := Result{
		WindowTo:     now,
		WindowFrom:   now.Add(-u.cfg.Window),
		BaselineTo:   now.Add(-u.cfg.Window),
		BaselineFrom: now.Add(-u.cfg.Window - time.Duration(u.cfg.BaselineDays)*24*time.Hour),
	}

	current, err := u.ledger.CostWindow(ctx, res.WindowFrom, res.WindowTo)
	if err != nil {
		return res, err
	}
	res.CurrentUSD = current
	baselineTotal, err := u.ledger.CostWindow(ctx, res.BaselineFrom, res.BaselineTo)
	if err != nil {
		return res, err
	}
	res.BaselineUSD = baselineTotal / float64(u.cfg.BaselineDays)
	if res.BaselineUSD <= 0 {
		// Nothing to compare against: a first day is not a spike.
		return res, nil
	}
	res.Ratio = res.CurrentUSD / res.BaselineUSD
	if res.CurrentUSD < u.cfg.MinCurrentCostUSD || res.Ratio < u.cfg.RatioThreshold {
		return res, nil
	}
	res.Anomalous = true

	if top, err := u.ledger.TopCostContributors(ctx, DimensionModel, res.WindowFrom, res.WindowTo, 1); err == nil && len(top) > 0 {
		res.TopModel = &top[0]
	}
	if top, err := u.ledger.TopCostContributors(ctx, DimensionSession, res.WindowFrom, res.WindowTo, 1); err == nil && len(top) > 0 {
		res.TopSession = &top[0]
	}
	alerted, skipped, aerr := u.fireAlert(ctx, now, res)
	res.Alerted, res.Skipped = alerted, skipped
	if aerr != nil {
		return res, aerr
	}
	return res, nil
}

// fireAlert records one warning incident through the alert loop.
func (u *Usecase) fireAlert(ctx context.Context, now time.Time, res Result) (bool, string, error) {
	if u.alerts == nil {
		return false, "alert_loop_not_wired", nil
	}
	summary := fmt.Sprintf("AI cost %.2f USD over the last %s is %.1fx the %d-day daily baseline (%.2f USD/day)",
		res.CurrentUSD, u.cfg.Window, res.Ratio, u.cfg.BaselineDays, res.BaselineUSD)
	desc := summary
	if res.TopModel != nil {
		desc += fmt.Sprintf("; top model %q (%.2f USD)", res.TopModel.Key, res.TopModel.CostUSD)
	}
	if res.TopSession != nil {
		desc += fmt.Sprintf("; top session %q (%.2f USD)", res.TopSession.Key, res.TopSession.CostUSD)
	}
	labels := map[string]string{
		"ratio":       fmt.Sprintf("%.2f", res.Ratio),
		"window_from": res.WindowFrom.UTC().Format(time.RFC3339),
		"window_to":   res.WindowTo.UTC().Format(time.RFC3339),
	}
	annotations := map[string]string{
		"current_usd":  fmt.Sprintf("%.4f", res.CurrentUSD),
		"baseline_usd": fmt.Sprintf("%.4f", res.BaselineUSD),
		"ratio":        fmt.Sprintf("%.2f", res.Ratio),
	}
	if res.TopModel != nil {
		annotations["top_model"] = res.TopModel.Key
	}
	if res.TopSession != nil {
		annotations["top_session"] = res.TopSession.Key
	}
	_, err := u.alerts.RecordFiring(ctx, alert.FiringInput{
		ScopeType:   alertmodel.RuleScopeGlobal,
		Scope:       "ai_cost",
		Rule:        AlertRule,
		RuleName:    "AI cost anomaly",
		Severity:    string(notify.SeverityWarning),
		OccurredAt:  now,
		DedupeKey:   AlertDedupeKey(now),
		SourceType:  alertmodel.RuleSourceBuiltin,
		Title:       "AI cost anomaly",
		Summary:     summary,
		Description: desc,
		Labels:      labels,
		Annotations: annotations,
		RunbookURL:  AlertRunbook,
	})
	if err != nil {
		return false, "", err
	}
	return true, "", nil
}
