package aiops

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// call_dump.go — the ai_call_dumps table (ai-session-audit D3, tasks 2.2).
//
// One row per captured LLM wire payload: the exact bytes a provider adapter
// was about to write to the socket, observed at the transport boundary by
// pigmodel's DumpHook (core/pig/pigmodel/dump.go). The table is the audit
// counterpart of chat_messages — messages hold the *result* of a turn, a
// dump row holds the *request* behind it, and the two are deliberately
// separate tables: dump payloads carry the full prompt (tool results
// included, pre-redaction), so the table is the permission boundary the
// admin-only read endpoint enforces, and keeping the payload out of
// chat_messages keeps ListMessages' scan from ever touching megabyte rows.
//
// Size policy (design D3, 2026-12-02 correction): the repo has no object
// storage client — loop's storage_backend="oss" is a model-layer constant
// with no uploader behind it. Phase 1 is therefore inline-or-metadata:
// payloads up to dumpsink.MaxInlineBytes (1 MiB) are stored whole in
// payload_bytes_text; anything larger leaves only the transport metadata,
// the sha256 of the full bytes and Truncated=true — the over-limit fact is
// auditable, the full text is not replayable. StorageBackend is reserved
// for the phase-2 switch to an offload backend and stays "db" until one
// exists.

// CallDump lifecycle / storage constants. Use these instead of string
// literals so typos surface at compile time and grep finds the producers.
const (
	// DumpSourceChat marks a row captured on the interactive chat agent
	// path. Phase 2 sources (loop, investigator) get their own values so
	// per-source retention or redaction policies can key off it.
	DumpSourceChat = "chat"

	// DumpStatusOK / DumpStatusError are the CallDump.Status values. They
	// describe what the producer knew about the send AT CAPTURE TIME, not
	// a post-hoc outcome: the chat path's hook fires inside RoundTrip
	// before the response exists, so it can only attest "the payload was
	// captured" and writes ok (see the hook body in cmd/opskeeper).
	// Producers that observe the outcome (phase-2 sources) write error.
	DumpStatusOK    = "ok"
	DumpStatusError = "error"

	// DumpStorageBackendDB marks inline database storage. Reserved column:
	// when the repo grows an object-storage client this gains an "oss"
	// sibling (the loop/event_log.go precedent) and oversized payloads
	// move off the row instead of being dropped to metadata-only.
	DumpStorageBackendDB = "db"
)

