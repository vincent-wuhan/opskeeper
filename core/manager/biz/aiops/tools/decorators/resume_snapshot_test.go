package decorators

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/basetool"
	"github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// TestReviewGate_ResumeSnapshotCaptured pins the creation-point wiring
// (open-webui-adopt-governance): an intercepted mutating call snapshots
// the per-call context into MutatingProposalEvent.ResumePayload.
func TestReviewGate_ResumeSnapshotCaptured(t *testing.T) {
	inner := &fakeTool{name: "host_restart_service", class: "write", result: `{"ok":true}`}
	spawner := &fakeReviewSpawner{plannedRes: &ReviewSpawnResult{TaskID: "agent-1", Result: "Decision: approve\nok"}}
	sink := &fakeProposalSink{}

	ctx := basetool.WithSessionID(context.Background(), "sess-42")
	ctx = basetool.WithLLMChoice(ctx, "openai", "gpt-4o-mini")
	ctx = basetool.WithSystemPrompt(ctx, "you are the coordinator")
	ctx = basetool.WithUsageIdentity(ctx, domain.UsageIdentity{AgentRole: "default"})
	ctx = basetool.WithTurnUserText(ctx, "重启 nginx")

	wrapped := WithReviewGate(inner, spawner, ReviewGateConfig{Sink: sink})
	opts := []basetool.InvokeOption{basetool.WithUserID(7), basetool.WithUserText("重启 nginx")}
	if _, err := wrapped.InvokableRun(ctx, `{}`, opts...); err != nil {
		t.Fatalf("approved call failed: %v", err)
	}
	if len(sink.inserts) != 1 {
		t.Fatalf("expected one insert, got %d", len(sink.inserts))
	}
	ev := sink.inserts[0]
	if ev.ResumePayload == nil {
		t.Fatalf("ResumePayload must be captured at creation point")
	}
	if ev.ResumeTruncated {
		t.Fatalf("small snapshot must not be truncated")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(*ev.ResumePayload), &m); err != nil {
		t.Fatalf("resume payload not valid JSON: %v", err)
	}
	for k, want := range map[string]any{
		"session_id":           "sess-42",
		"provider":             "openai",
		"model":                "gpt-4o-mini",
		"system_prompt_digest": "you are the coordinator",
		"user_message":         "重启 nginx",
		"agent_role":           "default",
	} {
		if m[k] != want {
			t.Errorf("%s = %v, want %v", k, m[k], want)
		}
	}
}

// TestReviewGate_ResumeSnapshotSparse pins the best-effort rule: a call
// whose ctx carries none of the context fields yields an empty JSON
// object, never fabricated values.
func TestReviewGate_ResumeSnapshotSparse(t *testing.T) {
	inner := &fakeTool{name: "host_restart_service", class: "write", result: `{"ok":true}`}
	spawner := &fakeReviewSpawner{plannedRes: &ReviewSpawnResult{TaskID: "a", Result: "Decision: approve"}}
	sink := &fakeProposalSink{}

	wrapped := WithReviewGate(inner, spawner, ReviewGateConfig{Sink: sink})
	if _, err := wrapped.InvokableRun(context.Background(), `{}`); err != nil {
		t.Fatalf("approved call failed: %v", err)
	}
	ev := sink.inserts[0]
	if ev.ResumePayload == nil {
		t.Fatalf("ResumePayload should still be captured (empty object)")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(*ev.ResumePayload), &m); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if len(m) != 0 {
		t.Fatalf("no ctx context must yield empty snapshot, got %v", m)
	}
}

// TestBuildResumeSnapshot_ProgressiveShrink pins the size policy: an
// over-cap snapshot shrinks the digest fields and ends marked
// truncated while small identity fields survive.
func TestBuildResumeSnapshot_ProgressiveShrink(t *testing.T) {
	big := strings.Repeat("y", 100*1024)
	payload, truncated := aiops.BuildResumeSnapshot(aiops.ResumeSnapshot{
		SessionID:          "sess-1",
		SystemPromptDigest: big,
		UserMessage:        "hi",
	})
	if !truncated {
		t.Fatal("oversize must be truncated")
	}
	if len(payload) > aiops.MaxResumePayloadBytes {
		t.Fatalf("payload %d exceeds cap", len(payload))
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if m["truncated"] != true || m["user_message"] != "hi" {
		t.Fatalf("small fields must survive: %v", m)
	}
	if d, _ := m["system_prompt_digest"].(string); len(d) > 2100 {
		t.Fatalf("digest should be capped near 2k, got %d chars", len(d))
	}
}
