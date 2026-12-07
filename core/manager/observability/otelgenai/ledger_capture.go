// ledger_capture.go — builds the ledger row from one settled attempt and
// hands it to the sink. Split from client.go so the decorator's body
// stays about the call and this file stays about the row.

package otelgenai

import (
	"context"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigai"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"
)

// ledgerSourceChat is the fallback source when the constructor was not
// told which path it fronts.
const ledgerSourceChat = "chat"

// ledgerAttempt is what one settled Complete call knows about itself. It
// is a struct rather than a parameter list because every field is already
// decided by the time the row is built — nothing here is looked up.
type ledgerAttempt struct {
	routeID        string
	spanID         trace.SpanID
	provider       string
	modelRequested string
	modelServed    string
	// elapsed is total_ms: call start -> reply settled. It is the same
	// aperture loop/llm_caller.go and agent.go use for LatencyMs.
	elapsed time.Duration
	// usage is ObserveUsage's value on success and the zero Usage on
	// error: a failed call reported no tokens and the row says so.
	usage pigai.Usage
	err   error
	// keyFP is the SHA-256 prefix of the resolved provider key, "" when
	// the producer had no key identity. Never the raw key.
	keyFP string
}

// captureLedger is the single write point. Nil sink = no-op, which is
// the ledger-off path: the row is not even built, so the disabled case
// costs one branch and nothing else, and the call's behaviour is exactly
// what it was before the ledger existed.
func (c *Client) captureLedger(ctx context.Context, a ledgerAttempt) {
	if c == nil || c.ledger == nil {
		return
	}
	c.ledger.Capture(ctx, a.toRecord(ctx, c.source))
}

// toRecord maps a settled attempt onto the ledger's vocabulary. Identity
// is read from ctx and nowhere else: an absent session becomes
// `unattributed`, never a guess (D3).
func (a ledgerAttempt) toRecord(ctx context.Context, source string) *LedgerRecord {
	rec := &LedgerRecord{
		RouteID:        a.routeID,
		Attempt:        0,
		Source:         source,
		SessionID:      LedgerSessionUnattributed,
		ProviderID:     a.provider,
		KeyFingerprint: a.keyFP,
		ModelRequested: a.modelRequested,
		ModelServed:    a.modelServed,
		InputTokens:    int64(a.usage.Input),
		OutputTokens:   int64(a.usage.Output),
		TotalTokens:    int64(a.usage.TotalTokens),
		TotalMs:        ms(a.elapsed),
		Status:         ledgerStatusOK,
		SpanID:         a.spanID.String(),
		Usage:          a.usage,
	}
	// Cache and reasoning segments are pointers on the ledger because
	// "provider did not report" and "provider reported zero" price
	// differently (D4). PiG's Usage has plain ints for the cache fields,
	// which cannot express that distinction, so they are surfaced only
	// when non-zero; Reasoning is already a pointer upstream and passes
	// through as-is.
	if a.usage.CacheRead != 0 {
		v := int64(a.usage.CacheRead)
		rec.CacheReadTokens = &v
	}
	if a.usage.CacheWrite != 0 {
		v := int64(a.usage.CacheWrite)
		rec.CacheWriteTokens = &v
	}
	if a.usage.Reasoning != nil {
		v := int64(*a.usage.Reasoning)
		rec.ReasoningTokens = &v
	}
	if a.usage.Cost.Total != 0 {
		cost := a.usage.Cost.Total
		rec.CostReportedUSD = &cost
	}

	if id := domain.UsageIdentityFromContext(ctx); !id.IsZero() {
		if id.SessionID != "" {
			rec.SessionID = id.SessionID
		}
		rec.TaskID = id.TaskID
		rec.IncidentID = id.IncidentID
		rec.UserID = id.UserID
		rec.AgentRole = id.AgentRole
	}

	if a.err != nil {
		rec.Status = ledgerStatusError
		rec.ErrorClass = classifyError(a.err)
	}
	return rec
}

// newRouteID mints the route id for one logical request.
//
// It reuses the span's trace id rather than drawing a fresh uuid: the
// trace is already the id a caller's retries share (each Complete is a
// new span under the same trace), so route_id == trace_id gives the
// attempt chain a stable key without a second id to propagate. When the
// tracer is not recording the trace id is zero; a fresh uuid is drawn
// then so the row is still self-consistent and never collides with every
// other unsampled row on all zeros.
func newRouteID(sc trace.SpanContext) string {
	if sc.HasTraceID() {
		return sc.TraceID().String()
	}
	return uuid.NewString()
}

// modelServed is the model the provider reported back on the reply, or
// "" when no reply arrived (the row keeps ModelRequested either way).
func modelServed(reply *pigai.AssistantMessage) string {
	if reply == nil {
		return ""
	}
	return reply.Model
}

// observeResolvedKey wraps the caller's Tune so the registry's resolved
// credential passes through a fingerprint on its way to the provider.
//
// The decorator never sees StreamOptions directly: the registry fills the
// key in after resolving the selection and hands the struct to Tune.
// Wrapping Tune is the documented seam (pigmodel.Request.Tune) and costs
// one closure per call; the raw key is hashed inside the wrapper and is
// not retained past it. An inner that never calls Tune yields an empty
// fingerprint — the honest answer for "producer had no key identity".
func observeResolvedKey(req *pigmodel.Request, dst *string) {
	prev := req.Tune
	req.Tune = func(opts *pigai.StreamOptions) {
		if prev != nil {
			prev(opts)
		}
		if opts != nil && *dst == "" {
			*dst = keyFingerprint(opts.APIKey)
		}
	}
}
