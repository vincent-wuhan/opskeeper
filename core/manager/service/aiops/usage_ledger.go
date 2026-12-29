// usage_ledger.go — the AI usage ledger query surface (ai-observability
// task 1.5, design D3 / D4 / D8).
//
// GET /v1/aiops/usage answers, over a time window and a set of filters:
//
//   - totals — the five-way token split, both cost values (reported and
//     computed, D4) plus the effective one, request count, error rate;
//   - coverage — how much of the window carried an explicit identity
//     (D3: "unattributed" is the share of rows nobody passed an identity
//     for; the number is the measure of whether callers propagate identity,
//     so it is surfaced on every response, not computed elsewhere);
//   - groups — the same totals per provider / model / source.
//
// Everything here is computed AT QUERY TIME from ledger rows. Nothing is
// persisted (D3: 聚合 MUST 查询时计算，MUST NOT 持久化投影表). The rows
// come through UsageReader — a narrow port the ledger store (built by the
// LEDGER workstream) implements; this package never imports the model or
// store, so the query face compiles and is testable before the table
// exists (the handler answers 501 while the port is unwired).
//
// The reader returns rows; the arithmetic lives here, in pure functions,
// so the aggregate numbers are pinned by unit tests independently of SQL.
// A store that later pushes the GROUP BY down keeps the wire shape and
// swaps only the implementation.
package aiops

import (
	"context"
	"sort"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagereport"
)

// ---------- ledger row (query-facing shape) ----------

// Ledger statuses, mirrored by value from model/aiops (CHECK-constrained
// there: 'ok' | 'error'). Anything not "error" counts as success in the
// error-rate numerator.
const (
	UsageStatusOK    = "ok"
	UsageStatusError = "error"
)

// Ledger sources, mirrored by value from model/aiops (CHECK-constrained
// there). chat is the wave-1 internal default; investigator / loop are
// internal sub-sources; higress is the gateway path (design D2).
const (
	UsageSourceChat         = "chat"
	UsageSourceInvestigator = "investigator"
	UsageSourceLoop         = "loop"
	UsageSourceHigress      = "higress"
)

// UsageUnattributed is the sentinel the store writes into session_id when
// the caller passed no identity (model.UsageSessionUnattributed, D3). A
// row carrying it is UNattributed — it must not count as carrying a
// session. Re-declared by value rather than imported so this surface
// stays decoupled from the model package; the integrator's adapter is
// where the two meet.
const UsageUnattributed = "unattributed"

// UsageTokens is the five-way token split of design D1. Every component
// is a pointer: NULL column = component absent from the JSON (omitempty),
// the same "无数据不造假" rule the session trace follows (trace.go).
type UsageTokens struct {
	Input         *int64 `json:"input,omitempty"`
	Output        *int64 `json:"output,omitempty"`
	CacheRead     *int64 `json:"cache_read,omitempty"`
	CacheWrite    *int64 `json:"cache_write,omitempty"`
	Reasoning     *int64 `json:"reasoning,omitempty"`
	ReportedTotal *int64 `json:"reported_total,omitempty"`
}

// UsageRecord is one ledger row as the query face reads it. It mirrors
// the ai_usage_records columns (D1) by value, not by reference to the
// model type: this contract is independent of gorm tags and of the model
// package's import fan-out, and the integrator's adapter
// (model.UsageRecord → this) is the single place the two shapes meet.
// Empty string / nil means NULL / not set.
type UsageRecord struct {
	ID      string
	Ts      time.Time
	RouteID string
	Attempt int
	Source  string
	SpanID  string

	// Identity chain (D3). All optional; a row with none of them is
	// unattributed (see IsAttributed). SessionID == UsageUnattributed is
	// the store's explicit "nobody told us" bucket and does NOT count as
	// an identity. UserID is the stored string (varchar column, not a
	// FK), empty = not set.
	SessionID   string
	TaskID      string
	IncidentID  string
	UserID      string
	AgentRole   string
	ConsumerKey string

	// Provider chain and three-level model identity.
	ProviderID     string
	ModelRequested string
	ModelServed    string
	ModelUpstream  string

	Tokens *UsageTokens
	// Latency decomposition (ms). Nil = not observed.
	TTFTMs  *int64
	TotalMs *int64

	// Cost, both values (D4). Nil = not available.
	CostReportedUSD *float64
	CostComputedUSD *float64
	Currency        string

	Status     string
	ErrorClass string

	// Incomplete marks an attempt that produced no settled reply (the
	// otelgenai decorator's settled-point rule: error return or nil
	// reply). It mirrors the model's incomplete column by value like
	// everything else on this shape.
	Incomplete bool
}

