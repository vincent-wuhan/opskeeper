// provider_health.go — the provider health and observation surface
// (ai-observability tasks 3.1 / 3.3 / 3.4, design D5).
//
// GET /v1/aiops/providers/health  — per-provider health over a sliding
// window: error rate, P95 latency, failover rate, request volume, the
// three-state classification (healthy / degraded / unreachable), and the
// registry view (task 3.4: ledger provider ids not in the current llmpig
// directory stay visible, marked archived).
//
// GET /v1/aiops/providers/{id}/stats — per-provider latency decomposition
// (ttft / total percentiles), the error-class distribution, and the
// quota-headroom block (empty in phase 1 — the design reserves the
// shape).
//
// Health is aggregated FROM THE LEDGER (D5: 账本流量即真实负载), never from
// a probe. The only persisted piece is the ai_provider_health_states
// anchor row — "what did the last health query classify this provider
// as" — so a state CHANGE can be detected and audited. A lost anchor row
// costs at most one spurious transition row on the next read; the
// aggregates themselves are recomputed every time (D3).
//
// State transitions are audit events (auditport): one row per observed
// change, provider id as the resource. Emission is the service's, via
// the HealthAuditSink port — the handler injects the request-scoped
// middleware sink; nil sink = aggregation still answers, transitions
// just are not recorded (the dump-read precedent: audit is additive).
package aiops

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/floor/prom"
)

// Health states (D5). Exported so the handler, the store anchor and the
// audit payloads spell them one way.
const (
	HealthHealthy     = "healthy"
	HealthDegraded    = "degraded"
	HealthUnreachable = "unreachable"
)

// Thresholds of the D5 classifier, package constants so tests pin them:
//
//	healthy:    error rate < 5% AND p95 total < 10s
//	unreachable: no successful attempt in the window (all errors, or
//	             every row incomplete, or no rows at all is NOT
//	             unreachable — an empty window says nothing, 空窗不造 0;
//	             such a provider simply has no state this query)
//	degraded:   everything else with traffic.
const (
	healthErrRateThreshold = 0.05
	healthP95ThresholdMs   = 10_000
)

// ProviderHealthReader is the narrow read port the health aggregation
// folds over (the ledger store implements).
type ProviderHealthReader interface {
	// ListProviderIDs returns the distinct ledger provider ids in the
	// window — the roster.
	ListProviderIDs(ctx context.Context, from, to time.Time) ([]string, error)
	// ListProviderWindowRows returns one provider's raw attempts in the
	// window (percentiles and failover chains need individual rows).
	ListProviderWindowRows(ctx context.Context, providerID string, from, to time.Time) ([]ProviderWindowRow, error)
	// GetProviderHealthState reads the last classified state
	// anchor; ErrNoPriorHealthState = never observed.
	GetProviderHealthState(ctx context.Context, providerID string) (*ProviderHealthState, error)
	// UpsertProviderHealthState writes the anchor (insert keeps
	// State/Since; update moves only updated_at).
	UpsertProviderHealthState(ctx context.Context, st *ProviderHealthState) error
}

// ProviderHealthState / ProviderWindowRow are declared here (service-side
// shapes, store mirrors them by value — the UsageRecord precedent), so
// this contract stays independent of gorm tags.

// ProviderHealthState is the "last observed health" anchor row.
type ProviderHealthState struct {
	ProviderID string
	State      string
	Since      time.Time
	UpdatedAt  time.Time
}

// ErrNoPriorHealthState is what GetProviderHealthState reports for a
// provider never observed (gorm's ErrRecordNotFound mapped here so the
// service stays store-agnostic).
var ErrNoPriorHealthState = errors.New("no prior health state")

// ProviderWindowRow is one attempt row as the health/stats fold reads it.
type ProviderWindowRow struct {
	ProviderID string
	RouteID    string
	Attempt    int
	TTFTMs     *int64
	TotalMs    *int64
	Status     string
	ErrorClass string
	Incomplete bool
	TS         time.Time
}

