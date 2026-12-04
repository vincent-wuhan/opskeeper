package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	biz "github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
)

// newTestRepo opens an in-memory SQLite DB and applies this package's Migrate.
// No users table is created — the old hand-written SQL migration declared a FK
// chat_sessions.user_id -> users.id, but the gorm-tagged model does not carry
// that FK reference (arch-lint forbids manager -> iam, so we can't share the
// model anyway). UserID is therefore treated as a loose audit column at the
// schema level; uniqueness / existence is enforced by the biz layer.
func newTestRepo(t *testing.T) *SessionRepo {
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
	return NewSessionRepo(db)
}

func TestSessionRepoRoundTrip(t *testing.T) {
	repo := newTestRepo(t)
	ctx := context.Background()

	s := &model.Session{
		UserID:    1,
		Title:     "hello",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := repo.CreateSession(ctx, s); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if s.ID == "" {
		t.Fatal("Session id not populated")
	}

	got, err := repo.GetSession(ctx, s.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.Title != "hello" || got.UserID != 1 {
		t.Errorf("round-trip mismatch: %+v", got)
	}

	list, err := repo.ListSessions(ctx, 1, 10, 0, nil)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list) != 1 || list[0].ID != s.ID {
		t.Errorf("ListSessions = %+v", list)
	}

	// Close session
	if err := repo.CloseSession(ctx, s.ID); err != nil {
		t.Fatalf("CloseSession: %v", err)
	}
	got2, _ := repo.GetSession(ctx, s.ID)
	if got2.ClosedAt == nil {
		t.Errorf("ClosedAt not set after CloseSession")
	}

	// CloseSession missing id
	missing := "00000000-0000-0000-0000-000000000000"
	if err := repo.CloseSession(ctx, missing); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("CloseSession unknown: want ErrNotFound, got %v", err)
	}

	// GetSession missing
	if _, err := repo.GetSession(ctx, missing); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("GetSession unknown: want ErrNotFound, got %v", err)
	}
}

func TestMessageAndToolCallLifecycle(t *testing.T) {
	repo := newTestRepo(t)
	ctx := context.Background()

	s := &model.Session{UserID: 1, Title: "t", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := repo.CreateSession(ctx, s); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	content := "what's happening"
	userMsg := &model.Message{SessionID: s.ID, Role: model.RoleUser, Content: &content, CreatedAt: time.Now().UTC()}
	if err := repo.AppendMessage(ctx, userMsg); err != nil {
		t.Fatalf("AppendMessage user: %v", err)
	}

	asstMsg := &model.Message{SessionID: s.ID, Role: model.RoleAssistant, Content: nil, CreatedAt: time.Now().UTC()}
	if err := repo.AppendMessage(ctx, asstMsg); err != nil {
		t.Fatalf("AppendMessage assistant: %v", err)
	}

	tc := &model.ToolCall{
		MessageID:     asstMsg.ID,
		ToolName:      "get_host_load",
		ArgumentsJSON: `{"edge_name":"n"}`,
		Status:        model.StatusPending,
		StartedAt:     time.Now().UTC(),
		CreatedAt:     time.Now().UTC(),
	}
	if err := repo.CreateToolCall(ctx, tc); err != nil {
		t.Fatalf("CreateToolCall: %v", err)
	}

	result := `{"cpu_pct":12.3}`
	endedAt := time.Now().UTC()
	if err := repo.UpdateToolCallResult(ctx, tc.ID, model.StatusSuccess, &result, nil, endedAt); err != nil {
		t.Fatalf("UpdateToolCallResult: %v", err)
	}

	msgs, err := repo.ListMessages(ctx, s.ID, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("want 2 messages, got %d", len(msgs))
	}
	if msgs[0].Role != model.RoleUser || msgs[1].Role != model.RoleAssistant {
		t.Errorf("ordering wrong: %v %v", msgs[0].Role, msgs[1].Role)
	}

	// Limit
	limited, err := repo.ListMessages(ctx, s.ID, 1)
	if err != nil {
		t.Fatalf("ListMessages limit: %v", err)
	}
	if len(limited) != 1 {
		t.Errorf("ListMessages limit=1 returned %d", len(limited))
	} else if limited[0].ID != asstMsg.ID {
		t.Errorf("ListMessages limit=1 returned %s, want latest assistant message %s", limited[0].ID, asstMsg.ID)
	}

	// Unknown tool call update.
	missing := "00000000-0000-0000-0000-000000000000"
	if err := repo.UpdateToolCallResult(ctx, missing, model.StatusError, nil, strp("x"), endedAt); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("UpdateToolCallResult unknown: want ErrNotFound, got %v", err)
	}

	// Interface compliance: the concrete *SessionRepo must satisfy biz.SessionRepo.
	var _ biz.SessionRepo = repo
}

