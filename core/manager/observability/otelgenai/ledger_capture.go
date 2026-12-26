// ledger_capture.go — builds the ledger row from one settled attempt and
// hands it to the sink. Split from client.go so the decorator's body
// stays about the call and this file stays about the row.

package otelgenai

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigai"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"
)

// ledgerSourceChat is the fallback source when the constructor was not
// told which path it fronts, and the source written when a call's agent
// role names no known path.
const ledgerSourceChat = "chat"

// The sources a call's agent role can establish (change
// ai-usage-identity, group A.5; flow added by A.7). Spelled here rather
// than imported from model/aiops: the decorator is a shared observability
// package and must not depend on the ledger's tables, and
// TestLedgerSourceIsAlwaysAValueTheColumnAccepts holds these to the
// column's own CHECK list.
const (
	ledgerSourceInvestigator = "investigator"
	ledgerSourceLoop         = "loop"
	ledgerSourceFlow         = "flow"
)

// sourceFor decides which producing path one call is filed under.
//
// The decorator used to carry a single source for its whole life, chosen
// at the composition root, on the assumption that the root builds one
// client per path. It builds one and hands it to every path, so with that
// design all loop, investigator and flow usage was written as "chat". Now
// the call decides: the agent role a call site stamps on the context says
// which path it is, and the same decorator serves all of them.
//
// The rule is a prefix match on the role, because a path has several
// roles inside it: the investigator path stamps "investigator" for the
// spawned investigator and "investigator_hypothesis_verifier" /
// "investigator_report_extractor" for the model calls around it, and all
// three are the investigator's spend. The loop stamps each phase's name.
//
// A role that names no known path — a chat persona, a flow node, a caller
// this build has not met — falls back to the default, on purpose.
// ai_usage_records.source is CHECK-constrained to four values and rows go
// in by batch, so a value outside that list would fail the whole INSERT
// and the ledger would silently under-report. A mislabel loses truth about
// one column; a rejected batch loses the rows. Filing flow correctly needs
// the constraint widened, which is a migration tracked in the
// ai-usage-identity change (task A.7).
func sourceFor(role, fallback string) string {
	switch {
	case strings.HasPrefix(role, "investigator"):
		return ledgerSourceInvestigator
	case isLoopPhaseRole(role):
		return ledgerSourceLoop
	case strings.HasPrefix(role, "flow_"):
		// The flow designer's two seams both stamp a flow_ prefix
		// (flow_generate, flow_llm_node — core/domains/biz/flow). Until A.7
		// these were filed as the fallback (chat), because the CHECK list
		// did not carry flow and one out-of-list value fails the whole
		// INSERT batch.
		return ledgerSourceFlow
	default:
		return fallback
	}
}

// loopPhaseRoles is the closed set of names the loop stamps as agent
// roles: its phases. It is matched exactly and not by prefix because the
// phase names are ordinary words — "detected", "approved" — and a prefix
// rule on those would claim any caller that happened to be named like one.
var loopPhaseRoles = map[string]bool{
	"detected":     true,
	"correlated":   true,
	"investigated": true,
	"critiqued":    true,
	"approved":     true,
	"recovered":    true,
	"postmortem":   true,
	"failed":       true,
	"aborted":      true,
}

func isLoopPhaseRole(role string) bool { return loopPhaseRoles[role] }

// ledgerAttempt is what one settled Complete call knows about itself. It
// is a struct rather than a parameter list because every field is already
// decided by the time the row is built — nothing here is looked up.
type ledgerAttempt struct {
	routeID        string
	attempt        int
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
	// retryAfterMs is the provider-requested retry delay read off the
	// response headers via the Tune/OnResponse seam, nil when none was
	// observed. It is a hint, not a measurement of our own.
	retryAfterMs *int64
	// incomplete is decided by the decorator at the settled point: an
	// error return or a nil reply means the attempt produced nothing
	// settled. See client.Complete for the timing comment.
	incomplete bool
}

