package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usageanomaly"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// anomalyRow builds a ledger row at ts with the given cost snapshot and
// model/session identity for the anomaly-detector queries.
func anomalyRow(ts time.Time, session, modelServed, modelRequested string, reported, computed *float64) *model.UsageRecord {
	r := usageRow(session, 10)
	r.TS = ts
	r.ModelServed = modelServed
	r.ModelRequested = modelRequested
	r.CostReportedUSD = reported
	r.CostComputedUSD = computed
	return r
}

func TestCostWindowReportedPreferredComputedFallback(t *testing.T) {
	_, repo := newUsageDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	in := []*model.UsageRecord{
		anomalyRow(t0.Add(-1*time.Hour), "s1", "m1", "m1", f64Store(1.5), f64Store(9.0)), // reported wins
		anomalyRow(t0.Add(-2*time.Hour), "s1", "m1", "m1", nil, f64Store(0.5)),           // computed fallback
		anomalyRow(t0.Add(-3*time.Hour), "s2", "m1", "m1", nil, nil),                     // no cost at all → 0
		anomalyRow(t0.Add(-25*time.Hour), "s1", "m1", "m1", f64Store(100), nil),          // before the window
	}
	if err := repo.BatchInsert(ctx, in, 10); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}
	got, err := repo.CostWindow(ctx, t0.Add(-24*time.Hour), t0)
	if err != nil {
		t.Fatalf("CostWindow: %v", err)
	}
	if got != 2.0 {
		t.Errorf("CostWindow = %v, want 2.0 (1.5 reported + 0.5 computed, out-of-window excluded)", got)
	}
}

func TestTopCostContributorsByModelAndSession(t *testing.T) {
	_, repo := newUsageDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	in := []*model.UsageRecord{
		anomalyRow(t0.Add(-1*time.Hour), "s1", "gpt-a", "req-a", f64Store(5.0), nil),
		anomalyRow(t0.Add(-2*time.Hour), "s1", "gpt-a", "req-a", nil, f64Store(1.0)),
		anomalyRow(t0.Add(-3*time.Hour), "s2", "gpt-b", "req-b", f64Store(2.0), nil),
		anomalyRow(t0.Add(-4*time.Hour), "s2", "", "gpt-c", f64Store(1.0), nil), // served empty → requested
	}
	if err := repo.BatchInsert(ctx, in, 10); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}
	from, to := t0.Add(-24*time.Hour), t0
	models, err := repo.TopCostContributors(ctx, usageanomaly.DimensionModel, from, to, 2)
	if err != nil {
		t.Fatalf("TopCostContributors(model): %v", err)
	}
	if len(models) != 2 || models[0].Key != "gpt-a" || models[0].CostUSD != 6.0 {
		t.Fatalf("model top2 = %+v, want gpt-a 6.0 first", models)
	}
	if models[1].Key != "gpt-b" || models[1].CostUSD != 2.0 {
		t.Errorf("model #2 = %+v, want gpt-b 2.0", models[1])
	}
	sessions, err := repo.TopCostContributors(ctx, usageanomaly.DimensionSession, from, to, 1)
	if err != nil {
		t.Fatalf("TopCostContributors(session): %v", err)
	}
	if len(sessions) != 1 || sessions[0].Key != "s1" || sessions[0].CostUSD != 6.0 {
		t.Errorf("session top1 = %+v, want s1 6.0", sessions)
	}
	if _, err := repo.TopCostContributors(ctx, "bogus", from, to, 1); !errors.Is(err, errs.ErrInvalid) {
		t.Errorf("unknown dimension err = %v, want ErrInvalid", err)
	}
}

// TestSessionFailuresGroupsAndFilters — per-session attempts and errors in
// the window; sessions below minAttempts and the unattributed bucket are
// excluded (ai-observability 7.1).
func TestSessionFailuresGroupsAndFilters(t *testing.T) {
	_, repo := newUsageDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	at := t0.Add(-5 * time.Minute)
	bad := anomalyRow(at, "bad", "m", "m", nil, nil)
	bad.Status = model.UsageStatusError
	rows := []*model.UsageRecord{
		bad,
		anomalyRow(at, "bad", "m", "m", nil, nil),
		anomalyRow(at, "bad", "m", "m", nil, nil),
		anomalyRow(at, "ok", "m", "m", nil, nil),
		anomalyRow(t0.Add(-2*time.Hour), "old", "m", "m", nil, nil), // outside window
		func() *model.UsageRecord { // unattributed bucket excluded
			r := anomalyRow(at, model.UsageSessionUnattributed, "m", "m", nil, nil)
			r.Status = model.UsageStatusError
			return r
		}(),
	}
	if err := repo.BatchInsert(ctx, rows, 10); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}
	got, err := repo.SessionFailures(ctx, t0.Add(-30*time.Minute), t0, 2)
	if err != nil {
		t.Fatalf("SessionFailures: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("sessions = %+v, want 1 (bad with 3 attempts; ok has 1 < minAttempts)", got)
	}
	if got[0].SessionID != "bad" || got[0].Attempts != 3 || got[0].Errors != 1 {
		t.Errorf("got %+v, want bad attempts=3 errors=1", got[0])
	}
}
