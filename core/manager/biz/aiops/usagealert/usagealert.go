// Package usagealert turns AI-observability signals into incidents in
// the existing alert loop (ai-observability 7.1): a provider whose
// classified health has been unreachable beyond a sustain window, and a
// session whose failure rate over a window is anomalous.
//
// The two sources are deliberately the same shape as usageanomaly /
// usagebudget: pure evaluation, no goroutine, no ticker, no parallel AI
// incident channel. Every alert goes through alert.Usecase.RecordFiring
// (and SystemResolveIncident on recovery), so the one alert loop owns
// dedupe, notify, acknowledge, silence, investigation and recovery. Cost
// anomalies are the third source and are covered by usageanomaly (4.6).
package usagealert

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
	// RuleProviderUnreachable is the incident Rule for a provider whose
	// classified health has stayed unreachable past the sustain window.
	RuleProviderUnreachable = "ai_provider_unreachable"
	// RuleSessionFailureRate is the incident Rule for a session whose
	// attempt failure rate in the window crosses the threshold.
	RuleSessionFailureRate = "ai_session_failure_rate"

	// Runbook URLs point at the manual sections for the two AI incidents.
	RunbookProviderUnreachable = "docs/operations-manual.md#ai-provider-unreachable"
	RunbookSessionFailureRate  = "docs/operations-manual.md#ai-session-failure-rate"

	// HealthStateUnreachable mirrors service/aiops HealthUnreachable. It is
	// restated here so this package stays independent of the service layer.
	HealthStateUnreachable = "unreachable"

	// Defaults for Config zero values.
	DefaultUnreachableSustain = 10 * time.Minute
	DefaultFailureWindow      = 30 * time.Minute
	DefaultFailureMinAttempts = 5
	DefaultFailureRate        = 0.5
)

// ProviderHealth is one provider's classified health as the detector
// reads it: the state, when the state started, and the window's counts.
type ProviderHealth struct {
	ProviderID string
	State      string
	StateSince time.Time
	Requests   int64
	Errors     int64
}

// ProviderHealthSource answers the current classified health of every
// provider with traffic in the evaluation window. Implemented at the
// composition root over the aiops service's ProviderHealth report.
type ProviderHealthSource interface {
	ProviderHealth(ctx context.Context, now time.Time) ([]ProviderHealth, error)
}

// SessionFailure is one session's attempt counts over a window.
type SessionFailure struct {
	SessionID string
	Attempts  int64
	Errors    int64
}

// SessionFailureSource reads per-session attempt counts for the window
// (sessions with fewer than MinAttempts rows are excluded by the query).
type SessionFailureSource interface {
	SessionFailures(ctx context.Context, from, to time.Time, minAttempts int) ([]SessionFailure, error)
}

// AlertRecorder is the existing alert loop's entry points, satisfied by
// *alert.Usecase — the same shape usagebudget declares, plus the
// recovery-side resolve.
type AlertRecorder interface {
	RecordFiring(ctx context.Context, in alert.FiringInput) (*alert.FiringResult, error)
	SystemResolveIncident(ctx context.Context, dedupeKey, reason string, occurredAt time.Time) (bool, error)
}

// Config tunes the two detectors. Zero values pick the package defaults.
type Config struct {
	// UnreachableSustain is how long a provider must stay unreachable
	// before an incident is recorded (default 10m).
	UnreachableSustain time.Duration
	// FailureWindow is the window the session failure rate is measured
	// over (default 30m).
	FailureWindow time.Duration
	// FailureMinAttempts skips sessions with too few attempts to judge
	// (default 5).
	FailureMinAttempts int
	// FailureRate is the failed-attempt ratio that counts as anomalous
	// (default 0.5).
	FailureRate float64
}

func (c Config) withDefaults() Config {
	if c.UnreachableSustain <= 0 {
		c.UnreachableSustain = DefaultUnreachableSustain
	}
	if c.FailureWindow <= 0 {
		c.FailureWindow = DefaultFailureWindow
	}
	if c.FailureMinAttempts <= 0 {
		c.FailureMinAttempts = DefaultFailureMinAttempts
	}
	if c.FailureRate <= 0 {
		c.FailureRate = DefaultFailureRate
	}
	return c
}

