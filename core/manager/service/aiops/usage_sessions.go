// usage_sessions.go — the per-session aggregation projection
// (ai-observability task 2.1, design D3).
//
// GET /v1/aiops/usage/sessions answers, over a time window and filters:
//
//   - one SessionBucket per session_id: the five-way token split, both
//     cost values (D4, with the effective one and its source), the turn
//     count (distinct route_id attempts), the model distribution
//     (model_served deduped) and the active span (last ts − first ts);
//   - the unattributed rows (D3: session_id == sentinel or no identity
//     member at all) in their own bucket, with their share of the window
//     so the console can show whether callers propagate identity;
//   - the window totals.
//
// Everything is computed AT QUERY TIME from ledger rows. Nothing is
// persisted (D3: 聚合 MUST 查询时计算，MUST NOT 持久化投影表). The rows come
// through SessionRowReader — a narrow port the ledger store implements;
// this package never imports the store, so the aggregation compiles and
// is testable before the table exists and the handler answers 501 while
// the port is unwired (the usage.go precedent).
package aiops

import (
	"context"
	"sort"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
)

// SessionRow is one ledger row as the session projection reads it. It
// mirrors the ai_usage_records columns by value (the UsageRecord
// precedent): this contract is independent of gorm tags, and the store's
// scan is the single place the two shapes meet. Empty string / nil means
// NULL / not set.
type SessionRow struct {
	SessionID string
	RouteID   string
	Source    string
	UserID    string
	// ConsumerKey is the gateway identity (D2 path B); its presence alone
	// makes a row attributed.
	ConsumerKey string
	TaskID      string

	ProviderID     string
	ModelRequested string
	ModelServed    string

	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  *int64
	CacheWriteTokens *int64
	ReasoningTokens  *int64

	CostReportedUSD *float64
	CostComputedUSD *float64

	TTFTMs  *int64
	TotalMs *int64

	Status     string
	ErrorClass string
	Incomplete bool

	TS time.Time
}

// SessionRowReader is the narrow read port the session projection folds
// over. Rows are returned in ts order within the filter's half-open
// window; the store applies the filters so the service never sees rows
// outside the ask.
type SessionRowReader interface {
	ListSessionRows(ctx context.Context, f SessionFilter) ([]SessionRow, error)
}

// SessionFilter is the query-time filter set. Session asks one session id
// explicitly; SessionPresent must be true for it to apply (the empty
// string is a legal "unattributed only" ask, so the filter is gated by a
// bool, not a sentinel).
type SessionFilter struct {
	From    time.Time
	To      time.Time
	Session string
	Source  string
	// SessionPresent toggles the Session filter.
	SessionPresent bool
	// Provider / Model narrow the window the way /v1/aiops/usage does;
	// applied store-side (the reader's WHERE, not the fold).
	Provider string
	Model    string
}

// SessionTokens is the five-way split, summed over the bucket's rows. An
// all-NULL component is omitted (无数据不造假); a partially observed one is
// the sum of what exists (the usage_ledger.go rule).
type SessionTokens struct {
	Input      *int64 `json:"input,omitempty"`
	Output     *int64 `json:"output,omitempty"`
	CacheRead  *int64 `json:"cache_read,omitempty"`
	CacheWrite *int64 `json:"cache_write,omitempty"`
	Reasoning  *int64 `json:"reasoning,omitempty"`
}

// SessionCost is the D4 dual-value cost of one bucket: reported first,
// computed when nobody reported. Source names which value the effective
// one came from ("reported" | "computed"), absent when neither existed.
type SessionCost struct {
	CostUSD *float64 `json:"cost_usd,omitempty"`
	// CostSource is "reported" when any row carried a reported value and
	// the effective total is reported-led, "computed" when only computed
	// values existed. Mixed buckets are reported-led with the computed
	// remainder summed alongside (the ledger totals' semantics).
	CostSource      string   `json:"cost_source,omitempty"`
	CostReportedUSD *float64 `json:"cost_reported_usd,omitempty"`
	CostComputedUSD *float64 `json:"cost_computed_usd,omitempty"`
}

// SessionBucket is one session's projection (task 2.1).
type SessionBucket struct {
	SessionID string `json:"session_id"`
	Source    string `json:"source"`
	// Turns counts distinct route_ids — one settled logical request is
	// one turn, its failover attempts share the route (D5). Routeless
	// rows (producers that did not stamp route_id) count as one turn per
	// row so the number never undercounts.
	Turns int `json:"turns"`
	// Requests / Errors are the raw attempt counts behind the turns —
	// a session with 3 turns and 5 attempts shows the failover pressure
	// the turn count alone would hide.
	Requests int64          `json:"requests"`
	Errors   int64          `json:"errors"`
	Tokens   *SessionTokens `json:"tokens,omitempty"`
	Cost     *SessionCost   `json:"cost,omitempty"`
	// Models dedupes model_served (falling back to model_requested when
	// the served name is unknown), sorted — the distribution as a set,
	// not a histogram; the ledger API carries the per-model spend.
	Models []string `json:"models"`
	// FirstTS / LastTS bound the session's activity in the window; the
	// ActiveMs span between them is what the console renders as duration.
	// Null when the bucket somehow has no rows (never happens for a
	// bucket built from rows; present for the shape's nil-safety).
	FirstTS  *time.Time `json:"first_ts,omitempty"`
	LastTS   *time.Time `json:"last_ts,omitempty"`
	ActiveMs *int64     `json:"active_ms,omitempty"`
}

