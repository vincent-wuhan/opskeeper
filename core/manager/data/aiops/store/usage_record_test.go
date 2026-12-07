package store

import (
	"context"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagewriter"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// newUsageDB opens an in-memory SQLite DB and applies this package's
// Migrate so ai_usage_records exists, same shape as newDumpDB.
func newUsageDB(t *testing.T) (*gorm.DB, *UsageRecordRepo) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("gorm.Open sqlite :memory:: %v", err)
	}
	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return db, NewUsageRecordRepo(db)
}

func usageRow(session string, in int64) *model.UsageRecord {
	total := int64(900)
	ttft := int64(120)
	cache := int64(0)
	cost := 0.0012
	return &model.UsageRecord{
		Source:          model.UsageSourceChat,
		SessionID:       session,
		RouteID:         "route-1",
		Attempt:         0,
		ProviderID:      "openai",
		KeyFingerprint:  model.KeyFingerprint("sk-secret"),
		ModelRequested:  "gpt-test",
		ModelServed:     "gpt-test",
		InputTokens:     in,
		OutputTokens:    20,
		CacheReadTokens: &cache,
		TotalMs:         &total,
		TTFTMs:          &ttft,
		CostReportedUSD: &cost,
		Currency:        model.UsageCurrencyDefault,
		Status:          model.UsageStatusOK,
		SpanID:          "0102030405060708",
	}
}

// TestUsageMigrateIdempotent: Migrate twice on the same DB converges
// with data intact.
func TestUsageMigrateIdempotent(t *testing.T) {
	db, repo := newUsageDB(t)
	ctx := context.Background()
	if err := repo.BatchInsert(ctx, []*model.UsageRecord{usageRow("s1", 1)}, 10); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}
	if err := Migrate(db); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	var n int64
	if err := db.Model(&model.UsageRecord{}).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("after re-migrate count=%d err=%v, want 1 nil", n, err)
	}
}

// TestUsageBatchInsertRoundTrip: rows come back with every D1 column
// intact, including nullable segments and the fingerprint (not the key).
func TestUsageBatchInsertRoundTrip(t *testing.T) {
	db, repo := newUsageDB(t)
	ctx := context.Background()

	errRow := usageRow("s1", 5)
	errRow.Attempt = 1
	errRow.Status = model.UsageStatusError
	errRow.ErrorClass = "timeout"
	errRow.TotalMs = nil
	rows := []*model.UsageRecord{usageRow("s1", 1), errRow}
	if err := repo.BatchInsert(ctx, rows, 10); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}
	for i, r := range rows {
		if r.ID == "" {
			t.Fatalf("row %d id not populated by BeforeCreate", i)
		}
	}

	var got []model.UsageRecord
	if err := db.Where("session_id = ?", "s1").Order("attempt").Find(&got).Error; err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("rows = %d, want 2", len(got))
	}
	a := got[0]
	if a.Source != "chat" || a.RouteID != "route-1" || a.ProviderID != "openai" ||
		a.InputTokens != 1 || a.OutputTokens != 20 || *a.CacheReadTokens != 0 ||
		*a.TotalMs != 900 || *a.TTFTMs != 120 || *a.CostReportedUSD != 0.0012 ||
		a.Currency != "USD" || a.SpanID != "0102030405060708" {
		t.Fatalf("round-trip mismatch: %+v", a)
	}
	if a.CacheWriteTokens != nil || a.ReasoningTokens != nil || a.OwnMs != nil || a.CostComputedUSD != nil {
		t.Fatal("unreported segments must stay NULL, not zero")
	}
	if a.KeyFingerprint != model.KeyFingerprint("sk-secret") || len(a.KeyFingerprint) != 16 {
		t.Fatalf("fingerprint = %q", a.KeyFingerprint)
	}
	if a.KeyFingerprint == "sk-secret" {
		t.Fatal("raw key leaked into the ledger")
	}
	b := got[1]
	if b.Status != "error" || b.ErrorClass != "timeout" || b.TotalMs != nil || b.Attempt != 1 {
		t.Fatalf("error row mismatch: %+v", b)
	}
}

