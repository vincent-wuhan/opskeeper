package chatruntime

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	aiopsmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// --- tokens.go ---------------------------------------------------------

func TestEstimateTokensWithUsage(t *testing.T) {
	p, c := 120, 30
	got := estimateTokens(&aiopsmodel.Message{
		Role:             aiopsmodel.RoleAssistant,
		Content:          strPtr(strings.Repeat("x", 10000)), // would be 2500 by len/4
		PromptTokens:     &p,
		CompletionTokens: &c,
	})
	if got != 150 {
		t.Fatalf("estimateTokens with usage = %d, want 150 (real口径 wins)", got)
	}
}

func TestEstimateTokensWithoutUsage(t *testing.T) {
	got := estimateTokens(&aiopsmodel.Message{
		Role:    aiopsmodel.RoleAssistant,
		Content: strPtr(strings.Repeat("a", 400)),
	})
	if got != 100 {
		t.Fatalf("estimateTokens no usage = %d, want 100 (len/4)", got)
	}
}

func TestEstimateTokensEmptyAndNil(t *testing.T) {
	if got := estimateTokens(nil); got != 0 {
		t.Fatalf("estimateTokens(nil) = %d, want 0", got)
	}
	if got := estimateTokens(&aiopsmodel.Message{Role: aiopsmodel.RoleUser}); got != 0 {
		t.Fatalf("estimateTokens empty = %d, want 0", got)
	}
}

func TestEstimateTokensToolRow(t *testing.T) {
	cid := "call-1"
	got := estimateTokens(&aiopsmodel.Message{
		Role:       aiopsmodel.RoleTool,
		Content:    strPtr(strings.Repeat("j", 800)),
		ToolCallID: &cid,
	})
	if got != 200 {
		t.Fatalf("estimateTokens tool row = %d, want 200 (ResultJSON/4)", got)
	}
}

func TestEstimateHistoryTokensSums(t *testing.T) {
	p, c := 10, 5
	total := estimateHistoryTokens([]*aiopsmodel.Message{
		{Role: aiopsmodel.RoleUser, Content: strPtr(strings.Repeat("u", 40))},   // 10
		{Role: aiopsmodel.RoleAssistant, PromptTokens: &p, CompletionTokens: &c}, // 15
	})
	if total != 25 {
		t.Fatalf("estimateHistoryTokens = %d, want 25", total)
	}
}

// --- compactCandidates -------------------------------------------------

func planUsers(n int) []historyEntry {
	plan := make([]historyEntry, 0, n)
	for i := 0; i < n; i++ {
		plan = append(plan, historyEntry{Role: aiopsmodel.RoleUser, Content: "u"})
		plan = append(plan, historyEntry{Role: aiopsmodel.RoleAssistant, Content: "a"})
	}
	return plan[:n]
}

func TestCompactCandidatesUserRounds(t *testing.T) {
	// 10 entries, retention 40% → keep 4, target 6. User entries at
	// 0,2,4,6,8 — boundaries [1:] = 2,4,6,8; latest ≤ 6 is 6.
	plan := planUsers(10)
	tail, head := compactCandidates(plan, 40)
	if len(head) != 6 || len(tail) != 4 {
		t.Fatalf("user-round split head=%d tail=%d, want 6/4", len(head), len(tail))
	}
	if tail[0].Role != aiopsmodel.RoleUser {
		t.Fatalf("tail must open on a user boundary, got %s", tail[0].Role)
	}
}

func TestCompactCandidatesToolRounds(t *testing.T) {
	// assistant(user-call pattern): u, a(tc), tool, a, u, a(tc), tool, a
	plan := []historyEntry{
		{Role: aiopsmodel.RoleUser, Content: "q1"},
		{Role: aiopsmodel.RoleAssistant, ToolCalls: []historyToolCall{{ID: "1"}}},
		{Role: aiopsmodel.RoleTool, ToolCallID: "1"},
		{Role: aiopsmodel.RoleAssistant, Content: "r1"},
		{Role: aiopsmodel.RoleUser, Content: "q2"},
		{Role: aiopsmodel.RoleAssistant, ToolCalls: []historyToolCall{{ID: "2"}}},
		{Role: aiopsmodel.RoleTool, ToolCallID: "2"},
		{Role: aiopsmodel.RoleAssistant, Content: "r2"},
	}
	// tool present → boundaries at assistant-with-tool_calls entries after
	// the first: index 5. keepCount = max(2, 8*40/100)=3, target=5 → cut at 5.
	tail, head := compactCandidates(plan, 40)
	if len(head) != 5 || len(tail) != 3 {
		t.Fatalf("tool-round split head=%d tail=%d, want 5/3", len(head), len(tail))
	}
	// The cut lands on the second tool_calls assistant, so the tail opens
	// on that call — its tool result stays paired behind it, and the head
	// is left without a trailing tool row (which would be an orphan).
	if tail[0].Role != aiopsmodel.RoleAssistant || len(tail[0].ToolCalls) == 0 {
		t.Fatalf("tail must open on an assistant tool_calls entry, got %+v", tail[0])
	}
	if head[len(head)-1].Role == aiopsmodel.RoleTool {
		t.Fatalf("head ends with an orphan tool row: %+v", head)
	}
}

