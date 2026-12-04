// ledger.go — the write port the gen_ai.chat decorator double-writes to
// (ai-observability D1 "写入路径与 span 同点产生" / D2 path A, tasks 1.3).
//
// This file carries the port and nothing else, so the LEDGER group's
// writer package and this decorator can be built against each other
// without either importing the other's package. The decorator depends on
// the one-method interface below; usagewriter satisfies it with Capture.

package otelgenai

import (
	"context"

	"github.com/vincent-wuhan/opskeeper/core/pig/pigai"
)

// LedgerRecord is the non-sensitive metadata one provider attempt leaves
// in the usage ledger. It is the decorator's vocabulary, mapped onto the
// ledger's own row type by whoever adapts Capture; no prompt, completion
// or tool payload rides on it. Every field is either a count, an id, a
// duration, or a fingerprint.
type LedgerRecord struct {
	// RouteID ties the attempts of one logical request together (D5).
	// The decorator mints one per Complete call — see routeID.
	RouteID string
	// Attempt is the 0-based ordinal within the route. The decorator
	// always writes 0: a retry re-enters Complete, and which attempt
	// this is belongs to the caller that decided to retry (3.2).
	Attempt int
	// Source names the producing path (chat/investigator/loop/higress).
	Source string

	// Identity chain (D3). Read from ctx; nothing here is ever inferred
	// from content. SessionID is "unattributed" when ctx carried none.
	SessionID  string
	TaskID     string
	IncidentID string
	UserID     string
	AgentRole  string

	// ProviderID is the catalog id; KeyFingerprint is the SHA-256 prefix
	// of the provider API key — the raw key never leaves StreamOptions.
	ProviderID     string
	KeyFingerprint string

	// Three-level model identity. Requested is what the caller pinned
	// ("" = cluster default), Served is what the provider reported back
	// on the reply, Upstream is left to the ledger adapter.
	ModelRequested string
	ModelServed    string
	ModelUpstream  string

	// Token segments, read off reply.ObserveUsage(). The pointers are
	// nil when the provider did not report the segment — a missing
	// segment is not a free segment (D4).
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  *int64
	CacheWriteTokens *int64
	ReasoningTokens  *int64
	TotalTokens      int64

	// TTFTMs is nil: time-to-first-token is not observable from the
	// settled reply the decorator reads (upstream does not surface it).
	TotalMs *int64
	TTFTMs  *int64

	// CostReportedUSD is PiG's own figure (usage.Cost.Total); nil when
	// the provider priced nothing. CostComputedUSD is the ledger's.
	CostReportedUSD *float64

	// Status is ok | error. ErrorClass is coarse and non-content:
	// timeout / canceled / auth / rate_limit / server_error /
	// client_error / error; "" on ok.
	Status     string
	ErrorClass string

	// SpanID is the gen_ai.chat span emitted at the same ObserveUsage
	// point, hex, so ledger rows and Tempo spans can be reconciled (1.6).
	// Empty when the tracer is not recording.
	SpanID string

	// Usage is PiG's raw accounting, kept alongside the flat segments so
	// an adapter that wants the cost breakdown (input/output/cache
	// components) does not have to re-derive it. Not persisted as-is.
	Usage pigai.Usage
}

// LedgerSink is the write port. Capture must return promptly and must not
// block the model call path; the async/batch behaviour is the sink's.
//
// Implemented by *usagewriter.Writer through a small adapter (or directly
// once the two packages meet at the composition root). A nil sink means
// the ledger is off: the decorator then behaves exactly as it did before
// the ledger existed.
type LedgerSink interface {
	Capture(ctx context.Context, rec *LedgerRecord)
}