// ProviderAlert is one provider's evaluation outcome.
type ProviderAlert struct {
	ProviderID string
	State      string
	StateSince time.Time
	// Sustained is how long the provider has been in State at this pass.
	Sustained time.Duration
	// Fired: the unreachable sustain threshold was reached and an
	// incident was recorded (or would have been, when recorder missing).
	Fired bool
	// Skipped names why no incident was recorded (recorder not wired).
	Skipped string
}

// SessionAlert is one session's evaluation outcome.
type SessionAlert struct {
	SessionID string
	Attempts  int64
	Errors    int64
	Rate      float64
	Fired     bool
	Skipped   string
}

// Usecase is the detector facade.
type Usecase struct {
	health   ProviderHealthSource
	failures SessionFailureSource
	alerts   AlertRecorder
	cfg      Config
	log      *slog.Logger
}

// NewUsecase wires the two sources and the threshold config. Either
// source may be nil — its detector then reports nothing.
func NewUsecase(health ProviderHealthSource, failures SessionFailureSource, cfg Config, log *slog.Logger) *Usecase {
	if log == nil {
		log = slog.Default()
	}
	return &Usecase{health: health, failures: failures, cfg: cfg.withDefaults(), log: log}
}

// SetAlertRecorder attaches the alert loop. nil-safe: without it a
// triggered detector reports Skipped and does not fail.
func (u *Usecase) SetAlertRecorder(a AlertRecorder) { u.alerts = a }

// ProviderDedupeKey is the per-provider dedupe key: repeated passes on
// one provider bump the same incident; a recovery resolves it.
func ProviderDedupeKey(providerID string) string {
	return fmt.Sprintf("%s:%s", RuleProviderUnreachable, providerID)
}

// SessionDedupeKey is the per-session dedupe key for the failure-rate
// incident.
func SessionDedupeKey(sessionID string) string {
	return fmt.Sprintf("%s:%s", RuleSessionFailureRate, sessionID)
}

// EvaluateProviderHealth runs one provider pass at now: providers
// unreachable for at least UnreachableSustain fire; providers seen in a
// non-unreachable state resolve any open unreachable incident.
func (u *Usecase) EvaluateProviderHealth(ctx context.Context, now time.Time) ([]ProviderAlert, error) {
	if u == nil || u.health == nil {
		return nil, nil
	}
	items, err := u.health.ProviderHealth(ctx, now)
	if err != nil {
		return nil, err
	}
	out := make([]ProviderAlert, 0, len(items))
	for _, h := range items {
		pa := ProviderAlert{ProviderID: h.ProviderID, State: h.State, StateSince: h.StateSince}
		if !h.StateSince.IsZero() {
			pa.Sustained = now.Sub(h.StateSince)
		}
		if h.State == HealthStateUnreachable && pa.Sustained >= u.cfg.UnreachableSustain {
			pa.Fired, pa.Skipped = true, u.fireProviderUnreachable(ctx, now, h, pa.Sustained)
			if pa.Skipped != "" {
				pa.Fired = false
			}
		} else if h.State != "" && h.State != HealthStateUnreachable {
			// Recovered: close the open incident for this provider.
			if u.alerts != nil {
				_, _ = u.alerts.SystemResolveIncident(ctx, ProviderDedupeKey(h.ProviderID),
					fmt.Sprintf("provider health recovered: state=%s", h.State), now)
			}
		}
		out = append(out, pa)
	}
	return out, nil
}