func TestCompactCandidatesMinKeep(t *testing.T) {
	// 4 entries, retention 10% → keepCount would be 0 → clamped to 2,
	// target = 2; boundaries 2 → head 2, tail 2.
	plan := planUsers(4)
	tail, head := compactCandidates(plan, 10)
	if len(head) != 2 || len(tail) != 2 {
		t.Fatalf("min-keep split head=%d tail=%d, want 2/2", len(head), len(tail))
	}
}

func TestCompactCandidatesRetentionClamped(t *testing.T) {
	plan := planUsers(10)
	// 5% clamps to 10 → keepCount 2, target 8, boundary 8.
	tail, head := compactCandidates(plan, 5)
	if len(head) != 8 || len(tail) != 2 {
		t.Fatalf("clamp-low head=%d tail=%d, want 8/2", len(head), len(tail))
	}
	// 90% clamps to 50 → keepCount 5, target 5, boundary 4.
	tail, head = compactCandidates(plan, 90)
	if len(head) != 4 || len(tail) != 6 {
		t.Fatalf("clamp-high head=%d tail=%d, want 4/6", len(head), len(tail))
	}
}

func TestCompactCandidatesNothingCompactable(t *testing.T) {
	if tail, head := compactCandidates(nil, 40); tail != nil || head != nil {
		t.Fatal("empty plan must compact nothing")
	}
	// Single round: no boundary after the first user → bail out.
	plan := planUsers(2)
	if tail, head := compactCandidates(plan, 40); tail != nil || head != nil {
		t.Fatal("single-round plan must compact nothing")
	}
}

// --- summarizer ---------------------------------------------------------

func TestConcatSummarizerTruncation(t *testing.T) {
	long := strings.Repeat("x", 2000)
	s, err := ConcatSummarizer{}.Summarize("", []historyEntry{
		{Role: aiopsmodel.RoleUser, Content: long},
	})
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if len(s) > summaryTotalCap {
		t.Fatalf("summary %d bytes, want ≤ %d", len(s), summaryTotalCap)
	}
	// Cap on runes, not bytes: 4000 runes of CJK is ~12000 bytes, still
	// under the byte ceiling — the guarantee is no split rune, not a byte
	// count equal to the cap.
	if utf8.RuneCountInString(s) > summaryTotalCap {
		t.Fatalf("summary %d runes, want ≤ %d", utf8.RuneCountInString(s), summaryTotalCap)
	}
}

func TestConcatSummarizerUTF8Safe(t *testing.T) {
	s, _ := ConcatSummarizer{}.Summarize("", []historyEntry{
		{Role: aiopsmodel.RoleUser, Content: strings.Repeat("数据库连接池耗尽", 200)},
	})
	if strings.ContainsRune(s, '�') {
		t.Fatal("summary contains replacement rune — content was split mid-rune")
	}
	if !strings.Contains(s, "user: 数据库连接池耗尽") {
		t.Fatalf("summary line shape wrong: %q", s[:80])
	}
}

func TestConcatSummarizerIncremental(t *testing.T) {
	s, _ := ConcatSummarizer{}.Summarize("旧摘要：已排查过内存问题。", []historyEntry{
		{Role: aiopsmodel.RoleAssistant, Content: "重启了服务"},
	})
	if !strings.HasPrefix(s, "旧摘要：已排查过内存问题。") {
		t.Fatalf("incremental summary lost previous summary: %q", s[:40])
	}
	if !strings.Contains(s, "assistant: 重启了服务") {
		t.Fatalf("incremental summary lost compacted entries: %q", s)
	}
}

// --- checkpoint persistence + assembly switch --------------------------