// CallDump is one captured LLM wire payload.
//
// IDs are UUIDs (char(36)) like the rest of the aiops tables. SessionID is
// indexed for the per-session dump listing; MessageID is indexed and NULL
// because the capture point runs before the assistant row exists — see the
// field comment for why the correlation is not always fillable.
type CallDump struct {
	// ID is a UUIDv4, auto-filled by BeforeCreate when empty.
	ID string `gorm:"primaryKey;type:char(36);column:id"`

	// Source names the producing path ("chat" in phase 1). Not indexed:
	// every phase-1 row has the same value and an index would be dead
	// weight until a second source exists.
	Source string `gorm:"size:16;not null;default:'chat';column:source"`

	// SessionID is the chat session the call belonged to, when the
	// producer knows it. Empty (not NULL) when it does not: the pigmodel
	// DumpHook signature carries no session identity, and the capture
	// seam is a transport wrapper that must not reach back into caller
	// state (widening the hook signature would break wave-1's lock tests
	// that pin the hook contract). Indexed together with TS so the
	// per-session dump listing is an ordered index scan.
	SessionID string `gorm:"size:36;not null;default:'';column:session_id;index:idx_call_dumps_session_ts,priority:1"`

	// MessageID is the chat_messages assistant row the call produced,
	// when the producer can name it. NULL in phase 1: the dump is
	// captured before the assistant row is written, so the row id does
	// not exist yet at capture time — the association is by session + TS
	// proximity until a producer that owns both ids can link them.
	MessageID *string `gorm:"size:36;column:message_id;index:idx_call_dumps_message"`

	// TS is the capture (send) time, UTC.
	TS time.Time `gorm:"column:ts;not null;index:idx_call_dumps_session_ts,priority:2"`

	// Provider / Model / URL are the resolved call coordinates exactly as
	// the registry and the transport saw them — provider id, model slug,
	// and the endpoint the payload was about to reach (full URL; TEXT
	// because signed-query URLs can be long).
	Provider string `gorm:"size:64;not null;column:provider"`
	Model    string `gorm:"size:128;not null;column:model"`
	URL      string `gorm:"type:text;not null;column:url"`

	// Status is the transport outcome as known at capture time — see the
	// DumpStatus* constants for why phase-1 chat rows always read ok.
	Status string `gorm:"size:16;not null;default:'ok';check:status IN ('ok','error');column:status"`

	// Error is the transport error text when Status is error; NULL
	// otherwise (and always NULL in phase 1, where the outcome is not
	// observable at the capture seam).
	Error *string `gorm:"size:512;column:error"`

	// Attempt is the retry ordinal within one LLM call: 0 for the first
	// send, 1 for the first retry. A retry re-sends a payload that may
	// differ from the original, so the ordinal is what lets an auditor
	// tell which send a row describes.
	Attempt int `gorm:"not null;default:0;column:attempt"`

	// DurationMs is the call duration in milliseconds as known at capture
	// time. NULL = not measured (the phase-1 hook fires pre-send, so it
	// cannot know the duration; a measured 0ms is impossible, so 0 would
	// be a dishonest zero).
	DurationMs *int64 `gorm:"column:duration_ms"`

	// PayloadBytes is the full payload length in bytes — recorded even
	// when the payload itself is not stored, so an over-limit call is
	// auditable ("one 3MB send happened") from metadata alone.
	PayloadBytes int64 `gorm:"not null;default:0;column:payload_bytes"`

	// PayloadSha256 is the sha256 of the FULL payload, computed at
	// capture time regardless of size. For truncated rows it is the only
	// content attestation; for inline rows it lets a reader verify the
	// stored text was not edited after the fact.
	PayloadSha256 string `gorm:"size:64;not null;default:'';column:payload_sha256"`

	// Truncated marks the over-limit case: true means Payload (the
	// text column) is NULL and only metadata + sha256 survive (spec:
	// 超限标记不落全文).
	Truncated bool `gorm:"not null;default:false;column:truncated"`

	// StorageBackend is the storage destination. "db" (inline) in phase
	// 1; reserved for a phase-2 offload backend (loop's StorageBackendDB
	// precedent at model/loop/event_log.go).
	StorageBackend string `gorm:"size:16;not null;default:'db';column:storage_backend"`

	// Payload is the captured wire body, verbatim. NULL when Truncated —
	// the column is the 1MB-capped inline copy, never a partial one (a
	// partial payload would look replayable and mislead the drawer).
	// Column name payload_bytes_text to stay distinct from the numeric
	// payload_bytes column above; gorm maps both Go fields to the same
	// column name otherwise and the second write silently wins.
	Payload *string `gorm:"type:text;column:payload_bytes_text"`

	// ExpiresAt is the TTL deadline (default 7 days past capture). The
	// hourly sweeper deletes rows WHERE expires_at < now; indexed so the
	// sweep is an index range scan regardless of table size.
	ExpiresAt time.Time `gorm:"column:expires_at;not null;index"`
}

// TableName pins the table name. Explicit like every aiops model, so
// AutoMigrate lands "ai_call_dumps" and not a gorm-derived pluralization.
func (CallDump) TableName() string { return "ai_call_dumps" }

// BeforeCreate auto-fills ID with a UUIDv4 when missing, same contract as
// Session / Message.
func (d *CallDump) BeforeCreate(*gorm.DB) error {
	if d.ID == "" {
		d.ID = uuid.NewString()
	}
	return nil
}
