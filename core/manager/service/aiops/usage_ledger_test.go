package aiops

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
)

// fakeUsageReader implements UsageReader over an in-memory slice.
type fakeUsageReader struct {
	rows []UsageRecord
	err  error

	lastQuery UsageQuery
}

func (f *fakeUsageReader) ListUsageRecords(_ context.Context, q UsageQuery) ([]UsageRecord, error) {
	f.lastQuery = q
	return f.rows, f.err
}

var usageBase = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func rec(offsetMin int, mutate func(*UsageRecord)) UsageRecord {
	r := UsageRecord{
		Ts:             usageBase.Add(time.Duration(offsetMin) * time.Minute),
		RouteID:        "rt-1",
		Attempt:        1,
		Source:         UsageSourceChat,
		SpanID:         "span-" + string(rune('a'+offsetMin)),
		SessionID:      "s1",
		ProviderID:     "openai",
		ModelRequested: "gpt-4o",
		ModelServed:    "gpt-4o",
		Status:         UsageStatusOK,
	}
	if mutate != nil {
		mutate(&r)
	}
	return r
}

func i64(v int64) *int64     { return &v }
func f64(v float64) *float64 { return &v }

func usageRows() []UsageRecord {
	return []UsageRecord{
		// 1: attributed, pig, openai/gpt-4o, reported cost, full tokens.
		rec(0, func(r *UsageRecord) {
			r.Tokens = &UsageTokens{Input: i64(100), Output: i64(40), CacheRead: i64(60), ReportedTotal: i64(200)}
			r.CostReportedUSD = f64(0.5)
			r.CostComputedUSD = f64(0.9)
		}),
		// 2: attributed, pig, openai/gpt-4o, no reported cost → computed.
		rec(1, func(r *UsageRecord) {
			r.Tokens = &UsageTokens{Input: i64(50), Output: i64(10)}
			r.CostComputedUSD = f64(0.1)
		}),
		// 3: UNATTRIBUTED, higress, anthropic/claude, error — the store's
		// sentinel in session_id, which must read as "no identity".
		rec(2, func(r *UsageRecord) {
			r.SessionID = UsageUnattributed
			r.Source = UsageSourceHigress
			r.ProviderID = "anthropic"
			r.ModelRequested = "claude"
			r.ModelServed = "claude"
			r.Status = UsageStatusError
			r.ErrorClass = "rate_limit"
			r.SpanID = ""
			r.Tokens = &UsageTokens{Input: i64(30), Output: i64(5), Reasoning: i64(20)}
		}),
		// 4: attributed by consumer_key only (sentinel session), higress.
		rec(3, func(r *UsageRecord) {
			r.SessionID = UsageUnattributed
			r.ConsumerKey = "ck-9"
			r.Source = UsageSourceHigress
			r.ProviderID = "anthropic"
			r.ModelRequested = "claude"
			r.ModelServed = "claude"
			r.Tokens = &UsageTokens{Input: i64(20), Output: i64(10)}
		}),
		// outside the window — must be dropped by the fold.
		rec(24*60, func(r *UsageRecord) { r.Tokens = &UsageTokens{Input: i64(9999)} }),
	}
}

func usageWindow() UsageQuery {
	return UsageQuery{From: usageBase, To: usageBase.Add(time.Hour), Limit: 1000}
}