func compactionRuntime(t *testing.T, store *memSessions) *Runtime {
	t.Helper()
	rt, err := NewRuntime(Config{
		Sessions:           store,
		Kernel:             newScriptedKernel("ok"),
		EnableCompaction:   true,
		CompactionThreshold: 10,
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	return rt
}

func bigHistory(n int) []*aiopsmodel.Message {
	rows := make([]*aiopsmodel.Message, 0, n)
	for i := 0; i < n; i++ {
		rows = append(rows, &aiopsmodel.Message{
			ID:        "row-" + string(rune('a'+i)),
			SessionID: "s",
			Role:      aiopsmodel.RoleUser,
			Content:   strPtr(strings.Repeat("问题", 100)), // ~200 runes ≈ 50 tok
		})
		if i < n-1 {
			rows = append(rows, &aiopsmodel.Message{
				ID:        "asst-" + string(rune('a'+i)),
				SessionID: "s",
				Role:    aiopsmodel.RoleAssistant,
				Content: strPtr(strings.Repeat("答", 100)),
			})
		}
	}
	return rows
}

func TestCompactionDisabledKeepsBehaviour(t *testing.T) {
	store := newMemSessions(nil)
	rt := compactionRuntime(t, store)
	rt.cfg.CompactionThreshold = 0 // explicit off
	rows := bigHistory(10)
	got, summary := rt.runCompactionStage(context.Background(), &aiopsmodel.Session{ID: "s"}, rows)
	if len(got) != len(rows) || summary != "" {
		t.Fatal("disabled compaction must pass rows through untouched")
	}
}

func TestCompactionUnderThresholdNoop(t *testing.T) {
	store := newMemSessions(nil)
	rt := compactionRuntime(t, store)
	rows := []*aiopsmodel.Message{{ID: "a", Role: aiopsmodel.RoleUser, Content: strPtr("hi")}}
	got, summary := rt.runCompactionStage(context.Background(), &aiopsmodel.Session{ID: "s"}, rows)
	if len(got) != 1 || summary != "" {
		t.Fatal("under-threshold history must not be compacted")
	}
}

func TestCompactionWritesCheckpointAndNarrows(t *testing.T) {
	store := newMemSessions(nil)
	sess := &aiopsmodel.Session{ID: "s"}
	rt := compactionRuntime(t, store)
	for _, m := range bigHistory(12) {
		if err := store.AppendMessage(context.Background(), m); err != nil {
			t.Fatalf("seed history: %v", err)
		}
	}
	got, summary := rt.runCompactionStage(context.Background(), sess, store.messages)
	if summary == "" {
		t.Fatal("over-threshold run must produce a summary")
	}
	if len(got) >= len(store.messages) {
		t.Fatalf("compacted rows %d must be fewer than %d", len(got), len(store.messages))
	}
	// Persisted: exactly one row carries the checkpoint, and no row was
	// deleted or rewritten (append-only).
	checkpoints := 0
	for _, m := range store.messages {
		if m.ContextSummary != nil {
			checkpoints++
			if m.Role != aiopsmodel.RoleUser {
				t.Fatalf("checkpoint on role=%s, want user", m.Role)
			}
			if *m.ContextSummary != summary {
				t.Fatal("checkpoint summary mismatch")
			}
		}
	}
	if checkpoints != 1 {
		t.Fatalf("checkpoint writes = %d, want 1", checkpoints)
	}
}

func TestCompactionCheckpointAppliedOnLaterTurns(t *testing.T) {
	store := newMemSessions(nil)
	sess := &aiopsmodel.Session{ID: "s"}
	rt := compactionRuntime(t, store)
	for _, m := range bigHistory(12) {
		_ = store.AppendMessage(context.Background(), m)
	}
	got, _ := rt.runCompactionStage(context.Background(), sess, store.messages)
	// A later turn reloads the FULL store; the checkpoint must narrow it.
	reloaded, _ := store.ListMessages(context.Background(), sess.ID, 0)
	got2, summary2 := rt.runCompactionStage(context.Background(), sess, reloaded)
	if summary2 == "" {
		t.Fatal("later turn must see the persisted checkpoint")
	}
	if len(got2) > len(got)+1 {
		t.Fatalf("checkpoint-narrowed replay grew from %d to %d", len(got), len(got2))
	}
}

func TestAssembleHistoryInjectsSystemSummary(t *testing.T) {
	plan := planUsers(4)
	out := assembleHistory(plan, "摘要")
	if len(out) != 5 || out[0].Role != aiopsmodel.RoleSystem {
		t.Fatalf("assembleHistory = %d entries, want 5 with leading system", len(out))
	}
	if !strings.Contains(out[0].Content, "摘要") {
		t.Fatal("injected system entry must carry the summary")
	}
	if same := assembleHistory(plan, ""); len(same) != 4 {
		t.Fatal("empty summary must leave the plan untouched")
	}
}

func TestBuildKernelHistoryWithSummaryOrdering(t *testing.T) {
	rows := []*aiopsmodel.Message{
		{ID: "u1", Role: aiopsmodel.RoleUser, Content: strPtr("q")},
		{ID: "a1", Role: aiopsmodel.RoleAssistant, Content: strPtr("a")},
	}
	msgs := buildKernelHistoryWithSummary(rows, "历史摘要")
	if len(msgs) != 3 || msgs[0].Role != "system" || !strings.Contains(msgs[0].Content, "历史摘要") {
		t.Fatalf("kernel history = %+v", msgs)
	}
	// Plain buildKernelHistory unchanged.
	if msgs := buildKernelHistory(rows); len(msgs) != 2 {
		t.Fatal("buildKernelHistory without summary changed behaviour")
	}
}

func TestLatestContextSummaryNotFound(t *testing.T) {
	store := newMemSessions(nil)
	rt := compactionRuntime(t, store)
	if _, _, err := rt.cfg.Sessions.LatestContextSummary(context.Background(), "s"); err == nil {
		t.Fatal("no checkpoint yet: want error")
	}
}

func TestSetContextSummaryNotFound(t *testing.T) {
	store := newMemSessions(nil)
	rt := compactionRuntime(t, store)
	if err := rt.cfg.Sessions.SetContextSummary(context.Background(), "missing", "s"); err == nil {
		t.Fatalf("SetContextSummary missing row = %v, want ErrNotFound", err)
	}
}