// ProviderRegistry is the llmpig directory read (task 3.4). It is the
// CatalogView's method set narrowed to what this surface needs; nil =
// no directory known, every ledger provider reads as archived.
type ProviderRegistry interface {
	Providers() []ProviderRegistryEntry
}

// ProviderRegistryEntry is one directory provider.
type ProviderRegistryEntry struct {
	ID    string
	Label string
	Model string
}

// ---------- health computation ----------

// providerHealthAcc is one provider's running fold over the window.
type providerHealthAcc struct {
	requests, errors int64
	successes        int64
	totals           []int64
	ttfts            []int64
	// routes tracks route_id → attempt count; a route with >1 attempt is
	// a failover (D5).
	routes map[string]int
	// maxAttempt >= 2 also marks failover for rows whose route_id is
	// empty but whose attempt ordinal shows a retry chain.
	maxAttempt int
	firstTS    time.Time
}

func (a *providerHealthAcc) add(r ProviderWindowRow) {
	a.requests++
	if r.Status == UsageStatusError {
		a.errors++
	} else {
		a.successes++
	}
	if r.TotalMs != nil {
		a.totals = append(a.totals, *r.TotalMs)
	}
	if r.TTFTMs != nil {
		a.ttfts = append(a.ttfts, *r.TTFTMs)
	}
	if a.routes == nil {
		a.routes = map[string]int{}
	}
	if r.RouteID != "" {
		a.routes[r.RouteID]++
	}
	if r.Attempt > a.maxAttempt {
		a.maxAttempt = r.Attempt
	}
	if a.firstTS.IsZero() || r.TS.Before(a.firstTS) {
		a.firstTS = r.TS
	}
}

// failoverRoutes counts routes that needed more than one attempt.
func (a *providerHealthAcc) failoverRoutes() int {
	n := 0
	for _, attempts := range a.routes {
		if attempts > 1 {
			n++
		}
	}
	return n
}

// totalRoutes is the failover rate's denominator: distinct routes, or —
// when the producer stamped no route ids — one per request (the same
// never-undercount rule the session fold uses).
func (a *providerHealthAcc) totalRoutes() int {
	if len(a.routes) > 0 {
		return len(a.routes)
	}
	return int(a.requests)
}

// classify maps the fold to the D5 three-state. No rows → "" (no state:
// an empty window is not evidence of anything).
func classifyHealth(a *providerHealthAcc) string {
	if a.requests == 0 {
		return ""
	}
	if a.successes == 0 {
		return HealthUnreachable
	}
	errRate := float64(a.errors) / float64(a.requests)
	p95 := percentile(a.totals, 95)
	if errRate < healthErrRateThreshold && p95 < healthP95ThresholdMs {
		return HealthHealthy
	}
	return HealthDegraded
}

// percentile returns the p-th percentile of xs (nearest-rank over a
// sorted copy). Empty → 0.
func percentile(xs []int64, p float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := make([]int64, len(xs))
	copy(s, xs)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	// Nearest-rank: ceil(p/100 * n), 1-based.
	rank := int((p/100)*float64(len(s)) + 0.999999)
	if rank < 1 {
		rank = 1
	}
	if rank > len(s) {
		rank = len(s)
	}
	return float64(s[rank-1])
}

// ---------- response shapes ----------