// IsAttributed reports whether the caller passed an explicit identity
// for this call (D3). Any member of the identity chain counts: internal
// traffic carries session / task / incident / user, gateway traffic
// carries consumer_key. A row with none is "unattributed" — never
// guessed from content (D3: 禁止从 prompt 内容猜测归属). The store's
// "unattributed" sentinel in SessionID is the absence of an identity,
// not one.
func (r UsageRecord) IsAttributed() bool {
	return r.hasSession() || r.TaskID != "" || r.IncidentID != "" ||
		r.UserID != "" || r.ConsumerKey != ""
}

// hasSession reports a real session id (not the sentinel).
func (r UsageRecord) hasSession() bool {
	return r.SessionID != "" && r.SessionID != UsageUnattributed
}

// effectiveCostUSD returns the D4 cost of one row: reported first,
// computed when the provider reported none. Nil when neither exists.
func (r UsageRecord) effectiveCostUSD() *float64 {
	if r.CostReportedUSD != nil {
		return r.CostReportedUSD
	}
	return r.CostComputedUSD
}

// ---------- query ----------

// UsageQuery is the filter set of GET /v1/aiops/usage. Zero values mean
// "any"; the time window is required (the handler fills defaults).
type UsageQuery struct {
	From time.Time
	To   time.Time

	// Identity chain keys (D3).
	SessionID   string
	TaskID      string
	IncidentID  string
	UserID      string
	AgentRole   string
	ConsumerKey string
	// Provider chain / routing.
	ProviderID string
	Model      string
	RouteID    string
	Source     string
	Status     string
	// ExcludeIncomplete drops rows that produced no settled reply when
	// true (open-webui-adopt-quick): a spend window and a completion
	// window are different questions, and this is the completion one.
	// False keeps every row — the default, so the totals stay the honest
	// all-attempts view.
	ExcludeIncomplete bool
	// Limit caps the number of rows read (the aggregate is exact over
	// the rows read; Truncated in the response says whether the cap
	// bound). Zero = the reader's default.
	Limit int
}

// UsageReader is the narrow ledger read port (LEDGER workstream
// implements; the handler injects — see server/aiops/usage.go). Rows are
// returned in Ts order within [From, To); the filter set is applied
// store-side so the service never sees rows outside the ask.
type UsageReader interface {
	ListUsageRecords(ctx context.Context, q UsageQuery) ([]UsageRecord, error)
}

// ---------- response ----------

// UsageTotals is the window's headline numbers.
type UsageTotals struct {
	Requests int64 `json:"requests"`
	Errors   int64 `json:"errors"`
	// ErrorRate = errors / requests; 0 when the window is empty (a
	// rate over zero requests is not a data point, and the SPA shows
	// the request count next to it).
	ErrorRate float64 `json:"error_rate"`
	// Tokens sums each component over the rows that observed it; an
	// all-NULL component is omitted, a partially observed one is the
	// sum of what exists (same rule as TraceAggregates.TokensTotal).
	Tokens *UsageTokens `json:"tokens,omitempty"`
	// CostUSD is the D4 effective cost: reported where present,
	// computed otherwise. Absent when no row carried either.
	CostUSD *float64 `json:"cost_usd,omitempty"`
	// CostReportedUSD / CostComputedUSD are the two stored values summed
	// independently (D4 双值并存); absent when nobody observed them.
	CostReportedUSD *float64 `json:"cost_reported_usd,omitempty"`
	CostComputedUSD *float64 `json:"cost_computed_usd,omitempty"`
}

// UsageCoverage measures identity propagation (D3). Attributed /
// Unattributed are row counts; UnattributedRatio = unattributed /
// requests, absent (not 0) when the window has no rows.
//
// Per-key counts say WHICH member of the chain carried the identity, so
// an operator can tell "gateway traffic with consumer keys" from
// "internal traffic with sessions" at a glance.
type UsageCoverage struct {
	Attributed        int64    `json:"attributed"`
	Unattributed      int64    `json:"unattributed"`
	UnattributedRatio *float64 `json:"unattributed_ratio,omitempty"`
	WithSession       int64    `json:"with_session"`
	WithTask          int64    `json:"with_task"`
	WithIncident      int64    `json:"with_incident"`
	WithUser          int64    `json:"with_user"`
	WithConsumerKey   int64    `json:"with_consumer_key"`
	// WithSpanID counts rows that carry the span id (D1: span_id 一并
	// 入账) — the share of the window that is reconcilable against
	// Tempo once that query lands (task 1.6 scope note).
	WithSpanID int64 `json:"with_span_id"`
	// IncompleteCount is the rows that produced no settled reply. It is
	// echoed even when the query filtered them out, because "how much
	// did exclude_incomplete hide" is the number an operator needs next
	// to a filtered total. It therefore always counts the UNfiltered
	// window's incomplete rows.
	IncompleteCount int64 `json:"incomplete_count"`
}

