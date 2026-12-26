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
	// The retry caller stamps it on ctx (domain.WithUsageRoute); the
	// decorator mints one from the span trace when none was stamped.
	RouteID string
	// Attempt is the 1-based ordinal within the route: 1 for the first
	// try, 2 for the first retry, and so on. The caller that decided to
	// retry stamps it on ctx (domain.WithUsageAttempt); 0 means no attempt
	// chain was declared (single attempt, or a caller that does not retry).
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

	// Status is ok | error. ErrorClass is the closed five-way class from
	// pigmodel.ClassifyUpstreamError (model_not_found |
	// authentication_failed | rate_limited | server_failed |
	// upstream_error); "" on ok.
	Status     string
	ErrorClass string

	// RetryAfterMs is the retry delay the provider's own response header
	// asked for (Retry-After in seconds or Retry-After-Ms, whichever the
	// provider sent), nil when no header was observed. It is a hint the
	// provider gave, stored verbatim — never derived from the error
	// class.
	RetryAfterMs *int64

	// Incomplete marks an attempt that produced no settled reply: the
	// stream errored out or the call returned with nil. A retry of an
	// incomplete turn must not double-bill a "complete" row, and a
	// coverage read must be able to say how much of the window is
	// made of half-attempts. False on every settled reply.
	Incomplete bool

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
