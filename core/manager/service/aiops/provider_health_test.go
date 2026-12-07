package aiops

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
)

// fakeHealthReader is the in-memory ProviderHealthReader.
type fakeHealthReader struct {
	ids    []string
	rows   map[string][]ProviderWindowRow
	states map[string]ProviderHealthState

	upserts []ProviderHealthState
}

func (f *fakeHealthReader) ListProviderIDs(_ context.Context, _, _ time.Time) ([]string, error) {
	return f.ids, nil
}

func (f *fakeHealthReader) ListProviderWindowRows(_ context.Context, id string, _, _ time.Time) ([]ProviderWindowRow, error) {
	return f.rows[id], nil
}

func (f *fakeHealthReader) GetProviderHealthState(_ context.Context, id string) (*ProviderHealthState, error) {
	if st, ok := f.states[id]; ok {
		return &st, nil
	}
	return nil, ErrNoPriorHealthState
}

func (f *fakeHealthReader) UpsertProviderHealthState(_ context.Context, st *ProviderHealthState) error {
	f.upserts = append(f.upserts, *st)
	if f.states == nil {
		f.states = map[string]ProviderHealthState{}
	}
	f.states[st.ProviderID] = *st
	return nil
}

// fakeRegistry is the llmpig directory stand-in (task 3.4).
type fakeRegistry struct{ entries []ProviderRegistryEntry }

func (f *fakeRegistry) Providers() []ProviderRegistryEntry { return f.entries }

func errRow(route string, attempt int, class string, ts time.Time) ProviderWindowRow {
	return ProviderWindowRow{
		ProviderID: "p1", RouteID: route, Attempt: attempt,
		Status: UsageStatusError, ErrorClass: class, TS: ts,
	}
}

func okRow(route string, attempt int, totalMs int64, ts time.Time) ProviderWindowRow {
	t := totalMs
	return ProviderWindowRow{
		ProviderID: "p1", RouteID: route, Attempt: attempt,
		TotalMs: &t, Status: UsageStatusOK, TS: ts,
	}
}

var healthFrom = time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC)
var healthTo = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

func healthWindow() (time.Time, time.Time) { return healthFrom, healthTo }