// TestUsageRetryAfterAndIncompleteRoundTrip: the two open-webui-adopt
// columns survive the gorm round trip — NULL retry_after_ms and false
// incomplete stay distinct from an observed hint / a marked attempt, and
// a second Migrate (the boot replay) does not disturb them.
func TestUsageRetryAfterAndIncompleteRoundTrip(t *testing.T) {
	db, repo := newUsageDB(t)
	ctx := context.Background()

	retry := int64(30000)
	marked := usageRow("s-inc", 1)
	marked.RetryAfterMs = &retry
	marked.Incomplete = true
	marked.Status = model.UsageStatusError
	marked.ErrorClass = "rate_limited"
	plain := usageRow("s-inc", 2)
	if err := repo.BatchInsert(ctx, []*model.UsageRecord{marked, plain}, 10); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}
	// Migration idempotency with data on the table: the boot replay path.
	if err := Migrate(db); err != nil {
		t.Fatalf("re-Migrate: %v", err)
	}

	var got []model.UsageRecord
	if err := db.Where("session_id = ?", "s-inc").Order("input_tokens").Find(&got).Error; err != nil {
		t.Fatalf("Find: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("rows = %d, want 2", len(got))
	}
	m, p := got[0], got[1]
	if m.RetryAfterMs == nil || *m.RetryAfterMs != 30000 {
		t.Fatalf("retry_after_ms = %v, want 30000", m.RetryAfterMs)
	}
	if !m.Incomplete {
		t.Fatal("incomplete = false, want true on the marked row")
	}
	if p.RetryAfterMs != nil {
		t.Fatalf("unobserved retry_after_ms = %v, want NULL", *p.RetryAfterMs)
	}
	if p.Incomplete {
		t.Fatal("incomplete = true on a settled row, want default false")
	}
}

// TestUsageBatchInsertChunksHonoured: batchSize smaller than the slice
// still lands every row; empty input is a no-op.
func TestUsageBatchInsertChunksHonoured(t *testing.T) {
	db, repo := newUsageDB(t)
	ctx := context.Background()
	if err := repo.BatchInsert(ctx, nil, 0); err != nil {
		t.Fatalf("empty BatchInsert: %v", err)
	}
	var rows []*model.UsageRecord
	for i := 0; i < 7; i++ {
		rows = append(rows, usageRow("chunk", int64(i)))
	}
	if err := repo.BatchInsert(ctx, rows, 3); err != nil {
		t.Fatalf("BatchInsert: %v", err)
	}
	var n int64
	if err := db.Model(&model.UsageRecord{}).Count(&n).Error; err != nil || n != 7 {
		t.Fatalf("count=%d err=%v, want 7 nil", n, err)
	}
}

// TestUsageCheckConstraints: the status / source CHECK tags are live on
// SQLite too, so a bad enum is rejected at the DB, not just by convention.
func TestUsageCheckConstraints(t *testing.T) {
	db, _ := newUsageDB(t)
	bad := usageRow("s", 1)
	bad.Status = "pending"
	if err := db.Create(bad).Error; err == nil {
		t.Fatal("status CHECK did not reject 'pending'")
	}
	bad2 := usageRow("s", 1)
	bad2.Source = "carrier-pigeon"
	if err := db.Create(bad2).Error; err == nil {
		t.Fatal("source CHECK did not reject unknown source")
	}
}

// TestUsageRepoSatisfiesWriterRepo is a compile-time pin in test form;
// the writer's narrow port must stay satisfiable by the store.
func TestUsageRepoSatisfiesWriterRepo(t *testing.T) {
	var _ usagewriter.Repo = NewUsageRepo(nil)
}