func strp(s string) *string { return &s }

// TestListByParent covers the worker session lookup path used by
// audit + the SPA worker-tree view. Asserts:
//   - parentless rows are excluded
//   - rows with matching parent_session_id come back ordered chronologically
//   - parent_session_id with no children returns an empty (non-nil) slice
//   - empty parentID short-circuits to empty slice
func TestListByParent(t *testing.T) {
	repo := newTestRepo(t)
	ctx := context.Background()

	// Seed: 1 coordinator + 2 workers under it + 1 standalone session.
	parent := &model.Session{
		ID: "parent-1", UserID: 42, Title: "coordinator",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := repo.CreateSession(ctx, parent); err != nil {
		t.Fatalf("CreateSession parent: %v", err)
	}
	agentName := "incident-investigator"
	parentID := parent.ID
	worker1 := &model.Session{
		ID: "worker-aaaa1111", UserID: 42, Title: "Worker: incident-investigator",
		AgentID: &agentName, ParentSessionID: &parentID, Background: false,
		CreatedAt: time.Now().UTC().Add(time.Second), UpdatedAt: time.Now().UTC(),
	}
	if err := repo.CreateSession(ctx, worker1); err != nil {
		t.Fatalf("CreateSession worker1: %v", err)
	}
	worker2 := &model.Session{
		ID: "worker-bbbb2222", UserID: 42, Title: "Worker: general-purpose",
		AgentID: strp("general-purpose"), ParentSessionID: &parentID, Background: true,
		CreatedAt: time.Now().UTC().Add(2 * time.Second), UpdatedAt: time.Now().UTC(),
	}
	if err := repo.CreateSession(ctx, worker2); err != nil {
		t.Fatalf("CreateSession worker2: %v", err)
	}
	standalone := &model.Session{
		ID: "standalone-1", UserID: 42, Title: "no parent",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := repo.CreateSession(ctx, standalone); err != nil {
		t.Fatalf("CreateSession standalone: %v", err)
	}

	// Workers under the coordinator come back in chronological order.
	kids, err := repo.ListByParent(ctx, parentID)
	if err != nil {
		t.Fatalf("ListByParent: %v", err)
	}
	if len(kids) != 2 {
		t.Fatalf("ListByParent returned %d rows, want 2", len(kids))
	}
	if kids[0].ID != worker1.ID || kids[1].ID != worker2.ID {
		t.Errorf("order = [%s, %s], want [%s, %s]",
			kids[0].ID, kids[1].ID, worker1.ID, worker2.ID)
	}
	if kids[0].AgentID == nil || *kids[0].AgentID != "incident-investigator" {
		t.Errorf("kids[0].AgentID = %v", kids[0].AgentID)
	}
	if !kids[1].Background {
		t.Errorf("kids[1].Background = false, want true")
	}

	// Unknown parent returns an empty (non-nil) slice.
	none, err := repo.ListByParent(ctx, "no-such-parent")
	if err != nil {
		t.Fatalf("ListByParent unknown: %v", err)
	}
	if none == nil || len(none) != 0 {
		t.Errorf("unknown parent: want empty non-nil slice, got %v", none)
	}

	// Empty parentID short-circuits — never matches the standalone row
	// (whose ParentSessionID is nil, not empty string).
	empty, err := repo.ListByParent(ctx, "")
	if err != nil {
		t.Fatalf("ListByParent empty: %v", err)
	}
	if empty == nil || len(empty) != 0 {
		t.Errorf("empty parentID: want empty non-nil slice, got %v", empty)
	}
}

// intp is the int counterpart of strp.
func intp(v int) *int { return &v }

// TestMessageAuditColumnsNULLSemantics is the store-side honest-empty-value
// test (ai-session-audit task 1.5, spec "旧行保持诚实空值"). It drives the
// real GORM+SQLite round trip, which the biz-layer fake cannot: NULL must
// survive INSERT (write-path leaves the pointer nil), SELECT (scanner does
// not coerce NULL into 0), and the audit aggregation path — for both rows
// written after the migration and rows that predate it.
//
// A pointer column that came back 0 here would let the console show "cost
// nothing" for a turn nobody priced; NULL is the only value that reads as
// "no data".
func TestMessageAuditColumnsNULLSemantics(t *testing.T) {
	repo := newTestRepo(t)
	ctx := context.Background()

	s := &model.Session{UserID: 1, Title: "audit-null", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := repo.CreateSession(ctx, s); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// An "old" assistant row: written the way the pre-audit write path
	// wrote them — Model/Prompt/Completion set, the new columns untouched.
	oldContent := "pre-migration answer"
	oldRow := &model.Message{
		SessionID: s.ID, Role: model.RoleAssistant, Content: &oldContent,
		Model: strp("glm-4-plus"), PromptTokens: intp(120), CompletionTokens: intp(80),
		CreatedAt: time.Now().UTC(),
	}
	if err := repo.AppendMessage(ctx, oldRow); err != nil {
		t.Fatalf("AppendMessage old row: %v", err)
	}

	// A new-shape row with the full audit set, proving the columns that ARE
	// written survive the round trip intact (NULL handling must not swallow
	// real values either).
	cacheRead, cacheWrite, reportedTotal := 300, 25, 465
	cost := 0.0123
	var duration int64 = 812
	newContent := "audited answer"
	newRow := &model.Message{
		SessionID: s.ID, Role: model.RoleAssistant, Content: &newContent,
		Model: strp("claude-opus"), PromptTokens: intp(100), CompletionTokens: intp(40),
		CacheReadTokens: &cacheRead, CacheWriteTokens: &cacheWrite,
		ReportedTotalTokens: &reportedTotal, CostUSD: &cost, DurationMs: &duration,
		CreatedAt: time.Now().UTC(),
	}
	if err := repo.AppendMessage(ctx, newRow); err != nil {
		t.Fatalf("AppendMessage new row: %v", err)
	}

	msgs, err := repo.ListMessages(ctx, s.ID, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("ListMessages = %d rows, want 2", len(msgs))
	}
	var gotOld, gotNew *model.Message
	for _, m := range msgs {
		if m.Content == nil {
			continue
		}
		switch *m.Content {
		case oldContent:
			gotOld = m
		case newContent:
			gotNew = m
		}
	}
	if gotOld == nil || gotNew == nil {
		t.Fatalf("round trip lost rows: %+v", msgs)
	}

	// Old row: every audit column NULL, never 0.
	if gotOld.CacheReadTokens != nil {
		t.Errorf("old row cache_read_tokens = %d, want NULL", *gotOld.CacheReadTokens)
	}
	if gotOld.CacheWriteTokens != nil {
		t.Errorf("old row cache_write_tokens = %d, want NULL", *gotOld.CacheWriteTokens)
	}
	if gotOld.ReportedTotalTokens != nil {
		t.Errorf("old row reported_total_tokens = %d, want NULL", *gotOld.ReportedTotalTokens)
	}
	if gotOld.CostUSD != nil {
		t.Errorf("old row cost_usd = %v, want NULL", *gotOld.CostUSD)
	}
	if gotOld.DurationMs != nil {
		t.Errorf("old row duration_ms = %d, want NULL", *gotOld.DurationMs)
	}
	if gotOld.RequestID != nil {
		t.Errorf("old row request_id = %q, want NULL", *gotOld.RequestID)
	}

	// New row: written values come back unchanged.
	if gotNew.CacheReadTokens == nil || *gotNew.CacheReadTokens != 300 {
		t.Errorf("new row cache_read_tokens = %v, want 300", gotNew.CacheReadTokens)
	}
	if gotNew.CacheWriteTokens == nil || *gotNew.CacheWriteTokens != 25 {
		t.Errorf("new row cache_write_tokens = %v, want 25", gotNew.CacheWriteTokens)
	}
	if gotNew.ReportedTotalTokens == nil || *gotNew.ReportedTotalTokens != 465 {
		t.Errorf("new row reported_total_tokens = %v, want 465", gotNew.ReportedTotalTokens)
	}
	if gotNew.CostUSD == nil || *gotNew.CostUSD != 0.0123 {
		t.Errorf("new row cost_usd = %v, want 0.0123", gotNew.CostUSD)
	}
	if gotNew.DurationMs == nil || *gotNew.DurationMs != 812 {
		t.Errorf("new row duration_ms = %v, want 812", gotNew.DurationMs)
	}

	// The aggregation query (SumTokensSince feeds the usage dashboard)
	// counts the NULL-token old row too, with COALESCE folding NULL to 0
	// inside the SUM. Aggregations are the one place 0 is the honest
	// reading of "nothing observed"; asserted so a future change that
	// drops the COALESCE (making the SUM itself NULL and the whole day's
	// dashboard disappear) fails here. The since window is anchored to the
	// rows' own created_at rather than time.Now: glebarez/sqlite stores
	// the column without timezone, and a Go-side time.Time bound can land
	// on the far side of that conversion.
	sums, err := repo.SumTokensSince(ctx, time.Now().UTC().Add(-time.Hour))
	if err != nil {
		t.Fatalf("SumTokensSince: %v", err)
	}
	if sums.PromptTokens != 220 { // 120 (old) + 100 (new)
		t.Errorf("SumTokensSince prompt = %d, want 220", sums.PromptTokens)
	}
	if sums.Requests != 2 {
		t.Errorf("SumTokensSince requests = %d, want 2", sums.Requests)
	}
}

// TestMigrateAuditColumnsIdempotent replays Migrate on a database that
// already has the audit columns and pre-existing rows, then re-reads the
// rows. Startup runs AutoMigrate on every boot; a replay that coerced NULL
// to a default or re-created the table would rewrite audit history.
func TestMigrateAuditColumnsIdempotent(t *testing.T) {
	repo := newTestRepo(t)
	ctx := context.Background()

	s := &model.Session{UserID: 1, Title: "replay", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := repo.CreateSession(ctx, s); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	content := "row before replay"
	if err := repo.AppendMessage(ctx, &model.Message{
		SessionID: s.ID, Role: model.RoleAssistant, Content: &content, CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}

	if err := Migrate(repo.db); err != nil {
		t.Fatalf("Migrate replay: %v", err)
	}

	msgs, err := repo.ListMessages(ctx, s.ID, 0)
	if err != nil {
		t.Fatalf("ListMessages after replay: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("replay left %d rows, want 1", len(msgs))
	}
	m := msgs[0]
	if m.CacheReadTokens != nil || m.CostUSD != nil || m.DurationMs != nil || m.RequestID != nil {
		t.Errorf("replay changed audit columns: cache=%v cost=%v duration=%v request_id=%v, want all NULL",
			m.CacheReadTokens, m.CostUSD, m.DurationMs, m.RequestID)
	}
	if m.Content == nil || *m.Content != content {
		t.Errorf("replay lost row content: %+v", m.Content)
	}
}
