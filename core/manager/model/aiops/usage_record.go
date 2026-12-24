package aiops

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// usage_record.go — the ai_usage_records table (ai-observability D1, tasks 1.1).
//
// One row per provider attempt. It is the single source of truth for AI
// usage and cost: the gen_ai.chat span that otelgenai emits is sampled and
// short-retained, this row is neither. No prompt/completion content is
// stored here — only metadata, mirroring otelgenai's non-sensitive rule.
//
// Placement: the ledger lives in model/aiops next to CallDump because its
// first producer is the PiG completer the aiops chat path already uses and
// its writer is biz/aiops/usagewriter. The table itself is cross-consumer
// (session views, provider health, budgets, incident join), but that is a
// property of readers, not of the model: every reader imports this package
// already. A model/observability package would only add a second home for
// ai_* tables (ai_price_tables / ai_budgets are slated for the same D1
// migration plan).

// UsageRecord source values (D2). chat is the phase-1 default; the others
// are reserved so the CHECK constraint does not need a migration when a
// second producer arrives.
const (
	UsageSourceChat         = "chat"
	UsageSourceInvestigator = "investigator"
	UsageSourceLoop         = "loop"
	UsageSourceHigress      = "higress"
	// UsageSourceFlow is the flow designer's two model seams (flow_generate:
	// natural-language → graph; flow_llm_node: an llm node's inference). It
	// exists so those calls stop being filed as chat — the mislabel A.5
	// accepted rather than break the whole INSERT batch, and A.7 widens the
	// constraint to retire.
	UsageSourceFlow = "flow"
)

// UsageRecord status values (CHECK-constrained on both MySQL and SQLite).
const (
	UsageStatusOK    = "ok"
	UsageStatusError = "error"
)

// UsageSessionUnattributed is the session_id written when the caller
// supplied none (D3): rows are bucketed explicitly, never guessed from
// content.
const UsageSessionUnattributed = "unattributed"

// UsageCurrencyDefault is the currency written when the producer did not
// name one. Both cost columns are denominated in it.
const UsageCurrencyDefault = "USD"