// captureLedger is the single write point. Nil sink = no-op, which is
// the ledger-off path: the row is not even built, so the disabled case
// costs one branch and nothing else, and the call's behaviour is exactly
// what it was before the ledger existed.
func (c *Client) captureLedger(ctx context.Context, a ledgerAttempt) {
	if c == nil || c.ledger == nil {
		return
	}
	c.ledger.Capture(ctx, a.toRecord(ctx, a.source(ctx, c.source)))
}

// source is the producing path this attempt is filed under: the call's
// own agent role when it names one, the decorator's default otherwise. See
// sourceFor.
func (a ledgerAttempt) source(ctx context.Context, fallback string) string {
	return sourceFor(domain.UsageIdentityFromContext(ctx).AgentRole, fallback)
}

// toRecord maps a settled attempt onto the ledger's vocabulary. Identity
// is read from ctx and nowhere else: an absent session becomes
// `unattributed`, never a guess (D3).
func (a ledgerAttempt) toRecord(ctx context.Context, source string) *LedgerRecord {
	rec := &LedgerRecord{
		RouteID:        a.routeID,
		Attempt:        a.attempt,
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
	rec.RetryAfterMs = a.retryAfterMs
	// Incomplete timing (open-webui-adopt-quick), decided once by the
	// decorator where the attempt settles: the two shapes that mean
	// "nothing settled" are the error return and the nil reply. A normal
	// reply whose finish_reason is anomalous (length truncation, content
	// filter) is deliberately NOT marked in phase 1 — the reply's stop
	// reason is not carried through PiG's settled message in a form this
	// decorator reads, and a half-informed guess would pollute the
	// column.
	rec.Incomplete = a.incomplete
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

// retryAfterFromHeaders extracts the provider's retry hint as
// milliseconds. Retry-After-Ms wins over Retry-After when both are
// present; Retry-After is seconds on the wire, so it is scaled. An
// unparseable or negative value yields nil — an untrustable hint is not
// stored. Header lookup is canonical (case-insensitive) because the map
// PiG hands over is whatever the adapter collected.
func retryAfterFromHeaders(headers map[string]string) *int64 {
	if len(headers) == 0 {
		return nil
	}
	hints := []struct {
		name  string
		scale int64
	}{
		{"Retry-After-Ms", 1},
		{"Retry-After", 1000},
	}
	for _, h := range hints {
		for k, v := range headers {
			if !strings.EqualFold(k, h.name) {
				continue
			}
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil || n < 0 {
				continue
			}
			ms := n * h.scale
			return &ms
		}
	}
	return nil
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

// observeRetryAfter wraps the caller's Tune with an OnResponse hook that
// reads the provider's retry hint off the response headers.
//
// PiG invokes StreamOptions.OnResponse with pigai.ProviderResponse (status
// + headers) before the stream is consumed, so the hint is visible even
// when the stream then errors — which is exactly when the column earns
// its keep. Both Retry-After (seconds) and Retry-After-Ms (milliseconds)
// are read; the first header present wins, milliseconds preferred when
// both appear. A non-2xx status is required: a Retry-After echoed on a
// success is not a retry hint. A malformed or out-of-range value is
// ignored rather than clamped — a hint we cannot trust is a hint we do
// not store.
//
// The decorator never sees StreamOptions directly, so this rides the
// same Tune seam observeResolvedKey does (a second Tune wrapper per
// ledger-on request; the ledger-off path stays untouched).
func observeRetryAfter(req *pigmodel.Request, dst **int64) {
	prev := req.Tune
	req.Tune = func(opts *pigai.StreamOptions) {
		if prev != nil {
			prev(opts)
		}
		if opts == nil || *dst != nil {
			return
		}
		prevHook := opts.OnResponse
		opts.OnResponse = func(ctx context.Context, resp pigai.ProviderResponse, model *pigai.Model) error {
			if prevHook != nil {
				if err := prevHook(ctx, resp, model); err != nil {
					return err
				}
			}
			if resp.Status < 200 || resp.Status >= 300 {
				*dst = retryAfterFromHeaders(resp.Headers)
			}
			return nil
		}
	}
}