func nearly(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestBuildUsageReport_Totals(t *testing.T) {
	rep := BuildUsageReport(usageWindow(), usageRows())
	tot := rep.Totals
	if tot.Requests != 4 || tot.Errors != 1 || !nearly(tot.ErrorRate, 0.25) {
		t.Fatalf("requests/errors/rate = %d/%d/%v", tot.Requests, tot.Errors, tot.ErrorRate)
	}
	tk := tot.Tokens
	if tk == nil {
		t.Fatal("tokens absent")
	}
	if *tk.Input != 200 || *tk.Output != 65 || *tk.CacheRead != 60 || *tk.Reasoning != 20 {
		t.Errorf("token sums = %+v", tk)
	}
	if tk.CacheWrite != nil {
		t.Errorf("cache_write never observed, want absent, got %v", *tk.CacheWrite)
	}
	if *tk.ReportedTotal != 200 {
		t.Errorf("reported_total = %d, want 200 (only the row that reported one)", *tk.ReportedTotal)
	}
	// D4: effective cost = reported where present, computed otherwise.
	// Row1 → 0.5 (reported wins over its own computed 0.9), row2 → 0.1.
	if tot.CostUSD == nil || !nearly(*tot.CostUSD, 0.6) {
		t.Errorf("cost_usd = %v, want 0.6", tot.CostUSD)
	}
	if tot.CostReportedUSD == nil || !nearly(*tot.CostReportedUSD, 0.5) {
		t.Errorf("cost_reported_usd = %v, want 0.5", tot.CostReportedUSD)
	}
	if tot.CostComputedUSD == nil || !nearly(*tot.CostComputedUSD, 1.0) {
		t.Errorf("cost_computed_usd = %v, want 1.0 (summed independently)", tot.CostComputedUSD)
	}
}

func TestBuildUsageReport_Coverage(t *testing.T) {
	rep := BuildUsageReport(usageWindow(), usageRows())
	c := rep.Coverage
	if c.Attributed != 3 || c.Unattributed != 1 {
		t.Fatalf("attributed/unattributed = %d/%d, want 3/1", c.Attributed, c.Unattributed)
	}
	if c.UnattributedRatio == nil || !nearly(*c.UnattributedRatio, 0.25) {
		t.Errorf("unattributed_ratio = %v, want 0.25", c.UnattributedRatio)
	}
	if c.WithSession != 2 || c.WithConsumerKey != 1 || c.WithUser != 0 {
		t.Errorf("per-key coverage = %+v", c)
	}
	if c.WithSpanID != 3 {
		t.Errorf("with_span_id = %d, want 3", c.WithSpanID)
	}
}

// TestBuildUsageReport_EmptyWindow: an empty window is zeros, not
// fabricated numbers — no tokens, no cost, ratio absent (not 0).
func TestBuildUsageReport_EmptyWindow(t *testing.T) {
	rep := BuildUsageReport(usageWindow(), nil)
	if rep.Totals.Requests != 0 || rep.Totals.ErrorRate != 0 {
		t.Errorf("totals = %+v", rep.Totals)
	}
	if rep.Totals.Tokens != nil || rep.Totals.CostUSD != nil {
		t.Errorf("empty window fabricated tokens/cost: %+v", rep.Totals)
	}
	if rep.Coverage.UnattributedRatio != nil {
		t.Error("empty window must not carry an unattributed_ratio")
	}
	for _, g := range [][]UsageGroup{rep.ByProvider, rep.ByModel, rep.BySource} {
		if g == nil {
			t.Error("group slices must be non-nil so JSON renders [] not null")
		}
	}
}

func TestBuildUsageReport_Groups(t *testing.T) {
	rep := BuildUsageReport(usageWindow(), usageRows())
	want := func(groups []UsageGroup, key string) UsageTotals {
		for _, g := range groups {
			if g.Key == key {
				return g.Totals
			}
		}
		t.Fatalf("group %q missing", key)
		return UsageTotals{}
	}
	if p := want(rep.ByProvider, "openai"); p.Requests != 2 || p.Errors != 0 {
		t.Errorf("openai = %+v", p)
	}
	if p := want(rep.ByProvider, "anthropic"); p.Requests != 2 || p.Errors != 1 {
		t.Errorf("anthropic = %+v", p)
	}
	if s := want(rep.BySource, UsageSourceChat); s.Requests != 2 {
		t.Errorf("chat = %+v", s)
	}
	if s := want(rep.BySource, UsageSourceHigress); s.Requests != 2 {
		t.Errorf("higress = %+v", s)
	}
	if m := want(rep.ByModel, "claude"); m.Requests != 2 {
		t.Errorf("claude = %+v", m)
	}
	// Deterministic ordering.
	if rep.ByModel[0].Key != "claude" || rep.ByModel[1].Key != "gpt-4o" {
		t.Errorf("by_model order = %v", rep.ByModel)
	}
}

// TestBuildUsageReport_UnknownBucket: an empty dimension groups under
// "unknown" rather than disappearing.
func TestBuildUsageReport_UnknownBucket(t *testing.T) {
	rows := []UsageRecord{rec(0, func(r *UsageRecord) { r.ProviderID = ""; r.Source = "" })}
	rep := BuildUsageReport(usageWindow(), rows)
	if len(rep.ByProvider) != 1 || rep.ByProvider[0].Key != "unknown" {
		t.Errorf("by_provider = %+v", rep.ByProvider)
	}
	if len(rep.BySource) != 1 || rep.BySource[0].Key != "unknown" {
		t.Errorf("by_source = %+v", rep.BySource)
	}
}

func TestBuildUsageReport_Truncated(t *testing.T) {
	q := usageWindow()
	q.Limit = 2
	rep := BuildUsageReport(q, usageRows())
	if !rep.Truncated {
		t.Error("hit the cap, want truncated=true")
	}
	q.Limit = 10
	if BuildUsageReport(q, usageRows()).Truncated {
		t.Error("under the cap, want truncated=false")
	}
}

func TestBuildUsageReport_FilterEcho(t *testing.T) {
	q := usageWindow()
	q.SessionID, q.ProviderID, q.UserID, q.Status = "s1", "openai", "42", "error"
	rep := BuildUsageReport(q, nil)
	if rep.Filters.SessionID != "s1" || rep.Filters.ProviderID != "openai" ||
		rep.Filters.UserID != "42" || rep.Filters.Status != "error" {
		t.Errorf("filters echo = %+v", rep.Filters)
	}
}

func TestIsAttributed(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*UsageRecord)
		want bool
	}{
		{"nothing", func(r *UsageRecord) { r.SessionID = "" }, false},
		{"agent_role alone does not count", func(r *UsageRecord) { r.SessionID = ""; r.AgentRole = "coordinator" }, false},
		{"session", func(r *UsageRecord) {}, true},
		{"task", func(r *UsageRecord) { r.SessionID = ""; r.TaskID = "t1" }, true},
		{"incident", func(r *UsageRecord) { r.SessionID = ""; r.IncidentID = "i1" }, true},
		{"user", func(r *UsageRecord) { r.SessionID = ""; r.UserID = "7" }, true},
		{"the store's unattributed sentinel is NOT an identity", func(r *UsageRecord) { r.SessionID = UsageUnattributed }, false},
		{"sentinel plus consumer_key still counts", func(r *UsageRecord) { r.SessionID = UsageUnattributed; r.ConsumerKey = "ck" }, true},
		{"consumer_key", func(r *UsageRecord) { r.SessionID = ""; r.ConsumerKey = "ck" }, true},
	}
	for _, tc := range cases {
		if got := rec(0, tc.mut).IsAttributed(); got != tc.want {
			t.Errorf("%s: IsAttributed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestBuildUsageReport_Incomplete pins the open-webui incomplete
// semantics: incomplete rows are excluded by the filter but the coverage
// count ALWAYS reports how many the window carried — filtered or not —
// so "what did exclude_incomplete hide" is answerable.
func TestBuildUsageReport_Incomplete(t *testing.T) {
	rows := usageRows()
	rows[0].Incomplete = true
	rows[2].Incomplete = true // the error row

	// Without the filter: everything folds, count = 2.
	rep := BuildUsageReport(usageWindow(), rows)
	if rep.Totals.Requests != 4 {
		t.Fatalf("unfiltered requests = %d, want 4", rep.Totals.Requests)
	}
	if rep.Coverage.IncompleteCount != 2 {
		t.Fatalf("unfiltered incomplete_count = %d, want 2", rep.Coverage.IncompleteCount)
	}

	// With the filter: two rows fold, the count still says 2.
	q := usageWindow()
	q.ExcludeIncomplete = true
	rep = BuildUsageReport(q, rows)
	if rep.Totals.Requests != 2 {
		t.Fatalf("filtered requests = %d, want 2", rep.Totals.Requests)
	}
	if rep.Coverage.IncompleteCount != 2 {
		t.Fatalf("filtered incomplete_count = %d, want 2 (the count must not shrink)", rep.Coverage.IncompleteCount)
	}
	if !rep.Filters.ExcludeIncomplete {
		t.Fatal("filter echo must carry exclude_incomplete")
	}
}

// TestServiceUsage_NilReader501: an unwired service answers
// ErrNotWiredYet — the handler maps it to 501.
func TestServiceUsage_NilReader501(t *testing.T) {
	s := &Service{}
	if _, err := s.Usage(context.Background(), usageWindow()); !errors.Is(err, errs.ErrNotWiredYet) {
		t.Fatalf("err = %v, want ErrNotWiredYet", err)
	}
}

// TestServiceUsage_PassesQueryThrough: the service is a pass-through
// to the reader — filters are applied store-side, the arithmetic here.
func TestServiceUsage_PassesQueryThrough(t *testing.T) {
	rd := &fakeUsageReader{rows: usageRows()}
	s := &Service{}
	s.SetUsageReader(rd)
	q := usageWindow()
	q.Source = UsageSourceHigress
	rep, err := s.Usage(context.Background(), q)
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	if rd.lastQuery.Source != UsageSourceHigress {
		t.Errorf("reader got source = %q", rd.lastQuery.Source)
	}
	if rep.Totals.Requests != 4 {
		t.Errorf("requests = %d", rep.Totals.Requests)
	}

	rd.err = errors.New("boom")
	if _, err := s.Usage(context.Background(), q); err == nil {
		t.Error("reader error must propagate")
	}
}

// TestBuildUsageReport_CostDimensions — the cost-dashboard breakdowns
// (task 4.7): by_user / by_task / by_incident / by_consumer group the
// same totals the id dimensions do, and by_time buckets rows into UTC
// hours in chronological order.
func TestBuildUsageReport_CostDimensions(t *testing.T) {
	rep := BuildUsageReport(usageWindow(), usageRows())
	want := func(groups []UsageGroup, key string) UsageTotals {
		for _, g := range groups {
			if g.Key == key {
				return g.Totals
			}
		}
		t.Fatalf("group %q missing", key)
		return UsageTotals{}
	}
	// usageRows: s1 (2 rows, user 42, task t9, consumer empty, reported
	// 0.5 + computed 0.1... see rows 1-2), then unattributed higress rows
	// (ck-9 on one of them).
	// The fixture rows carry no user_id — they group under the "unknown"
	// bucket with the full window's numbers.
	if u := want(rep.ByUser, "unknown"); u.Requests != 4 || u.CostUSD == nil || !nearly(*u.CostUSD, 0.6) {
		t.Errorf("user unknown = %+v", u)
	}
	if c := want(rep.ByConsumer, "ck-9"); c.Requests != 1 {
		t.Errorf("consumer ck-9 = %+v", c)
	}
	if len(rep.ByTask) == 0 || len(rep.ByIncident) == 0 {
		t.Errorf("by_task/by_incident should group the (unknown-bucketed) rows: %+v / %+v", rep.ByTask, rep.ByIncident)
	}
	if len(rep.ByTime) == 0 {
		t.Fatal("by_time is empty; the fold must bucket rows into UTC hours")
	}
	// Chronological order.
	for i := 1; i < len(rep.ByTime); i++ {
		if !rep.ByTime[i-1].HourStart.Before(rep.ByTime[i].HourStart) {
			t.Fatalf("by_time not chronological: %v", rep.ByTime)
		}
	}
	// The whole window is one hour wide, so every row lands in one bucket
	// with the same totals as the headline.
	if len(rep.ByTime) != 1 {
		t.Fatalf("by_time buckets = %d, want 1 for a 1h window", len(rep.ByTime))
	}
	if rep.ByTime[0].Totals.Requests != rep.Totals.Requests {
		t.Errorf("bucket requests = %d, want %d", rep.ByTime[0].Totals.Requests, rep.Totals.Requests)
	}
	if rep.ByTime[0].Totals.CostUSD == nil || rep.Totals.CostUSD == nil ||
		!nearly(*rep.ByTime[0].Totals.CostUSD, *rep.Totals.CostUSD) {
		t.Errorf("bucket cost = %v, want %v", rep.ByTime[0].Totals.CostUSD, rep.Totals.CostUSD)
	}
}