// ProviderHealth is one provider's health view.
type ProviderHealth struct {
	ProviderID string `json:"provider_id"`
	// Label / Model come from the registry (task 3.4); empty when the
	// provider is not in the current directory.
	Label string `json:"label,omitempty"`
	Model string `json:"model,omitempty"`
	// Archived is true when the ledger knows the provider but the current
	// directory does not — historical attribution stays readable (3.4).
	Archived bool `json:"archived"`

	State string `json:"state"`
	// Requests / Errors / Successes are the window's attempt counts.
	Requests  int64 `json:"requests"`
	Errors    int64 `json:"errors"`
	Successes int64 `json:"successes"`
	// ErrorRate = errors/requests; 0 with requests > 0 semantics of the
	// ledger totals (absent when the window is empty — but an empty
	// window produces no ProviderHealth row at all).
	ErrorRate float64 `json:"error_rate"`
	// P95TotalMs / P95TTFTMs are the window's 95th percentiles over the
	// rows that observed the metric; 0 when none did.
	P95TotalMs float64 `json:"p95_total_ms"`
	P95TTFTMs  float64 `json:"p95_ttft_ms"`
	// FailoverRate = routes with >1 attempt / routes; absent when the
	// window has no routes (空窗不造 0).
	FailoverRate *float64 `json:"failover_rate,omitempty"`
	// StateSince is when the provider entered State, from the anchor:
	// this query's classification if new, the stored since if unchanged.
	StateSince time.Time `json:"state_since"`
	// Transitioned is true when this query's classification differs from
	// the anchor's — the audit row the emitter wrote corresponds to it.
	Transitioned bool `json:"transitioned"`
	// FirstTS bounds the window's observations for this provider.
	FirstTS *time.Time `json:"first_ts,omitempty"`
}

// ProviderHealthReport is the GET /v1/aiops/providers/health body.
type ProviderHealthReport struct {
	From      time.Time        `json:"from"`
	To        time.Time        `json:"to"`
	Window    string           `json:"window"`
	Providers []ProviderHealth `json:"providers"`
}

// ---------- stats shapes (task 3.3) ----------

// LatencyStats is one latency metric's decomposition: count observed,
// p50/p95/avg over the rows that carried it. All zero-valued (not
// omitted) when nothing observed it — an empty decomposition is the
// honest "not measured" (无数据不造假 without hiding the field FE binds).
type LatencyStats struct {
	Count int64   `json:"count"`
	P50   float64 `json:"p50"`
	P95   float64 `json:"p95"`
	Avg   float64 `json:"avg"`
}

// ErrorClassCount is one error_class's share of the window's errors.
type ErrorClassCount struct {
	Class string `json:"class"`
	Count int64  `json:"count"`
}

// QuotaHeadroom is the 3.3 限额水位 block — phase 1 has no quota feed
// (Higress consumer quotas are the 5.x wave), so the shape is reserved
// and always empty; the field set is what the design pre-commits.
type QuotaHeadroom struct {
	// Populated is always false in phase 1; FE hides the panel on it.
	Populated bool `json:"populated"`
}

// ProviderStats is the GET /v1/aiops/providers/{id}/stats body.
type ProviderStats struct {
	ProviderID string    `json:"provider_id"`
	From       time.Time `json:"from"`
	To         time.Time `json:"to"`
	// TTFT / Total decompose the window's latency (3.3).
	TTFT  LatencyStats `json:"ttft"`
	Total LatencyStats `json:"total"`
	// ErrorClasses is the error_class distribution over the window,
	// sorted by count desc; empty when no errors.
	ErrorClasses []ErrorClassCount `json:"error_classes"`
	// Quota is the reserved headroom block (always unpopulated in
	// phase 1).
	Quota QuotaHeadroom `json:"quota"`
	// Registry view (3.4): name/archived so a stats page for an
	// archived provider renders its history honestly.
	Label    string `json:"label,omitempty"`
	Archived bool   `json:"archived"`
	// State echoes the provider's current health classification over the
	// same window — the stats page opens with it.
	State string `json:"state"`
}

// ---------- service ----------

// ProviderHealthQuery is the health query's parsed shape.
type ProviderHealthQuery struct {
	From time.Time
	To   time.Time
	// Window is the sliding window as asked (duration string rendered
	// back for the FE title), "24h" default.
	Window string
}

