package store

import (
	"context"
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/alert"
)

// ListIncidentsAfter is the keyset read the Paperclip mirror syncs with.
// The handler's own tests drive it through an in-memory fake; this is the
// real store — the select is the one seam where the ordering and the id
// predicate have to agree, and a fake does not run an ORDER BY.
//
// The property the whole cursor exists for: an incident inserted while a
// sync is between pages must not shift the rest of the list. A page read
// with OFFSET would skip the row that got pushed past the window; with an
// id keyset the page after `id < cursor` does not move when rows are
// added above the cursor.

func seedIncident(t *testing.T, repo *Repo, summary string, firedAt time.Time) *model.Incident {
	t.Helper()
	inc := &model.Incident{
		Scope:       model.RuleScopeHost,
		Rule:        "cpu_high",
		RuleName:    "CPU High",
		Severity:    "warning",
		Status:      model.IncidentStatusOpen,
		Summary:     summary,
		DedupeKey:   summary + "-key",
		LastFiredAt: firedAt,
	}
	if err := repo.CreateAlertIncident(context.Background(), inc); err != nil {
		t.Fatalf("create %s: %v", summary, err)
	}
	return inc
}

func idsOf(rows []*model.Incident) []uint64 {
	out := make([]uint64, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

func equalIDs(a, b []uint64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestListIncidentsAfterWalksByIdDescending: the cursor is id, the order is
// id DESC, and afterID == 0 starts from the largest id.
func TestListIncidentsAfterWalksByIdDescending(t *testing.T) {
	repo := newTestRepo(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	var all []uint64
	for i := 0; i < 5; i++ {
		// fired_at deliberately in the same order as nothing in particular:
		// the keyset is id, not last_fired_at.
		all = append(all, seedIncident(t, repo, "inc-"+string(rune('a'+i)), base.Add(time.Duration(i)*time.Minute)).ID)
	}
	wantAll := []uint64{all[4], all[3], all[2], all[1], all[0]}

	got, err := repo.ListIncidentsAfter(ctx, 0, 10)
	if err != nil {
		t.Fatalf("ListIncidentsAfter(0): %v", err)
	}
	if !equalIDs(idsOf(got), wantAll) {
		t.Fatalf("ids = %v, want %v (id DESC from the top)", idsOf(got), wantAll)
	}

	// The page after id=all[3] holds the three older rows, in the same order.
	got, err = repo.ListIncidentsAfter(ctx, all[3], 10)
	if err != nil {
		t.Fatalf("ListIncidentsAfter(%d): %v", all[3], err)
	}
	if !equalIDs(idsOf(got), []uint64{all[2], all[1], all[0]}) {
		t.Errorf("after %d: ids = %v, want %v", all[3], idsOf(got), []uint64{all[2], all[1], all[0]})
	}

	// A limit smaller than the rest is honoured, and the next page continues.
	got, err = repo.ListIncidentsAfter(ctx, all[3], 2)
	if err != nil {
		t.Fatalf("ListIncidentsAfter limit 2: %v", err)
	}
	if !equalIDs(idsOf(got), []uint64{all[2], all[1]}) {
		t.Errorf("limit 2: ids = %v, want %v", idsOf(got), []uint64{all[2], all[1]})
	}
}

// TestKeysetInsertDoesNotSkipOrRepeat is the property the cursor exists for.
func TestKeysetInsertDoesNotSkipOrRepeat(t *testing.T) {
	repo := newTestRepo(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	var ids []uint64
	for i := 0; i < 6; i++ {
		ids = append(ids, seedIncident(t, repo, "inc-"+string(rune('a'+i)), base.Add(time.Duration(i)*time.Minute)).ID)
	}

	// Read page 1 (the newest 2), cursor at its last id.
	page1, err := repo.ListIncidentsAfter(ctx, 0, 2)
	if err != nil {
		t.Fatalf("page 1: %v", err)
	}
	if len(page1) != 2 {
		t.Fatalf("page 1 = %d rows, want 2", len(page1))
	}
	cursor := page1[len(page1)-1].ID

	// An incident arrives while the sync is between pages. Its id is larger
	// than every seeded row, so it sorts above the cursor.
	inserted := seedIncident(t, repo, "inc-new", base.Add(time.Hour))

	// Page 2 continues below the cursor: no repeat of page 1, nothing skipped.
	page2, err := repo.ListIncidentsAfter(ctx, cursor, 10)
	if err != nil {
		t.Fatalf("page 2: %v", err)
	}
	for _, r := range page2 {
		if r.ID == inserted.ID {
			t.Errorf("the newly inserted id %d showed up under the old cursor", inserted.ID)
		}
	}
	wantRest := []uint64{ids[3], ids[2], ids[1], ids[0]}
	if !equalIDs(idsOf(page2), wantRest) {
		t.Errorf("page 2 ids = %v, want %v: the insert shifted the page", idsOf(page2), wantRest)
	}

	// Reading from the top now sees the new incident first.
	top, err := repo.ListIncidentsAfter(ctx, 0, 1)
	if err != nil {
		t.Fatalf("top: %v", err)
	}
	if len(top) != 1 || top[0].ID != inserted.ID {
		t.Errorf("top = %v, want the newly inserted incident %d", idsOf(top), inserted.ID)
	}
}

// TestListIncidentsAfterZeroLimitFallsBack: a caller that passes no limit
// gets a bounded page rather than every row.
func TestListIncidentsAfterZeroLimitFallsBack(t *testing.T) {
	repo := newTestRepo(t)
	base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 30; i++ {
		seedIncident(t, repo, "inc-"+string(rune('a'+i%26))+"-"+string(rune('0'+i/26)), base.Add(time.Duration(i)*time.Second))
	}
	got, err := repo.ListIncidentsAfter(context.Background(), 0, 0)
	if err != nil {
		t.Fatalf("ListIncidentsAfter limit 0: %v", err)
	}
	if len(got) != 20 {
		t.Errorf("limit 0 returned %d rows, want the default page of 20", len(got))
	}
}