// UsageGroup is one bucket of the by-provider / by-model / by-source
// breakdowns.
type UsageGroup struct {
	Key    string      `json:"key"`
	Totals UsageTotals `json:"totals"`
}

// UsageReport is the GET /v1/aiops/usage response body.
type UsageReport struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Filters echoes the applied filter set so the console can title
	// the panel from the response alone.
	Filters    UsageQueryDTO `json:"filters"`
	Totals     UsageTotals   `json:"totals"`
	Coverage   UsageCoverage `json:"coverage"`
	ByProvider []UsageGroup  `json:"by_provider"`
	ByModel    []UsageGroup  `json:"by_model"`
	BySource   []UsageGroup  `json:"by_source"`
	// Cost-dimension breakdowns (task 4.7 成本看板): the same totals per
	// user / task / incident / consumer / time-bucket. Team is not a
	// ledger column (see model/aiops/budget.go) so there is no team
	// breakdown; time buckets use the UTC hour.
	ByUser     []UsageGroup `json:"by_user"`
	ByTask     []UsageGroup `json:"by_task"`
	ByIncident []UsageGroup `json:"by_incident"`
	ByConsumer []UsageGroup `json:"by_consumer"`
	ByTime     []TimeBucket `json:"by_time"`
	// Truncated is true when the reader hit the row cap: the numbers
	// are exact over the rows read and NOT over the whole window.
	Truncated bool `json:"truncated"`
}

// TimeBucket is one UTC-hour bucket of the time breakdown (task 4.7).
type TimeBucket struct {
	// HourStart is the bucket's start, truncated to the UTC hour.
	HourStart time.Time   `json:"hour_start"`
	Totals    UsageTotals `json:"totals"`
}

// UsageQueryDTO is the filter echo (the non-pointer, JSON-friendly view
// of UsageQuery; the time window lives on From / To above).
type UsageQueryDTO struct {
	SessionID         string `json:"session_id,omitempty"`
	TaskID            string `json:"task_id,omitempty"`
	IncidentID        string `json:"incident_id,omitempty"`
	UserID            string `json:"user_id,omitempty"`
	AgentRole         string `json:"agent_role,omitempty"`
	ConsumerKey       string `json:"consumer_key,omitempty"`
	ProviderID        string `json:"provider,omitempty"`
	Model             string `json:"model,omitempty"`
	RouteID           string `json:"route_id,omitempty"`
	Source            string `json:"source,omitempty"`
	Status            string `json:"status,omitempty"`
	ExcludeIncomplete bool   `json:"exclude_incomplete,omitempty"`
}

// ---------- service ----------

// Usage aggregates the ledger over the query window. Authorization is
// the handler's (admin-only — this is operator-scope cost data, not
// session-owner scope); this method only reads and folds.
func (s *Service) Usage(ctx context.Context, q UsageQuery) (*UsageReport, error) {
	if s.usageReader == nil {
		return nil, errs.ErrNotWiredYet
	}
	rows, err := s.usageReader.ListUsageRecords(ctx, q)
	if err != nil {
		return nil, err
	}
	return BuildUsageReport(q, rows), nil
}

// SetUsageReader wires the ledger read port. Nil clears it (the
// endpoint then answers 501).
func (s *Service) SetUsageReader(r UsageReader) { s.usageReader = r }

// UsageReporter is the gateway usage write port (ai-observability 5.2).
// *usagereport.Usecase satisfies it.
type UsageReporter interface {
	// Report writes one gateway usage report into the ledger and returns
	// the number of rows written (0 or 1).
	Report(ctx context.Context, in usagereport.Report) (int, error)
}

// SetUsageReporter wires the gateway usage write port. Nil clears it (the
// endpoint then answers 501).
func (s *Service) SetUsageReporter(r UsageReporter) { s.usageReporter = r }