// EmitHealthTransition is the audit seam: one state change = one row,
// provider id as the resource. The handler injects the middleware sink;
// nil = transitions are not recorded (aggregation unaffected).
type EmitHealthTransition func(ctx context.Context, ev HealthTransitionEvent)

// HealthTransitionEvent is one observed state change.
type HealthTransitionEvent struct {
	ProviderID string
	From       string // prior anchor state, "" = first observation
	To         string
	// Requests / Errors / P95TotalMs / FailoverRate are the evidence the
	// classification read — the audit payload carries them so the row
	// answers "why did it flip" without re-querying.
	Requests     int64
	Errors       int64
	P95TotalMs   float64
	FailoverRate *float64
}

// ProviderHealth aggregates the window per provider, classifies, diffs
// against the anchor and emits transitions. admin-only gate is the
// handler's. nil-safe: unwired reader → ErrNotWiredYet (501).
func (s *Service) ProviderHealth(ctx context.Context, q ProviderHealthQuery, emit EmitHealthTransition) (*ProviderHealthReport, error) {
	if s.healthReader == nil {
		return nil, errs.ErrNotWiredYet
	}
	ids, err := s.healthReader.ListProviderIDs(ctx, q.From, q.To)
	if err != nil {
		return nil, err
	}
	sort.Strings(ids)
	reg := providerDirectory(s.registry)
	out := make([]ProviderHealth, 0, len(ids))
	for _, id := range ids {
		rows, err := s.healthReader.ListProviderWindowRows(ctx, id, q.From, q.To)
		if err != nil {
			return nil, err
		}
		entry, hasEntry := reg[id]
		ph, err := observeProviderHealth(ctx, s.healthReader, emit, id, entry, hasEntry, rows, q.From, q.To)
		if err != nil {
			return nil, err
		}
		if ph != nil {
			out = append(out, *ph)
		}
	}
	return &ProviderHealthReport{From: q.From, To: q.To, Window: q.Window, Providers: out}, nil
}

// observeProviderHealth folds one provider's rows, classifies, and
// records the transition. Returns nil when the provider has no traffic
// (no rows → no state → nothing to show or anchor; 空窗不造 0).
func observeProviderHealth(
	ctx context.Context, r ProviderHealthReader, emit EmitHealthTransition,
	providerID string, entry ProviderRegistryEntry, inDirectory bool,
	rows []ProviderWindowRow, from, to time.Time,
) (*ProviderHealth, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	acc := &providerHealthAcc{}
	for _, row := range rows {
		acc.add(row)
	}
	state := classifyHealth(acc)
	// In-memory projection of the classification (ai-observability D8 /
	// task 8.1): the ai_provider_health gauge follows every read that
	// classified a provider — the health view is computed on demand, so
	// this is where the state is known.
	prom.SetAIProviderHealth(providerID, state)
	ph := &ProviderHealth{
		ProviderID: providerID,
		State:      state,
		Requests:   acc.requests,
		Errors:     acc.errors,
		Successes:  acc.successes,
		ErrorRate:  float64(acc.errors) / float64(acc.requests),
		P95TotalMs: percentile(acc.totals, 95),
		P95TTFTMs:  percentile(acc.ttfts, 95),
		Archived:   !inDirectory,
	}
	if inDirectory {
		ph.Label, ph.Model = entry.Label, entry.Model
	}
	if total := acc.totalRoutes(); total > 0 {
		ph.FailoverRate = floatPtr(float64(acc.failoverRoutes()) / float64(total))
	}
	if !acc.firstTS.IsZero() {
		ph.FirstTS = timePtr(acc.firstTS)
	}

	// Anchor diff: the classification vs the last observed state. A
	// first observation writes the anchor but is not a "transition" —
	// there was nothing to transition FROM, and a fresh deployment would
	// otherwise audit one row per provider at boot.
	prior, err := r.GetProviderHealthState(ctx, providerID)
	hasPrior := err == nil
	if err != nil && !errors.Is(err, ErrNoPriorHealthState) {
		return nil, err
	}
	now := time.Now().UTC()
	if hasPrior {
		ph.StateSince = prior.Since
		ph.Transitioned = prior.State != state
	} else {
		ph.StateSince = now
	}
	if !hasPrior || ph.Transitioned {
		if err := r.UpsertProviderHealthState(ctx, &ProviderHealthState{
			ProviderID: providerID, State: state, Since: now, UpdatedAt: now,
		}); err != nil {
			return nil, err
		}
	}
	if ph.Transitioned && emit != nil {
		emit(ctx, HealthTransitionEvent{
			ProviderID:   providerID,
			From:         prior.State,
			To:           state,
			Requests:     acc.requests,
			Errors:       acc.errors,
			P95TotalMs:   ph.P95TotalMs,
			FailoverRate: ph.FailoverRate,
		})
	}
	return ph, nil
}

