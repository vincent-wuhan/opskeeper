package store

import (
	"context"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/dumpsink"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// newDumpDB opens an in-memory SQLite DB and applies this package's
// Migrate so ai_call_dumps exists, same shape as newTestRepo.
func newDumpDB(t *testing.T) (*gorm.DB, *CallDumpRepo) {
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
	return db, NewCallDumpRepo(db)
}

// TestCallDumpInsertAndCount round-trips one row and exercises the
// session-scoped count the trace API capabilities read.
func TestCallDumpInsertAndCount(t *testing.T) {
	_, repo := newDumpDB(t)
	ctx := context.Background()

	payload := `{"model":"gpt-test","messages":[{"role":"user","content":"hi"}]}`
	d := &model.CallDump{
		Source:        model.DumpSourceChat,
		SessionID:     "sess-1",
		TS:            time.Now().UTC(),
		Provider:      "openai",
		Model:         "gpt-test",
		URL:           "https://api.test/v1/chat/completions",
		Status:        model.DumpStatusOK,
		PayloadBytes:  int64(len(payload)),
		PayloadSha256: "abc123",
		StorageBackend: model.DumpStorageBackendDB,
		Payload:       &payload,
		ExpiresAt:     time.Now().UTC().Add(7 * 24 * time.Hour),
	}
	if err := repo.Insert(ctx, d); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if d.ID == "" {
		t.Fatal("CallDump id not populated by BeforeCreate")
	}

	n, err := repo.CountBySession(ctx, "sess-1")
	if err != nil {
		t.Fatalf("CountBySession: %v", err)
	}
	if n != 1 {
		t.Fatalf("CountBySession = %d, want 1", n)
	}
	n, err = repo.CountBySession(ctx, "sess-other")
	if err != nil || n != 0 {
		t.Fatalf("CountBySession(other) = %d, %v; want 0, nil", n, err)
	}
}

// TestCallDumpTruncatedRowNoPayload pins the schema-level shape of the
// over-limit case: the row stores metadata + sha256 with payload_bytes
// NULL, verifiable at the repo layer independent of the writer.
func TestCallDumpTruncatedRowNoPayload(t *testing.T) {
	db, repo := newDumpDB(t)
	ctx := context.Background()

	d := &model.CallDump{
		Source:        model.DumpSourceChat,
		SessionID:     "sess-2",
		TS:            time.Now().UTC(),
		Provider:      "anthropic",
		Model:         "claude-test",
		URL:           "https://api.test/v1/messages",
		Status:        model.DumpStatusOK,
		PayloadBytes:  3 * 1024 * 1024, // over 1MB
		PayloadSha256: "deadbeef",
		Truncated:     true,
		StorageBackend: model.DumpStorageBackendDB,
		ExpiresAt:     time.Now().UTC().Add(7 * 24 * time.Hour),
	}
	if err := repo.Insert(ctx, d); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	// Raw read back so the assertion is on stored columns, not the struct.
	var got model.CallDump
	if err := db.WithContext(ctx).Where("id = ?", d.ID).First(&got).Error; err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !got.Truncated || got.Payload != nil {
		t.Errorf("truncated row: truncated=%v payload=%v; want true/NULL (超限标记不落全文)",
			got.Truncated, got.Payload)
	}
	if got.PayloadBytes != 3*1024*1024 {
		t.Errorf("payload_bytes = %d, want true size", got.PayloadBytes)
	}
}

// TestDeleteExpiredRemovesOnlyExpiredRows is the TTL contract: rows past
// expires_at die, rows not yet due survive — regardless of session or
// capture recency.
func TestDeleteExpiredRemovesOnlyExpiredRows(t *testing.T) {
	_, repo := newDumpDB(t)
	ctx := context.Background()
	now := time.Now().UTC()

	expiredOld := &model.CallDump{Source: model.DumpSourceChat, SessionID: "s-old", TS: now.Add(-8 * 24 * time.Hour),
		Provider: "openai", Model: "m", URL: "u", Status: model.DumpStatusOK,
		PayloadBytes: 10, PayloadSha256: "h1", ExpiresAt: now.Add(-time.Hour)}
	expiredEdge := &model.CallDump{Source: model.DumpSourceChat, SessionID: "s-edge", TS: now.Add(-7 * 24 * time.Hour),
		Provider: "openai", Model: "m", URL: "u", Status: model.DumpStatusOK,
		PayloadBytes: 10, PayloadSha256: "h2", ExpiresAt: now.Add(-time.Second)}
	fresh := &model.CallDump{Source: model.DumpSourceChat, SessionID: "s-fresh", TS: now,
		Provider: "openai", Model: "m", URL: "u", Status: model.DumpStatusOK,
		PayloadBytes: 10, PayloadSha256: "h3", ExpiresAt: now.Add(7 * 24 * time.Hour)}
	for i, d := range []*model.CallDump{expiredOld, expiredEdge, fresh} {
		if err := repo.Insert(ctx, d); err != nil {
			t.Fatalf("Insert %d: %v", i, err)
		}
	}

	n, err := repo.DeleteExpired(ctx, now)
	if err != nil {
		t.Fatalf("DeleteExpired: %v", err)
	}
	if n != 2 {
		t.Fatalf("DeleteExpired removed %d rows, want 2", n)
	}

	remaining, err := repo.CountBySession(ctx, fresh.SessionID)
	if err != nil || remaining != 1 {
		t.Fatalf("fresh row survived check: %d, %v; want 1, nil", remaining, err)
	}
	for _, sid := range []string{"s-old", "s-edge"} {
		remaining, err := repo.CountBySession(ctx, sid)
		if err != nil || remaining != 0 {
			t.Errorf("expired row %s survived: %d, %v", sid, remaining, err)
		}
	}

	// Idempotent: a second sweep at the same cutoff removes nothing more.
	n, err = repo.DeleteExpired(ctx, now)
	if err != nil || n != 0 {
		t.Fatalf("second sweep removed %d (%v), want 0", n, err)
	}
}

// TestSweeperDeletesExpired pins the Sweeper wrapper (main.go's job body)
// end-to-end through a real repo.
func TestSweeperDeletesExpired(t *testing.T) {
	_, repo := newDumpDB(t)
	ctx := context.Background()
	now := time.Now().UTC()

	if err := repo.Insert(ctx, &model.CallDump{Source: model.DumpSourceChat, TS: now,
		Provider: "openai", Model: "m", URL: "u", Status: model.DumpStatusOK,
		PayloadBytes: 1, PayloadSha256: "h", ExpiresAt: now.Add(-time.Minute)}); err != nil {
		t.Fatalf("Insert expired: %v", err)
	}
	if err := repo.Insert(ctx, &model.CallDump{Source: model.DumpSourceChat, TS: now,
		Provider: "openai", Model: "m", URL: "u", Status: model.DumpStatusOK,
		PayloadBytes: 1, PayloadSha256: "h", ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatalf("Insert fresh: %v", err)
	}

	s := dumpsink.NewSweeper(repo, nil)
	s.Sweep(ctx) // warn-only on failure; assert via the surviving count

	remaining, err := repo.CountBySession(ctx, "") // both rows share empty session
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if remaining != 1 {
		t.Fatalf("after sweep %d rows remain, want 1 (fresh)", remaining)
	}
}

// TestMigrateCallDumpsIdempotent replays Migrate on a database that
// already has ai_call_dumps rows. Startup runs AutoMigrate on every boot;
// a replay that re-created the table or coerced defaults would rewrite
// audit history.
func TestMigrateCallDumpsIdempotent(t *testing.T) {
	db, repo := newDumpDB(t)
	ctx := context.Background()

	payload := `{"k":"v"}`
	d := &model.CallDump{Source: model.DumpSourceChat, SessionID: "s", TS: time.Now().UTC(),
		Provider: "openai", Model: "m", URL: "u", Status: model.DumpStatusOK,
		PayloadBytes: int64(len(payload)), PayloadSha256: "h",
		Payload: &payload, ExpiresAt: time.Now().UTC().Add(time.Hour)}
	if err := repo.Insert(ctx, d); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	if err := Migrate(db); err != nil {
		t.Fatalf("Migrate replay: %v", err)
	}

	remaining, err := repo.CountBySession(ctx, "s")
	if err != nil || remaining != 1 {
		t.Fatalf("replay left %d rows (%v), want 1", remaining, err)
	}
	var got model.CallDump
	if err := db.WithContext(ctx).Where("id = ?", d.ID).First(&got).Error; err != nil {
		t.Fatalf("read after replay: %v", err)
	}
	if got.Payload == nil || *got.Payload != payload {
		t.Errorf("replay lost payload: %+v", got.Payload)
	}
	if got.ExpiresAt.IsZero() {
		t.Errorf("replay zeroed expires_at")
	}
}
