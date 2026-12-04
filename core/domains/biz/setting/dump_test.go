package setting

import (
	"context"
	"testing"

	model "github.com/vincent-wuhan/opskeeper/core/domains/model/setting"
)

// AgentCallDumpEnabled is the gate on raw LLM payload capture
// (ai-session-audit D3). The default direction is the whole safety
// property: the flag must be off unless an admin explicitly wrote "true",
// because on means prompts (tool results included) start landing in a
// table. These tests pin the direction and the literal-value contract so a
// refactor cannot quietly widen "true" into "any non-empty value".

func TestAgentCallDumpEnabledDefaultsOff(t *testing.T) {
	svc := New(newFakeRepo(), nil)
	if got := svc.AgentCallDumpEnabled(context.Background()); got {
		t.Fatal("unset flag must read off: capture is opt-in, never ambient")
	}
}

func TestAgentCallDumpEnabledOnlyLiteralTrue(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"true", true},
		{"True", false},  // the setting writers write lowercase; anything else is off
		{"1", false},     // a non-empty off value must not be read as on
		{"yes", false},   // same
		{"false", false}, // an explicit off overrides nothing
		{"", false},      // an empty write is off, not a toggle
	} {
		repo := newFakeRepo()
		svc := New(repo, nil)
		if err := svc.Set(context.Background(), model.CategoryAgent, model.KeyAgentCallDumpEnabled, tc.value, false); err != nil {
			t.Fatalf("Set %q: %v", tc.value, err)
		}
		if got := svc.AgentCallDumpEnabled(context.Background()); got != tc.want {
			t.Errorf("AgentCallDumpEnabled with value %q = %v, want %v", tc.value, got, tc.want)
		}
	}
}

func TestAgentCallDumpEnabledReadsLiveValue(t *testing.T) {
	// The gate is consulted per LLM call through the dump hook, so a flip
	// must be visible on the next read without reconstructing the service.
	repo := newFakeRepo()
	svc := New(repo, nil)
	ctx := context.Background()
	if svc.AgentCallDumpEnabled(ctx) {
		t.Fatal("fresh service must read off")
	}
	if err := svc.Set(ctx, model.CategoryAgent, model.KeyAgentCallDumpEnabled, "true", false); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if !svc.AgentCallDumpEnabled(ctx) {
		t.Fatal("after an admin enables, the next read must see on")
	}
	if err := svc.Set(ctx, model.CategoryAgent, model.KeyAgentCallDumpEnabled, "false", false); err != nil {
		t.Fatalf("Set off: %v", err)
	}
	if svc.AgentCallDumpEnabled(ctx) {
		t.Fatal("after an admin disables, the next read must see off")
	}
}