// providerDirectory flattens the registry port into a lookup. Nil port /
// nil receiver → empty map (every provider reads archived).
func providerDirectory(reg ProviderRegistry) map[string]ProviderRegistryEntry {
	if reg == nil {
		return nil
	}
	m := make(map[string]ProviderRegistryEntry)
	for _, p := range reg.Providers() {
		m[p.ID] = p
	}
	return m
}

// ProviderStats builds the 3.3 stats view for one provider. nil-safe:
// unwired reader → ErrNotWiredYet.
func (s *Service) ProviderStats(ctx context.Context, providerID string, from, to time.Time) (*ProviderStats, error) {
	if s.healthReader == nil {
		return nil, errs.ErrNotWiredYet
	}
	rows, err := s.healthReader.ListProviderWindowRows(ctx, providerID, from, to)
	if err != nil {
		return nil, err
	}
	reg := providerDirectory(s.registry)
	entry, inDirectory := reg[providerID]
	st := &ProviderStats{
		ProviderID: providerID, From: from, To: to,
		Archived: !inDirectory,
	}
	if inDirectory {
		st.Label = entry.Label
	}
	if len(rows) == 0 {
		return st, nil
	}
	acc := &providerHealthAcc{}
	classes := map[string]int64{}
	for _, row := range rows {
		acc.add(row)
		if row.Status == UsageStatusError && row.ErrorClass != "" {
			classes[row.ErrorClass]++
		}
	}
	st.TTFT = latencyStats(acc.ttfts)
	st.Total = latencyStats(acc.totals)
	for class, n := range classes {
		st.ErrorClasses = append(st.ErrorClasses, ErrorClassCount{Class: class, Count: n})
	}
	sort.Slice(st.ErrorClasses, func(i, j int) bool {
		if st.ErrorClasses[i].Count != st.ErrorClasses[j].Count {
			return st.ErrorClasses[i].Count > st.ErrorClasses[j].Count
		}
		return st.ErrorClasses[i].Class < st.ErrorClasses[j].Class
	})
	st.State = classifyHealth(acc)
	return st, nil
}

// latencyStats decomposes one sample set.
func latencyStats(xs []int64) LatencyStats {
	if len(xs) == 0 {
		return LatencyStats{}
	}
	var sum int64
	for _, v := range xs {
		sum += v
	}
	return LatencyStats{
		Count: int64(len(xs)),
		P50:   percentile(xs, 50),
		P95:   percentile(xs, 95),
		Avg:   float64(sum) / float64(len(xs)),
	}
}

// SetProviderHealthReader wires the health read port. Nil clears it.
func (s *Service) SetProviderHealthReader(r ProviderHealthReader) { s.healthReader = r }

// SetProviderRegistry wires the llmpig directory read (task 3.4). Nil
// clears it (every provider then reads archived).
func (s *Service) SetProviderRegistry(r ProviderRegistry) { s.registry = r }

func timePtr(t time.Time) *time.Time { return &t }