func (u *Usecase) fireProviderUnreachable(ctx context.Context, now time.Time, h ProviderHealth, sustained time.Duration) string {
	if u.alerts == nil {
		return "alert_loop_not_wired"
	}
	summary := fmt.Sprintf("AI provider %q has been unreachable for %s (requests=%d, errors=%d in the window)",
		h.ProviderID, sustained.Round(time.Second), h.Requests, h.Errors)
	_, err := u.alerts.RecordFiring(ctx, alert.FiringInput{
		ScopeType:   alertmodel.RuleScopeGlobal,
		Scope:       "ai_provider",
		Rule:        RuleProviderUnreachable,
		RuleName:    "AI provider unreachable",
		Severity:    string(notify.SeverityWarning),
		OccurredAt:  now,
		DedupeKey:   ProviderDedupeKey(h.ProviderID),
		SourceType:  alertmodel.RuleSourceBuiltin,
		Title:       "AI provider unreachable",
		Summary:     summary,
		Description: summary,
		Labels: map[string]string{
			"provider_id": h.ProviderID,
			"state":       h.State,
			"since":       h.StateSince.UTC().Format(time.RFC3339),
		},
		Annotations: map[string]string{
			"requests":  fmt.Sprint(h.Requests),
			"errors":    fmt.Sprint(h.Errors),
			"sustained": sustained.Round(time.Second).String(),
		},
		RunbookURL: RunbookProviderUnreachable,
	})
	if err != nil {
		if u.log != nil {
			u.log.Warn("ai provider unreachable alert failed", "provider", h.ProviderID, "err", err)
		}
		return "alert_record_failed"
	}
	return ""
}

// EvaluateSessionFailure runs one session pass at now: sessions whose
// failure ratio over FailureWindow crosses FailureRate fire; sessions
// seen under the threshold resolve their open incident.
func (u *Usecase) EvaluateSessionFailure(ctx context.Context, now time.Time) ([]SessionAlert, error) {
	if u == nil || u.failures == nil {
		return nil, nil
	}
	now = now.UTC()
	rows, err := u.failures.SessionFailures(ctx, now.Add(-u.cfg.FailureWindow), now, u.cfg.FailureMinAttempts)
	if err != nil {
		return nil, err
	}
	out := make([]SessionAlert, 0, len(rows))
	for _, r := range rows {
		sa := SessionAlert{SessionID: r.SessionID, Attempts: r.Attempts, Errors: r.Errors}
		if r.Attempts > 0 {
			sa.Rate = float64(r.Errors) / float64(r.Attempts)
		}
		if sa.Rate >= u.cfg.FailureRate {
			sa.Fired, sa.Skipped = true, u.fireSessionFailure(ctx, now, sa)
			if sa.Skipped != "" {
				sa.Fired = false
			}
		} else if u.alerts != nil {
			_, _ = u.alerts.SystemResolveIncident(ctx, SessionDedupeKey(r.SessionID),
				fmt.Sprintf("session failure rate recovered: %.2f over %s", sa.Rate, u.cfg.FailureWindow), now)
		}
		out = append(out, sa)
	}
	return out, nil
}

func (u *Usecase) fireSessionFailure(ctx context.Context, now time.Time, sa SessionAlert) string {
	if u.alerts == nil {
		return "alert_loop_not_wired"
	}
	summary := fmt.Sprintf("AI session %q failure rate %.0f%% (%d/%d attempts) over the last %s",
		sa.SessionID, sa.Rate*100, sa.Errors, sa.Attempts, u.cfg.FailureWindow)
	_, err := u.alerts.RecordFiring(ctx, alert.FiringInput{
		ScopeType:   alertmodel.RuleScopeGlobal,
		Scope:       "ai_session",
		Rule:        RuleSessionFailureRate,
		RuleName:    "AI session failure rate",
		Severity:    string(notify.SeverityWarning),
		OccurredAt:  now,
		DedupeKey:   SessionDedupeKey(sa.SessionID),
		SourceType:  alertmodel.RuleSourceBuiltin,
		Title:       "AI session failure rate",
		Summary:     summary,
		Description: summary,
		Labels: map[string]string{
			"session_id": sa.SessionID,
		},
		Annotations: map[string]string{
			"attempts":     fmt.Sprint(sa.Attempts),
			"errors":       fmt.Sprint(sa.Errors),
			"failure_rate": fmt.Sprintf("%.4f", sa.Rate),
			"window":       u.cfg.FailureWindow.String(),
		},
		RunbookURL: RunbookSessionFailureRate,
	})
	if err != nil {
		if u.log != nil {
			u.log.Warn("ai session failure-rate alert failed", "session", sa.SessionID, "err", err)
		}
		return "alert_record_failed"
	}
	return ""
}