// TestHealthClassification pins the D5 three-state boundaries:
//
//	healthy     err<5%  AND p95<10s
//	degraded    traffic + (err>=5% OR p95>=10s)
//	unreachable zero successes
//	no rows     no state at all (空窗不造 0)
func TestHealthClassification(t *testing.T) {
	base := healthFrom
	cases := []struct {
		name string
		rows []ProviderWindowRow
		want string
	}{
		{"empty window", nil, ""},
		{"all ok", []ProviderWindowRow{okRow("r1", 0, 500, base), okRow("r2", 0, 800, base)}, HealthHealthy},
		{"err rate exactly 5% is degraded", func() []ProviderWindowRow {
			rows := []ProviderWindowRow{}
			for i := 0; i < 95; i++ {
				rows = append(rows, okRow("r", i, 500, base))
			}
			for i := 0; i < 5; i++ {
				rows = append(rows, errRow("e", i, "rate_limited", base))
			}
			return rows
		}(), HealthDegraded},
		{"4.9% errors healthy", func() []ProviderWindowRow {
			rows := []ProviderWindowRow{}
			for i := 0; i < 96; i++ {
				rows = append(rows, okRow("r", i, 500, base))
			}
			rows = append(rows, errRow("e", 0, "server_failed", base), errRow("e", 1, "server_failed", base), errRow("e", 2, "server_failed", base), errRow("e", 3, "server_failed", base))
			return rows
		}(), HealthHealthy},
		{"p95 10s is degraded", []ProviderWindowRow{
			okRow("r1", 0, 100, base), okRow("r2", 0, 200, base), okRow("r3", 0, 100_000, base),
		}, HealthDegraded},
		{"all errors unreachable", []ProviderWindowRow{
			errRow("r1", 0, "rate_limited", base), errRow("r1", 1, "rate_limited", base),
		}, HealthUnreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			acc := &providerHealthAcc{}
			for _, r := range tc.rows {
				acc.add(r)
			}
			if got := classifyHealth(acc); got != tc.want {
				t.Fatalf("state = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestHealthTransitionAndAudit pins the anchor diff: first observation is
// not a transition; a changed classification is, and the audit event
// carries prior → next plus the evidence.
func TestHealthTransitionAndAudit(t *testing.T) {
	base := healthFrom
	svc := &Service{}
	reader := &fakeHealthReader{ids: []string{"p1"}, rows: map[string][]ProviderWindowRow{
		"p1": {okRow("r1", 0, 500, base)},
	}}
	// First observation: no anchor → anchor written, no transition.
	var events []HealthTransitionEvent
	rep, err := svc.ProviderHealth(context.Background(), ProviderHealthQuery{
		From: healthFrom, To: healthTo, Window: "1h",
	}, func(_ context.Context, ev HealthTransitionEvent) { events = append(events, ev) })
	// Service has no reader wired yet — set it via the setter to exercise it.
	_ = rep
	_ = err
	svc.SetProviderHealthReader(reader)
	rep, err = svc.ProviderHealth(context.Background(), ProviderHealthQuery{
		From: healthFrom, To: healthTo, Window: "1h",
	}, func(_ context.Context, ev HealthTransitionEvent) { events = append(events, ev) })
	if err != nil {
		t.Fatalf("ProviderHealth: %v", err)
	}
	if len(events) != 0 {
		t.Fatalf("first observation must not audit a transition, got %v", events)
	}
	if len(reader.upserts) != 1 || reader.upserts[0].State != HealthHealthy {
		t.Fatalf("upserts = %+v", reader.upserts)
	}
	if rep.Providers[0].Transitioned || rep.Providers[0].State != HealthHealthy {
		t.Errorf("provider = %+v", rep.Providers[0])
	}

	// Same state again: no new audit, anchor's since preserved (only
	// updated_at moves — the fake records the upsert either way; assert
	// no transition event and no state churn).
	since := reader.states["p1"].Since
	rep, _ = svc.ProviderHealth(context.Background(), ProviderHealthQuery{
		From: healthFrom, To: healthTo, Window: "1h",
	}, func(_ context.Context, ev HealthTransitionEvent) { events = append(events, ev) })
	if len(events) != 0 {
		t.Fatalf("stable state must not audit, got %v", events)
	}
	if !rep.Providers[0].StateSince.Equal(since) {
		t.Errorf("state_since moved: %v → %v", since, rep.Providers[0].StateSince)
	}

	// Now the window goes all-error → unreachable, one transition audited
	// with from/to and evidence.
	reader.rows["p1"] = []ProviderWindowRow{
		errRow("r1", 0, "rate_limited", base), errRow("r1", 1, "rate_limited", base),
	}
	rep, _ = svc.ProviderHealth(context.Background(), ProviderHealthQuery{
		From: healthFrom, To: healthTo, Window: "1h",
	}, func(_ context.Context, ev HealthTransitionEvent) { events = append(events, ev) })
	if len(events) != 1 {
		t.Fatalf("transition events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.From != HealthHealthy || ev.To != HealthUnreachable || ev.ProviderID != "p1" {
		t.Errorf("event = %+v", ev)
	}
	if ev.Requests != 2 || ev.Errors != 2 {
		t.Errorf("evidence = %+v", ev)
	}
	if !rep.Providers[0].Transitioned {
		t.Errorf("response must flag the transition")
	}
}

// TestHealthFailoverRate pins the failover arithmetic (D5): a route with
// multiple attempts is one failover; the rate is over distinct routes.
func TestHealthFailoverRate(t *testing.T) {
	base := healthFrom
	reader := &fakeHealthReader{ids: []string{"p1"}, rows: map[string][]ProviderWindowRow{
		"p1": {
			okRow("r1", 0, 500, base),
			errRow("r2", 0, "rate_limited", base), okRow("r2", 1, 600, base),
			errRow("r3", 0, "server_failed", base), errRow("r3", 1, "server_failed", base), okRow("r3", 2, 700, base),
			okRow("r4", 0, 400, base),
		},
	}}
	svc := &Service{}
	svc.SetProviderHealthReader(reader)
	rep, err := svc.ProviderHealth(context.Background(), ProviderHealthQuery{
		From: healthFrom, To: healthTo, Window: "1h",
	}, nil)
	if err != nil {
		t.Fatalf("ProviderHealth: %v", err)
	}
	ph := rep.Providers[0]
	if ph.Requests != 7 || ph.Errors != 3 || ph.Successes != 4 {
		t.Errorf("counts = %+v", ph)
	}
	// 2 of 4 routes failed over.
	if ph.FailoverRate == nil || *ph.FailoverRate != 0.5 {
		t.Errorf("failover_rate = %v, want 0.5", ph.FailoverRate)
	}
	// err rate 3/7 > 5% → degraded despite p95 well under 10s.
	if ph.State != HealthDegraded {
		t.Errorf("state = %q, want degraded", ph.State)
	}
}

// TestHealthArchivedProvider pins the 3.4 rule: a ledger provider absent
// from the registry stays visible with archived=true; a present one
// carries label/model.
func TestHealthArchivedProvider(t *testing.T) {
	base := healthFrom
	reader := &fakeHealthReader{ids: []string{"live", "ghost"}, rows: map[string][]ProviderWindowRow{
		"live":  {okRow("r1", 0, 500, base)},
		"ghost": {okRow("r1", 0, 500, base)},
	}}
	svc := &Service{}
	svc.SetProviderHealthReader(reader)
	svc.SetProviderRegistry(&fakeRegistry{entries: []ProviderRegistryEntry{
		{ID: "live", Label: "Live Provider", Model: "gpt-a"},
	}})
	rep, err := svc.ProviderHealth(context.Background(), ProviderHealthQuery{
		From: healthFrom, To: healthTo, Window: "1h",
	}, nil)
	if err != nil {
		t.Fatalf("ProviderHealth: %v", err)
	}
	byID := map[string]ProviderHealth{}
	for _, p := range rep.Providers {
		byID[p.ProviderID] = p
	}
	live, ok := byID["live"]
	if !ok || live.Archived || live.Label != "Live Provider" || live.Model != "gpt-a" {
		t.Errorf("live = %+v", live)
	}
	ghost, ok := byID["ghost"]
	if !ok || !ghost.Archived || ghost.Label != "" {
		t.Errorf("ghost = %+v — archived provider must stay visible", ghost)
	}
}

// TestProviderStats_Decomposition pins the 3.3 stats: percentile math,
// error-class distribution sorted by count, quota block reserved-empty,
// and the archived flag.
func TestProviderStats_Decomposition(t *testing.T) {
	base := healthFrom
	ttft1, ttft2 := int64(100), int64(300)
	reader := &fakeHealthReader{rows: map[string][]ProviderWindowRow{
		"p1": {
			{ProviderID: "p1", RouteID: "r1", TTFTMs: &ttft1, TotalMs: int64Ptr2(1000), Status: UsageStatusOK, TS: base},
			{ProviderID: "p1", RouteID: "r2", TTFTMs: &ttft2, TotalMs: int64Ptr2(2000), Status: UsageStatusOK, TS: base},
			errRow("r3", 0, "rate_limited", base),
			errRow("r4", 0, "server_failed", base),
			errRow("r5", 0, "server_failed", base),
		},
	}}
	svc := &Service{}
	svc.SetProviderHealthReader(reader)
	st, err := svc.ProviderStats(context.Background(), "p1", healthFrom, healthTo)
	if err != nil {
		t.Fatalf("ProviderStats: %v", err)
	}
	if st.Total.Count != 2 || st.Total.P50 != 1000 || st.Total.P95 != 2000 || st.Total.Avg != 1500 {
		t.Errorf("total = %+v", st.Total)
	}
	if st.TTFT.Count != 2 || st.TTFT.P50 != 100 || st.TTFT.P95 != 300 {
		t.Errorf("ttft = %+v", st.TTFT)
	}
	if len(st.ErrorClasses) != 2 || st.ErrorClasses[0].Class != "server_failed" || st.ErrorClasses[0].Count != 2 {
		t.Errorf("error_classes = %+v", st.ErrorClasses)
	}
	if st.Quota.Populated {
		t.Errorf("quota must be unpopulated in phase 1")
	}
	if st.State != HealthDegraded {
		t.Errorf("state = %q (3/5 errors), want degraded", st.State)
	}

	// Unknown provider: empty-but-shaped answer, no error.
	empty, err := svc.ProviderStats(context.Background(), "nope", healthFrom, healthTo)
	if err != nil {
		t.Fatalf("ProviderStats(unknown): %v", err)
	}
	if empty.Total.Count != 0 || empty.State != "" || !empty.Archived {
		t.Errorf("empty stats = %+v", empty)
	}
}

// TestProviderHealth_NilReader501 locks the nil-safe contract.
func TestProviderHealth_NilReader501(t *testing.T) {
	s := &Service{}
	_, err := s.ProviderHealth(context.Background(), ProviderHealthQuery{}, nil)
	if !errors.Is(err, errs.ErrNotWiredYet) {
		t.Fatalf("err = %v, want ErrNotWiredYet", err)
	}
	_, err = s.ProviderStats(context.Background(), "p1", time.Now(), time.Now())
	if !errors.Is(err, errs.ErrNotWiredYet) {
		t.Fatalf("stats err = %v, want ErrNotWiredYet", err)
	}
}

func int64Ptr2(v int64) *int64 { return &v }