// SessionReport is the GET /v1/aiops/usage/sessions response body.
type SessionReport struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Filters echoes the applied filter set.
	Filters SessionQueryDTO `json:"filters"`
	// Sessions are the attributed buckets, sorted by session_id for a
	// stable page order.
	Sessions []SessionBucket `json:"sessions"`
	// Unattributed is the D3 bucket: rows nobody carried an identity for.
	// It is a sibling of Sessions, never merged into them — the share is
	// the measure of whether callers propagate identity.
	Unattributed *UnattributedSummary `json:"unattributed,omitempty"`
}

// UnattributedSummary is the unattributed group's visibility block (D3:
// 单独可见且占比可见).
type UnattributedSummary struct {
	// Rows is the unattributed attempt count.
	Rows int64 `json:"rows"`
	// SessionsSeen counts DISTINCT session ids among unattributed rows —
	// gateway traffic often carries a session id the identity chain
	// ignores; it is still unattributed (no consumer/user/task), but the
	// count says how much of it is bucketed vs truly anonymous.
	SessionsSeen int64 `json:"sessions_seen"`
	// Ratio = rows / window rows, present only when the window has rows
	// (空窗不造 0).
	Ratio *float64 `json:"ratio,omitempty"`
}

// SessionQueryDTO is the filter echo.
type SessionQueryDTO struct {
	Session  string `json:"session,omitempty"`
	Source   string `json:"source,omitempty"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

// UsageSessions aggregates the ledger into the session projection.
// Authorization is the handler's (admin-only, the usage.go gate).
// nil-safe: unwired reader → 501 via ErrNotWiredYet.
func (s *Service) UsageSessions(ctx context.Context, q SessionQuery) (*SessionReport, error) {
	if s.sessionReader == nil {
		return nil, errs.ErrNotWiredYet
	}
	return BuildSessionReport(ctx, s.sessionReader, q)
}

// SetSessionReader wires the session read port. Nil clears it (the
// endpoint then answers 501).
func (s *Service) SetSessionReader(r SessionRowReader) { s.sessionReader = r }

// SessionQuery is the parsed query (the handler's shape before the
// reader filter is cut).
type SessionQuery struct {
	From     time.Time
	To       time.Time
	Session  string
	Source   string
	Provider string
	Model    string
	// Limit caps the session buckets returned (the unattributed summary
	// and totals stay whole-window). 0 = default.
	Limit int
}

// sessionDefaultLimit is the bucket cap when the query asked for none.
const sessionDefaultLimit = 200

// BuildSessionReport folds rows into the response. The reader is taken as
// a parameter (not captured off the service) so the fold is a pure-ish
// function unit tests can pin without a service instance.
func BuildSessionReport(ctx context.Context, r SessionRowReader, q SessionQuery) (*SessionReport, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = sessionDefaultLimit
	}
	f := SessionFilter{
		From: q.From, To: q.To,
		Session: q.Session, SessionPresent: q.Session != "",
		Source: q.Source, Provider: q.Provider, Model: q.Model,
	}
	rows, err := r.ListSessionRows(ctx, f)
	if err != nil {
		return nil, err
	}
	return foldSessions(q, limit, rows), nil
}

// sessionFold is one session's running accumulation.
type sessionFold struct {
	bucket SessionBucket
	routes map[string]bool
	models map[string]bool
	tokens sessionTokenAcc
	cost   sessionCostAcc
	first  time.Time
	last   time.Time
}

type sessionTokenAcc struct {
	input, output, cacheRead, cacheWrite, reasoning int64
	seen                                            [5]bool
}

type sessionCostAcc struct {
	rep, comp, eff             float64
	repSeen, compSeen, effSeen bool
}

func (f *sessionFold) add(r SessionRow) {
	b := &f.bucket
	b.Requests++
	if r.Status == UsageStatusError {
		b.Errors++
	}
	if r.RouteID != "" {
		if f.routes == nil {
			f.routes = map[string]bool{}
		}
		f.routes[r.RouteID] = true
	} else {
		b.Turns++ // routeless rows: one turn each, never an undercount
	}
	acc := &f.tokens
	acc.input += r.InputTokens
	if r.InputTokens > 0 {
		acc.seen[0] = true
	}
	acc.output += r.OutputTokens
	if r.OutputTokens > 0 {
		acc.seen[1] = true
	}
	if r.CacheReadTokens != nil {
		acc.cacheRead += *r.CacheReadTokens
		acc.seen[2] = true
	}
	if r.CacheWriteTokens != nil {
		acc.cacheWrite += *r.CacheWriteTokens
		acc.seen[3] = true
	}
	if r.ReasoningTokens != nil {
		acc.reasoning += *r.ReasoningTokens
		acc.seen[4] = true
	}
	c := &f.cost
	if r.CostReportedUSD != nil {
		c.rep += *r.CostReportedUSD
		c.repSeen = true
		c.eff += *r.CostReportedUSD
		c.effSeen = true
	}
	if r.CostComputedUSD != nil {
		c.comp += *r.CostComputedUSD
		c.compSeen = true
		if r.CostReportedUSD == nil {
			c.eff += *r.CostComputedUSD
			c.effSeen = true
		}
	}
	if r.ModelServed != "" {
		if f.models == nil {
			f.models = map[string]bool{}
		}
		f.models[r.ModelServed] = true
	} else if r.ModelRequested != "" {
		if f.models == nil {
			f.models = map[string]bool{}
		}
		f.models[r.ModelRequested] = true
	}
	if f.first.IsZero() || r.TS.Before(f.first) {
		f.first = r.TS
	}
	if r.TS.After(f.last) {
		f.last = r.TS
	}
}

func (f *sessionFold) finalize() SessionBucket {
	b := f.bucket
	b.Turns += len(f.routes)
	t := &f.tokens
	if t.seen[0] || t.seen[1] || t.seen[2] || t.seen[3] || t.seen[4] {
		st := &SessionTokens{}
		if t.seen[0] {
			st.Input = int64Ptr(t.input)
		}
		if t.seen[1] {
			st.Output = int64Ptr(t.output)
		}
		if t.seen[2] {
			st.CacheRead = int64Ptr(t.cacheRead)
		}
		if t.seen[3] {
			st.CacheWrite = int64Ptr(t.cacheWrite)
		}
		if t.seen[4] {
			st.Reasoning = int64Ptr(t.reasoning)
		}
		b.Tokens = st
	}
	c := &f.cost
	if c.effSeen || c.repSeen || c.compSeen {
		sc := &SessionCost{}
		if c.effSeen {
			sc.CostUSD = floatPtr(c.eff)
			if c.repSeen {
				sc.CostSource = "reported"
			} else {
				sc.CostSource = "computed"
			}
		}
		if c.repSeen {
			sc.CostReportedUSD = floatPtr(c.rep)
		}
		if c.compSeen {
			sc.CostComputedUSD = floatPtr(c.comp)
		}
		b.Cost = sc
	}
	if len(f.models) > 0 {
		b.Models = make([]string, 0, len(f.models))
		for m := range f.models {
			b.Models = append(b.Models, m)
		}
		sort.Strings(b.Models)
	}
	if !f.first.IsZero() {
		first, last := f.first, f.last
		b.FirstTS, b.LastTS = &first, &last
		if last.After(first) {
			b.ActiveMs = int64Ptr(last.Sub(first).Milliseconds())
		} else {
			zero := int64(0)
			b.ActiveMs = &zero
		}
	}
	return b
}

// isUnattributedRow reports the D3 bucket membership: the store's
// sentinel session OR no identity member at all. A row with only a
// session id IS attributed (the chain counts any member).
func isUnattributedRow(r SessionRow) bool {
	if r.SessionID == UsageUnattributed {
		return true
	}
	return r.SessionID == "" && r.TaskID == "" && r.UserID == "" && r.ConsumerKey == ""
}

// foldSessions groups rows into buckets and builds the response. Pure:
// pinned by tests without a store.
func foldSessions(q SessionQuery, limit int, rows []SessionRow) *SessionReport {
	rep := &SessionReport{
		From: q.From, To: q.To,
		Filters: SessionQueryDTO{
			Session: q.Session, Source: q.Source,
			Provider: q.Provider, Model: q.Model,
		},
	}
	// Mixed windows (some rows attributed, some not) split cleanly: the
	// unattributed rows fold into their own summary, never into a session
	// bucket (D3).
	folds := map[string]*sessionFold{}
	unattrRows, unattrSessions := int64(0), int64(0)
	unattrSeen := map[string]bool{}
	for _, r := range rows {
		if isUnattributedRow(r) {
			unattrRows++
			if r.SessionID != "" && !unattrSeen[r.SessionID] {
				unattrSeen[r.SessionID] = true
				unattrSessions++
			}
			continue
		}
		key := r.SessionID
		f, ok := folds[key]
		if !ok {
			f = &sessionFold{bucket: SessionBucket{
				SessionID: key,
				Source:    r.Source,
			}}
			folds[key] = f
		}
		f.add(r)
	}
	if len(rows) > 0 {
		rep.Unattributed = &UnattributedSummary{
			Rows:         unattrRows,
			SessionsSeen: unattrSessions,
			Ratio:        floatPtr(float64(unattrRows) / float64(len(rows))),
		}
	}
	keys := make([]string, 0, len(folds))
	for k := range folds {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	cut := len(keys)
	if limit > 0 && limit < cut {
		cut = limit
	}
	rep.Sessions = make([]SessionBucket, 0, cut)
	for _, k := range keys[:cut] {
		rep.Sessions = append(rep.Sessions, folds[k].finalize())
	}
	return rep
}
