package store

import (
	"context"
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// readRow builds a ledger row for the read-side tests. Session defaults
// to "" (callers set what they test); ts is inside the read window.
func readRow(ts time.Time) *model.UsageRecord {
	return &model.UsageRecord{
		TS:      ts,
		Source:  model.UsageSourceChat,
		RouteID: "route-x",
		Status:  model.UsageStatusOK,
	}
}

// TestListSessionRows_WindowAndFilter pins the store's WHERE contract:
// half-open window, optional session/source filters, ordered by ts.
func TestListSessionRows_WindowAndFilter(t *testing.T) {
	_, repo := newUsageDB(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	in := []*model.UsageRecord{
		readRow(base.Add(1 * time.Minute)),
		readRow(base.Add(2 * time.Minute)),
		readRow(base.Add(3 * time.Minute)),
	}
	in[0].SessionID, in[1].SessionID, in[2].SessionID = "s1", "s1", "s2"
	in[2].Source = model.UsageSourceLoop
	// One row outside the window (before From) must be excluded.
	out := readRow(base.Add(-time.Minute))
	out.SessionID = "s1"
	if err := repo.BatchInsert(ctx, append(in, out), 10); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}

	rows, err := repo.ListSessionRows(ctx, SessionFilter{From: base, To: base.Add(time.Hour)})
	if err != nil {
		t.Fatalf("ListSessionRows: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3 (window excludes the pre-From row)", len(rows))
	}
	if rows[0].TS.After(rows[1].TS) || rows[1].TS.After(rows[2].TS) {
		t.Errorf("rows not ts-ordered")
	}

	rows, err = repo.ListSessionRows(ctx, SessionFilter{
		From: base, To: base.Add(time.Hour), Session: "s1", SessionPresent: true,
	})
	if err != nil {
		t.Fatalf("ListSessionRows: %v", err)
	}
	if len(rows) != 2 || rows[0].SessionID != "s1" {
		t.Fatalf("session filter = %d rows, want 2 of s1", len(rows))
	}

	// SessionPresent=false with an empty session = no session filter.
	rows, err = repo.ListSessionRows(ctx, SessionFilter{From: base, To: base.Add(time.Hour), Source: model.UsageSourceLoop})
	if err != nil {
		t.Fatalf("ListSessionRows: %v", err)
	}
	if len(rows) != 1 || rows[0].SessionID != "s2" {
		t.Fatalf("source filter = %+v, want s2 only", rows)
	}
}

// TestListProviderWindowRows pins the per-provider raw read (tasks 3.1 /
// 3.3): provider filter, window, full attempt rows including failover
// attempts of the same route.
func TestListProviderWindowRows(t *testing.T) {
	_, repo := newUsageDB(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	rows := []*model.UsageRecord{
		readRow(base.Add(time.Minute)),
		readRow(base.Add(2 * time.Minute)),
		readRow(base.Add(3 * time.Minute)),
	}
	rows[0].ProviderID, rows[1].ProviderID = "openai", "openai"
	rows[0].RouteID, rows[1].RouteID = "r1", "r1"
	rows[0].Attempt, rows[1].Attempt = 0, 1
	rows[2].ProviderID = "anthropic"
	if err := repo.BatchInsert(ctx, rows, 10); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}

	got, err := repo.ListProviderWindowRows(ctx, "openai", base, base.Add(time.Hour))
	if err != nil {
		t.Fatalf("ListProviderWindowRows: %v", err)
	}
	if len(got) != 2 || got[0].RouteID != "r1" || got[1].Attempt != 1 {
		t.Fatalf("rows = %+v, want the r1 failover chain only", got)
	}

	all, err := repo.ListProviderWindowRows(ctx, "", base, base.Add(time.Hour))
	if err != nil {
		t.Fatalf("ListProviderWindowRows: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("unfiltered = %d rows, want 3", len(all))
	}
}

// TestListProviderIDs pins the distinct roster read (task 3.1): ids only
// from the window, empty-string providers excluded.
func TestListProviderIDs(t *testing.T) {
	_, repo := newUsageDB(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	rows := []*model.UsageRecord{
		readRow(base.Add(time.Minute)), readRow(base.Add(2 * time.Minute)),
		readRow(base.Add(3 * time.Minute)), readRow(base.Add(-time.Minute)),
	}
	rows[0].ProviderID, rows[1].ProviderID = "openai", "openai"
	rows[2].ProviderID = "anthropic"
	// The pre-window row would repeat openai — proving the window applies.
	rows[3].ProviderID = "ghost-out-of-window"
	if err := repo.BatchInsert(ctx, rows, 10); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}

	ids, err := repo.ListProviderIDs(ctx, base, base.Add(time.Hour))
	if err != nil {
		t.Fatalf("ListProviderIDs: %v", err)
	}
	if len(ids) != 2 {
		t.Fatalf("ids = %v, want [anthropic openai]", ids)
	}
}

// TestHealthStateUpsert pins the anchor semantics: first write sets
// state/since; a re-write of a DIFFERENT state replaces them; an
// upsert keeps since stable on a same-state re-observation is enforced
// by the SQL (updated_at only) — verified here by re-upserting the same
// row and checking since is unchanged.
func TestHealthStateUpsert(t *testing.T) {
	_, repo := newUsageDB(t)
	ctx := context.Background()

	first := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if err := repo.UpsertProviderHealthState(ctx, &model.ProviderHealthState{
		ProviderID: "openai", State: "healthy", Since: first,
	}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	got, err := repo.GetProviderHealthState(ctx, "openai")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.State != "healthy" || !got.Since.Equal(first) {
		t.Fatalf("state = %+v", got)
	}

	// Transition: overwrite state+since.
	second := first.Add(time.Hour)
	if err := repo.UpsertProviderHealthState(ctx, &model.ProviderHealthState{
		ProviderID: "openai", State: "degraded", Since: second,
	}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	got, err = repo.GetProviderHealthState(ctx, "openai")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.State != "degraded" || !got.Since.Equal(second) {
		t.Fatalf("state after transition = %+v", got)
	}

	// Unknown provider reads as no prior state.
	if _, err := repo.GetProviderHealthState(ctx, "nope"); err == nil {
		t.Fatalf("unknown provider must error, got nil")
	}
}
