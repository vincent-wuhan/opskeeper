package aiops

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildResumeSnapshot_RoundTrip(t *testing.T) {
	payload, truncated := BuildResumeSnapshot(ResumeSnapshot{
		SessionID:               "sess-1",
		MessageID:               "msg-2",
		Provider:                "openai",
		Model:                   "gpt-4o-mini",
		SystemPromptDigest:      "you are a reviewer",
		UserMessage:             "重启 nginx",
		PriorToolResultsDigest:  `{"tool":"query_promql","ok":true}`,
		AgentRole:               "reviewer",
	})
	if truncated {
		t.Fatal("small snapshot must not be truncated")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		t.Fatalf("payload not valid JSON: %v", err)
	}
	if m["session_id"] != "sess-1" || m["model"] != "gpt-4o-mini" || m["agent_role"] != "reviewer" {
		t.Fatalf("fields lost in round trip: %v", m)
	}
	if _, ok := m["truncated"]; ok {
		t.Fatalf("truncated marker must be absent when false")
	}

	// ResumeContext reads it back.
	p := MutatingProposal{ResumePayload: &payload}
	got, ok := p.ResumeContext()
	if !ok || got["session_id"] != "sess-1" {
		t.Fatalf("ResumeContext = %v, ok=%v", got, ok)
	}
}

func TestBuildResumeSnapshot_Empty(t *testing.T) {
	payload, truncated := BuildResumeSnapshot(ResumeSnapshot{})
	if truncated {
		t.Fatal("empty snapshot must not be truncated")
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		t.Fatalf("empty snapshot must still be valid JSON: %v", err)
	}
	if len(m) != 0 {
		t.Fatalf("empty snapshot should carry no fields, got %v", m)
	}
}

func TestBuildResumeSnapshot_OversizeTruncates(t *testing.T) {
	big := strings.Repeat("x", 200*1024)
	payload, truncated := BuildResumeSnapshot(ResumeSnapshot{
		SessionID:          "sess-1",
		SystemPromptDigest: big,
		UserMessage:        big,
	})
	if !truncated {
		t.Fatal("oversize snapshot must be marked truncated")
	}
	if len(payload) > MaxResumePayloadBytes {
		t.Fatalf("payload %d bytes exceeds cap %d", len(payload), MaxResumePayloadBytes)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		t.Fatalf("truncated payload not valid JSON: %v", err)
	}
	if m["truncated"] != true {
		t.Fatalf("in-body truncated marker missing")
	}
	if m["session_id"] != "sess-1" {
		t.Fatalf("small fields must survive truncation, got %v", m)
	}
}

func TestResumeContext_MissingOrCorrupt(t *testing.T) {
	if _, ok := (&MutatingProposal{}).ResumeContext(); ok {
		t.Fatal("nil payload must read back not-ok")
	}
	empty := ""
	if _, ok := (&MutatingProposal{ResumePayload: &empty}).ResumeContext(); ok {
		t.Fatal("empty payload must read back not-ok")
	}
	junk := "not json"
	if _, ok := (&MutatingProposal{ResumePayload: &junk}).ResumeContext(); ok {
		t.Fatal("corrupt payload must read back not-ok")
	}
}

func TestTruncateRunes_KeepsValidUTF8(t *testing.T) {
	s := strings.Repeat("中", 100) // 300 bytes
	got := truncateRunes(s, 10)
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("truncated string should end with ellipsis: %q", got)
	}
	if len(got) > 10+3 { // cut bytes + ellipsis
		t.Fatalf("truncated string too long: %d", len(got))
	}
	// Must remain valid UTF-8 (json.Marshal would otherwise mangle).
	if _, err := json.Marshal(got); err != nil {
		t.Fatalf("truncated string not valid UTF-8: %v", err)
	}
}