// UsageRecord is one provider attempt.
type UsageRecord struct {
	// ID is a UUIDv4, auto-filled by BeforeCreate when empty.
	ID string `gorm:"primaryKey;type:char(36);column:id"`

	// TS is the attempt's completion time, UTC. Indexed for the time
	// window every query starts with.
	TS time.Time `gorm:"column:ts;not null;index"`

	// RouteID identifies one logical request; every failover attempt of
	// that request shares it (D5). Attempt is the 0-based ordinal within
	// the route. Indexed on route_id so the attempt chain is one lookup.
	RouteID string `gorm:"size:36;not null;default:'';column:route_id;index"`
	Attempt int    `gorm:"not null;default:0;column:attempt"`

	// Source names the producing path. See UsageSource*.
	Source string `gorm:"size:16;not null;default:'chat';check:source IN ('chat','investigator','loop','higress','flow');column:source"`

	// Identity chain (D3). SessionID is indexed — the session views
	// aggregate on it; it is UsageSessionUnattributed when unknown. The
	// rest are plain strings, empty when absent: they are join keys for
	// IAM / runtimemgmt / incident, read by filter, not by scan.
	// UserID / ConsumerKey are ids, never credentials.
	SessionID   string `gorm:"size:64;not null;default:'';column:session_id;index"`
	TaskID      string `gorm:"size:36;not null;default:'';column:task_id"`
	IncidentID  string `gorm:"size:36;not null;default:'';column:incident_id"`
	UserID      string `gorm:"size:64;not null;default:'';column:user_id"`
	AgentRole   string `gorm:"size:64;not null;default:'';column:agent_role"`
	ConsumerKey string `gorm:"size:128;not null;default:'';column:consumer_key"`

	// Provider chain. ProviderID is the catalog id (llmpig directory);
	// renames keep historical rows readable because the id is stable.
	//
	// KeyFingerprint is the SHA-256 of the provider API key, hex, first
	// 16 chars (64 bits). The raw key is NEVER written here or anywhere in
	// this table: the fingerprint exists only to tell "which key made this
	// call" apart for quota / leak attribution, and a 64-bit prefix of a
	// high-entropy secret cannot be reversed to the secret. Empty when the
	// producer had no key identity.
	ProviderID     string `gorm:"size:64;not null;default:'';column:provider_id;index:idx_usage_provider_ts,priority:1"`
	KeyFingerprint string `gorm:"size:16;not null;default:'';column:key_fingerprint"`

	// Three-level model identity. Requested is what the caller asked for,
	// Served is what PiG resolved to and the provider reported, Upstream
	// is the provider's own name for the model behind an alias. Indexed
	// with ProviderID under TS for the per-model time-series reads.
	ModelRequested string `gorm:"size:128;not null;default:'';column:model_requested"`
	ModelServed    string `gorm:"size:128;not null;default:'';column:model_served"`
	ModelUpstream  string `gorm:"size:128;not null;default:'';column:model_upstream"`

	// Token segments. CacheRead / CacheWrite / Reasoning are nullable:
	// NULL = provider did not report the segment, 0 = reported zero. The
	// distinction matters for cost_computed (D4): a missing segment is
	// not a free segment.
	InputTokens      int64  `gorm:"not null;default:0;column:input_tokens"`
	OutputTokens     int64  `gorm:"not null;default:0;column:output_tokens"`
	CacheReadTokens  *int64 `gorm:"column:cache_read_tokens"`
	CacheWriteTokens *int64 `gorm:"column:cache_write_tokens"`
	ReasoningTokens  *int64 `gorm:"column:reasoning_tokens"`

	// Duration breakdown. Phase 1 fills only TotalMs and TTFTMs (when the
	// producer measured time-to-first-token); OwnMs / QueuedMs / Retried
	// are reserved columns the PiG reply does not carry yet and stay
	// NULL until a producer can measure them (tasks 3.3). TotalMs is
	// nullable for the same honesty rule: NULL = not measured.
	TotalMs  *int64 `gorm:"column:total_ms"`
	TTFTMs   *int64 `gorm:"column:ttft_ms"`
	OwnMs    *int64 `gorm:"column:own_ms"`
	QueuedMs *int64 `gorm:"column:queued_ms"`
	Retried  *int64 `gorm:"column:retried"`

	// Cost dual value (D4). Reported comes from the producer (PiG
	// usage.Cost / gateway); Computed from the price-table snapshot at
	// write time. Readers prefer Reported, fall back to Computed. Both
	// NULL = unknown. Currency defaults to USD.
	CostReportedUSD *float64 `gorm:"column:cost_reported_usd"`
	CostComputedUSD *float64 `gorm:"column:cost_computed_usd"`
	Currency        string   `gorm:"size:8;not null;default:'USD';column:currency"`

	// Status is the attempt outcome; ErrorClass is the closed five-way
	// classification from pigmodel.ClassifyUpstreamError
	// (model_not_found / authentication_failed / rate_limited /
	// server_failed / upstream_error), empty on ok.
	Status     string `gorm:"size:16;not null;default:'ok';check:status IN ('ok','error');index;column:status"`
	ErrorClass string `gorm:"size:64;not null;default:'';column:error_class"`

	// RetryAfterMs is the retry delay the provider's own response header
	// asked for (Retry-After scaled to ms, or Retry-After-Ms verbatim),
	// observed on a non-2xx response. Nullable: NULL = the provider gave
	// no hint, 0 = the provider gave an explicit zero.
	RetryAfterMs *int64 `gorm:"column:retry_after_ms"`

	// Incomplete marks an attempt that produced no settled reply (error
	// return or nil reply — see the otelgenai decorator's settled-point
	// comment). Default false; a coverage read uses it to say how much
	// of the window is half-attempts.
	Incomplete bool `gorm:"not null;default:false;column:incomplete"`

	// SpanID is the otel span id of the gen_ai.chat span produced at the
	// same ObserveUsage point, so the reconciliation job (tasks 1.6) can
	// diff ledger against Tempo. Empty when tracing is off.
	SpanID string `gorm:"size:32;not null;default:'';column:span_id"`
}

// TableName pins the table name explicitly, like every aiops model.
func (UsageRecord) TableName() string { return "ai_usage_records" }

// BeforeCreate auto-fills ID with a UUIDv4 when missing.
func (r *UsageRecord) BeforeCreate(*gorm.DB) error {
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	return nil
}

// KeyFingerprint computes the stored form of a provider API key: hex
// SHA-256, first 16 chars. Empty input yields the empty fingerprint. The
// digest is taken over the raw key so two catalogs that share a key agree.
func KeyFingerprint(rawKey string) string {
	if rawKey == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(rawKey))
	return hex.EncodeToString(sum[:])[:16]
}