// Report accepts one gateway usage report (ai-observability 5.2). It is
// the service's implementation of the handler's UsageReportService.
func (s *Service) Report(ctx context.Context, in usagereport.Report) (int, error) {
	if s == nil || s.usageReporter == nil {
		return 0, errs.ErrNotWiredYet
	}
	return s.usageReporter.Report(ctx, in)
}

// BuildUsageReport folds rows into the response. Pure: the arithmetic is
// pinned by tests without a store.
//
// Rows outside [From, To) are dropped — the reader is expected to apply
// the window, and the fold re-checks it so a reader that does not cannot
// widen the answer silently. Rows flagged incomplete are counted into
// coverage.incomplete_count ALWAYS (the count must answer "what did the
// filter hide") but only folded into the totals when the query did not
// ask them out.
func BuildUsageReport(q UsageQuery, rows []UsageRecord) *UsageReport {
	byProvider := map[string]*usageAcc{}
	byModel := map[string]*usageAcc{}
	bySource := map[string]*usageAcc{}
	byUser := map[string]*usageAcc{}
	byTask := map[string]*usageAcc{}
	byIncident := map[string]*usageAcc{}
	byConsumer := map[string]*usageAcc{}
	byTime := map[string]*usageAcc{}
	all := &usageAcc{}
	var kept, incompleteCount int
	for _, r := range rows {
		// Half-open window [From, To): the reader applies it store-side;
		// re-checking here keeps a reader that does not from widening the
		// answer silently.
		if r.Ts.Before(q.From) || !r.Ts.Before(q.To) {
			continue
		}
		if r.Incomplete {
			incompleteCount++
			if q.ExcludeIncomplete {
				continue
			}
		}
		kept++
		all.add(r)
		bucketFor(byProvider, keyOr(r.ProviderID, "unknown")).add(r)
		// model falls back to the requested name when the served one is
		// unknown, so a request that never reached a provider still groups.
		bucketFor(byModel, keyOr(r.ModelServed, r.ModelRequested)).add(r)
		bucketFor(bySource, keyOr(r.Source, "unknown")).add(r)
		// Cost-dimension breakdowns (4.7). Bucket keys fall back to
		// "unknown" like the provider/source ones, so rows missing an
		// id group together instead of vanishing from the dashboard.
		bucketFor(byUser, keyOr(r.UserID, "unknown")).add(r)
		bucketFor(byTask, keyOr(r.TaskID, "unknown")).add(r)
		bucketFor(byIncident, keyOr(r.IncidentID, "unknown")).add(r)
		bucketFor(byConsumer, keyOr(r.ConsumerKey, "unknown")).add(r)
		bucketFor(byTime, r.Ts.Truncate(time.Hour).UTC().Format(time.RFC3339)).add(r)
	}
	rep := &UsageReport{
		From: q.From,
		To:   q.To,
		Filters: UsageQueryDTO{
			SessionID: q.SessionID, TaskID: q.TaskID, IncidentID: q.IncidentID,
			UserID: q.UserID, AgentRole: q.AgentRole, ConsumerKey: q.ConsumerKey,
			ProviderID: q.ProviderID, Model: q.Model, RouteID: q.RouteID,
			Source: q.Source, Status: q.Status,
			ExcludeIncomplete: q.ExcludeIncomplete,
		},
		Totals:     all.totals(),
		Coverage:   all.coverage(),
		ByProvider: sortedGroups(byProvider),
		ByModel:    sortedGroups(byModel),
		BySource:   sortedGroups(bySource),
		ByUser:     sortedGroups(byUser),
		ByTask:     sortedGroups(byTask),
		ByIncident: sortedGroups(byIncident),
		ByConsumer: sortedGroups(byConsumer),
		ByTime:     sortedTimeBuckets(byTime),
	}
	if q.Limit > 0 && kept >= q.Limit {
		rep.Truncated = true
	}
	rep.Coverage.IncompleteCount = int64(incompleteCount)
	return rep
}

// bucketFor returns the accumulator for k, creating it on first sight.
func bucketFor(m map[string]*usageAcc, k string) *usageAcc {
	a, ok := m[k]
	if !ok {
		a = &usageAcc{}
		m[k] = a
	}
	return a
}

// keyOr falls back to a stable bucket name so NULL dimensions group
// together instead of vanishing.
func keyOr(k, fallback string) string {
	if k == "" {
		return fallback
	}
	return k
}

