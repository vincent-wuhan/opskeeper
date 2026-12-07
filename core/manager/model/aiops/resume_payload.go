package aiops

import (
	"encoding/json"
)

// ResumePayload constants. The snapshot is the "in what context" half
// of an approved mutating proposal (ArgsJSON is the "what" half); it
// is best-effort context captured at proposal-creation time so an
// executor can re-run the tool after a human approves, mirroring
// open-webui's build_tool_approval_resume_payload field list.
const (
	// MaxResumePayloadBytes caps the serialized resume_payload. Larger
	// snapshots are field-wise truncated and ResumeTruncated is set,
	// following the ai_call_dumps truncated precedent.
	MaxResumePayloadBytes = 64 * 1024

	// DefaultFieldCapBytes caps any single free-text field (system
	// prompt digest, user message, prior tool results) inside the
	// snapshot, so one huge field cannot crowd out the others.
	DefaultFieldCapBytes = 2048
)

// ResumeSnapshot is the structured resume context captured when a
// mutating proposal is created. Fields the caller could not obtain are
// left empty (never fabricated) — see BuildResumeSnapshot. Serialized
// to JSON for MutatingProposal.ResumePayload; consumers read it back
// via MutatingProposal.ResumeContext.
type ResumeSnapshot struct {
	// SessionID / MessageID locate the coordinator chat that issued the
	// proposal (MessageID is the proposal's containing message, when
	// the persistence layer had one).
	SessionID string `json:"session_id,omitempty"`
	MessageID string `json:"message_id,omitempty"`

	// Model / Provider are the model selection in effect for the turn
	// that produced the proposal (the coordinator's choice, or the
	// persona-bound override for worker turns).
	Model    string `json:"model,omitempty"`
	Provider string `json:"provider,omitempty"`

	// SystemPromptDigest is the composed system prompt, truncated to
	// keep the row small.
	SystemPromptDigest string `json:"system_prompt_digest,omitempty"`

	// UserMessage is the triggering user turn's verbatim text,
	// truncated.
	UserMessage string `json:"user_message,omitempty"`

	// PriorToolResultsDigest summarizes tool results earlier in the
	// same turn (joined, truncated). Empty when the caller had no
	// transcript access.
	PriorToolResultsDigest string `json:"prior_tool_results_digest,omitempty"`

	// AgentRole is the persona name the proposing turn ran as
	// ("default" for the coordinator, the agent `name` for workers).
	AgentRole string `json:"agent_role,omitempty"`

	// Truncated mirrors ResumeTruncated inside the JSON body so a
	// consumer reading only the payload (not the row) still knows.
	Truncated bool `json:"truncated,omitempty"`
}

// BuildResumeSnapshot serializes snap into a resume_payload string.
// Each free-text digest field is capped at DefaultFieldCapBytes (a
// single huge field must not crowd out the others); the whole JSON is
// additionally capped at MaxResumePayloadBytes. Truncated is true
// whenever any content was cut — mirroring the ai_call_dumps
// truncated precedent: the flag means "the stored text is not the
// complete capture", not merely "the row hit the 64KB ceiling".
// The returned string is always valid JSON.
func BuildResumeSnapshot(snap ResumeSnapshot) (string, bool) {
	truncated := false
	applyCap := func(s string, capBytes int) string {
		if len(s) <= capBytes {
			return s
		}
		truncated = true
		return truncateRunes(s, capBytes)
	}

	snap.SystemPromptDigest = applyCap(snap.SystemPromptDigest, DefaultFieldCapBytes)
	snap.UserMessage = applyCap(snap.UserMessage, DefaultFieldCapBytes)
	snap.PriorToolResultsDigest = applyCap(snap.PriorToolResultsDigest, DefaultFieldCapBytes)

	raw, err := json.Marshal(snap)
	if err != nil {
		// Non-serializable values cannot occur (all strings/bool), but
		// stay safe: return an empty payload rather than failing the
		// proposal insert.
		return "", truncated
	}
	if len(raw) <= MaxResumePayloadBytes {
		if truncated {
			snap.Truncated = true
			if raw2, err2 := json.Marshal(snap); err2 == nil {
				return string(raw2), true
			}
		}
		return string(raw), truncated
	}
	// Whole-body ceiling hit (pathological: many future fields): drop
	// the digests entirely rather than emitting an oversized row.
	snap.SystemPromptDigest = ""
	snap.UserMessage = ""
	snap.PriorToolResultsDigest = ""
	snap.Truncated = true
	raw, err = json.Marshal(snap)
	if err != nil {
		return "", true
	}
	return string(raw), true
}

// truncateRunes caps s to maxBytes bytes without splitting a UTF-8
// rune, appending an ellipsis when cut. Empty input stays empty.
func truncateRunes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := s[:maxBytes]
	// Back off to a rune boundary so the JSON stays valid UTF-8.
	for len(cut) > 0 && (cut[len(cut)-1]&0xC0) == 0x80 {
		cut = cut[:len(cut)-1]
	}
	return cut + "…"
}

// ResumeContext parses ResumePayload back into a map for the executor
// seam (integration consumes this after approval). Returns (nil,
// false) when the payload is absent or not valid JSON — callers must
// treat a missing snapshot as "no resume context captured", never as
// an execution blocker.
func (p *MutatingProposal) ResumeContext() (map[string]any, bool) {
	if p == nil || p.ResumePayload == nil || *p.ResumePayload == "" {
		return nil, false
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(*p.ResumePayload), &out); err != nil {
		return nil, false
	}
	return out, true
}