// usageAcc is the running fold behind every totals block.
type usageAcc struct {
	requests, errors                                                                  int64
	input, output, cacheRead, cacheWrite, reasoning, reported                         int64
	inputSeen, outputSeen, cacheReadSeen, cacheWriteSeen, reasoningSeen, reportedSeen bool
	costEff, costRep, costComp                                                        float64
	costEffSeen, costRepSeen, costCompSeen                                            bool
	cov                                                                               UsageCoverage
}

func (a *usageAcc) add(r UsageRecord) {
	a.requests++
	if r.Status == UsageStatusError {
		a.errors++
	}
	if t := r.Tokens; t != nil {
		if t.Input != nil {
			a.input += *t.Input
			a.inputSeen = true
		}
		if t.Output != nil {
			a.output += *t.Output
			a.outputSeen = true
		}
		if t.CacheRead != nil {
			a.cacheRead += *t.CacheRead
			a.cacheReadSeen = true
		}
		if t.CacheWrite != nil {
			a.cacheWrite += *t.CacheWrite
			a.cacheWriteSeen = true
		}
		if t.Reasoning != nil {
			a.reasoning += *t.Reasoning
			a.reasoningSeen = true
		}
		if t.ReportedTotal != nil {
			a.reported += *t.ReportedTotal
			a.reportedSeen = true
		}
	}
	if c := r.effectiveCostUSD(); c != nil {
		a.costEff += *c
		a.costEffSeen = true
	}
	if r.CostReportedUSD != nil {
		a.costRep += *r.CostReportedUSD
		a.costRepSeen = true
	}
	if r.CostComputedUSD != nil {
		a.costComp += *r.CostComputedUSD
		a.costCompSeen = true
	}
	if r.IsAttributed() {
		a.cov.Attributed++
	} else {
		a.cov.Unattributed++
	}
	if r.hasSession() {
		a.cov.WithSession++
	}
	if r.TaskID != "" {
		a.cov.WithTask++
	}
	if r.IncidentID != "" {
		a.cov.WithIncident++
	}
	if r.UserID != "" {
		a.cov.WithUser++
	}
	if r.ConsumerKey != "" {
		a.cov.WithConsumerKey++
	}
	if r.SpanID != "" {
		a.cov.WithSpanID++
	}
}

func (a *usageAcc) totals() UsageTotals {
	t := UsageTotals{Requests: a.requests, Errors: a.errors}
	if a.requests > 0 {
		t.ErrorRate = float64(a.errors) / float64(a.requests)
	}
	if a.inputSeen || a.outputSeen || a.cacheReadSeen || a.cacheWriteSeen || a.reasoningSeen || a.reportedSeen {
		tt := &UsageTokens{}
		if a.inputSeen {
			tt.Input = int64Ptr(a.input)
		}
		if a.outputSeen {
			tt.Output = int64Ptr(a.output)
		}
		if a.cacheReadSeen {
			tt.CacheRead = int64Ptr(a.cacheRead)
		}
		if a.cacheWriteSeen {
			tt.CacheWrite = int64Ptr(a.cacheWrite)
		}
		if a.reasoningSeen {
			tt.Reasoning = int64Ptr(a.reasoning)
		}
		if a.reportedSeen {
			tt.ReportedTotal = int64Ptr(a.reported)
		}
		t.Tokens = tt
	}
	if a.costEffSeen {
		t.CostUSD = floatPtr(a.costEff)
	}
	if a.costRepSeen {
		t.CostReportedUSD = floatPtr(a.costRep)
	}
	if a.costCompSeen {
		t.CostComputedUSD = floatPtr(a.costComp)
	}
	return t
}

func (a *usageAcc) coverage() UsageCoverage {
	c := a.cov
	if c.Attributed+c.Unattributed > 0 {
		c.UnattributedRatio = floatPtr(float64(c.Unattributed) / float64(c.Attributed+c.Unattributed))
	}
	return c
}

// sortedTimeBuckets converts the UTC-hour keyed fold into buckets sorted
// by hour. Unlike the id dimensions, the chronological order is the
// reading order for a time panel.
func sortedTimeBuckets(m map[string]*usageAcc) []TimeBucket {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]TimeBucket, 0, len(keys))
	for _, k := range keys {
		ts, err := time.Parse(time.RFC3339, k)
		if err != nil {
			continue
		}
		out = append(out, TimeBucket{HourStart: ts.UTC(), Totals: m[k].totals()})
	}
	return out
}

func sortedGroups(m map[string]*usageAcc) []UsageGroup {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]UsageGroup, 0, len(keys))
	for _, k := range keys {
		out = append(out, UsageGroup{Key: k, Totals: m[k].totals()})
	}
	return out
}
