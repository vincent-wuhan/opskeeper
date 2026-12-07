// Package otelgenai records OpenTelemetry spans for GenAI calls. Only
// non-sensitive metadata is emitted: provider/model, message and tool
// counts, token usage, retrieval cardinality, and bounded error
// classification.
//
// It decorates a pigmodel.Completer rather than owning a client. The
// difference is not cosmetic: a decorator that took an interface with its
// own request and response types would have to re-state the fields it
// wanted to measure, and the list would rot — a new PiG content block
// would be invisible here while still being billed. Reading the reply PiG
// actually produced is the only version of this that cannot go stale.
package otelgenai

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/vincent-wuhan/opskeeper/core/pig/pigai"

	"github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"
)

const tracerName = "opskeeper.otelgenai"

// Client decorates a model completer with OTel GenAI semantic attributes,
// and — when a ledger sink is injected — double-writes the same usage to
// the AI usage ledger at the point the span is produced.
type Client struct {
	inner  pigmodel.Completer
	tracer trace.Tracer
	// ledger is the optional usage-ledger write port. nil = ledger off,
	// and Complete then does exactly what it did before the ledger
	// existed: one span, nothing else.
	ledger LedgerSink
	// source names the producing path on the ledger row. It is a
	// constructor decision because the decorator is built once per
	// process at the composition root, which is the only place that knows
	// whether this client fronts the chat, investigator or loop path.
	source string
}

// NewClient wraps inner. A nil inner returns nil so callers can keep
// optional model wiring unchanged. The ledger is off: this is the
// pre-ledger constructor and its behaviour is byte-for-byte what it was.
func NewClient(inner pigmodel.Completer) *Client {
	if inner == nil {
		return nil
	}
	return &Client{inner: inner, tracer: otelTracer()}
}

// NewClientWithLedger wraps inner and double-writes each attempt to
// ledger. A nil ledger is accepted and means "off", so a composition
// root that gates the writer on a flag can pass the nil/disabled writer
// through without a second branch. source names the producing path
// (chat | investigator | loop | higress); empty falls back to chat,
// which is the ledger's own default and the phase-1 producer.
//
// The sink must not block: Capture is called on the model call's own
// goroutine, after the reply has settled, and the ledger's async/batch
// behaviour is the sink's to provide.
func NewClientWithLedger(inner pigmodel.Completer, ledger LedgerSink, source string) *Client {
	if inner == nil {
		return nil
	}
	if source == "" {
		source = ledgerSourceChat
	}
	return &Client{inner: inner, tracer: otelTracer(), ledger: ledger, source: source}
}

// Complete calls the wrapped provider and records one gen_ai.chat span.
//
// The request attributes are read off the transcript the caller built, not
// off a count the caller passed in. That is what makes them trustworthy: a
// caller cannot forget to update a counter when it adds a message, and the
// span cannot disagree with the bytes that went to the provider.
//
// The ledger write hangs off the same two points the span does — the
// error return and the ObserveUsage read — so a row and its span are
// produced together or not at all (design D1). The span id goes on the
// row, which is what lets the reconciliation job diff one against the
// other.
func (c *Client) Complete(ctx context.Context, req pigmodel.Request) (*pigai.AssistantMessage, error) {
	if c == nil || c.inner == nil {
		return nil, errors.New("otelgenai: nil client")
	}

	provider, model := req.Selection.Provider, req.Selection.Model
	if provider == "" {
		provider = "default"
	}
	if model == "" {
		model = "default"
	}

	// The transcript is normalized so the count matches what the provider
	// is actually sent, including the leading system message PiG folds the
	// system prompt and tool list into. Counting req.Messages instead would
	// under-report every turn by one, on every request, silently.
	messageCount, toolCount := 0, len(req.Tools)
	if transcript, err := pigmodel.NewTranscript(req); err == nil {
		messageCount = len(transcript.Messages())
	} else {
		// A transcript PiG will refuse is still worth a span: the failure
		// is the interesting part, and a span that omits it leaves the
		// request invisible exactly when something went wrong.
		messageCount = len(req.Messages)
	}

	ctx, span := c.tracer.Start(ctx, "gen_ai.chat",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("gen_ai.operation.name", "chat"),
			attribute.String("gen_ai.system", string(provider)),
			attribute.String("gen_ai.request.model", model),
			attribute.Int("opskeeper.genai.request.message_count", messageCount),
			attribute.Int("opskeeper.genai.request.tool_count", toolCount),
		),
	)
	defer span.End()

	// One route id per logical request, minted where the span is. The
	// registry behind `inner` does not fail over between providers inside
	// a single Complete — a retry re-enters this method with a fresh ctx
	// and a fresh span — so the honest unit a decorator can see is "one
	// Complete call", and that is what RouteID identifies here. When the
	// routing layer grows an in-call failover (tasks 3.2) it will own
	// the id and pass it down; until then a caller that wants to tie its
	// own retries together puts a TraceID on ctx and the rows line up by
	// trace, which is the same guarantee at one level up.
	routeID := newRouteID(span.SpanContext())

	// Key fingerprint, only when the ledger is on. req is the caller's
	// copy by value, so wrapping Tune here cannot leak back; and with no
	// sink the wrap is skipped entirely so the ledger-off path is
	// untouched. The raw key is hashed inside observeResolvedKey's
	// closure and never stored on the row.
	var keyFP string
	var retryAfterMs *int64
	if c.ledger != nil {
		observeResolvedKey(&req, &keyFP)
		// retry_after_ms observation rides the same Tune seam the key
		// fingerprint does: PiG surfaces the provider's response headers
		// through StreamOptions.OnResponse (ai.ProviderResponse carries
		// status + headers, invoked before the stream is consumed), and
		// Tune is the documented place a decorator adds one. Only
		// non-2xx responses are inspected — a Retry-After on a success
		// is not a retry hint.
		observeRetryAfter(&req, &retryAfterMs)
	}

	callStart := time.Now()

	reply, err := c.inner.Complete(ctx, req)

	// Incomplete is decided here, at the settled point, and nowhere
	// later: an error return or a nil reply means the attempt produced
	// no settled reply (stream broke, provider refused, or the
	// documented-impossible nil/nil shape). A normal reply with an
	// anomalous finish_reason is NOT incomplete in phase 1 — the stop
	// reason is not observable from the settled reply this decorator
	// reads, and guessing would corrupt the column (see ledger_capture).
	incomplete := err != nil || reply == nil

	// The attempt is settled here and nowhere earlier: success, provider
	// error and the (documented-impossible) nil reply all land on this one
	// capture, so a row and its span are produced together or not at all
	// (design D1). On error the span carries no usage and neither does
	// the row — a failed call reported no tokens, and the row says so.
	var usage pigai.Usage
	if reply != nil {
		// pigai.AssistantMessage.ObserveUsage returns a value, so a provider
		// that reported no usage yields zeros rather than a nil to
		// dereference. That is a different contract from
		// agent.AssistantMessage, whose returns a pointer and does have to
		// be nil-checked — see pigagent.UsageOf, which is where a loop's
		// turn total is folded.
		usage = reply.ObserveUsage()
		span.SetAttributes(
			attribute.String("gen_ai.response.model", reply.Model),
			attribute.Int("gen_ai.usage.input_tokens", usage.Input),
			attribute.Int("gen_ai.usage.output_tokens", usage.Output),
			attribute.Int("gen_ai.usage.total_tokens", usage.TotalTokens),
			attribute.Float64("gen_ai.usage.cost_usd", usage.Cost.Total),
		)
	}
	c.captureLedger(ctx, ledgerAttempt{
		routeID:        routeID,
		spanID:         span.SpanContext().SpanID(),
		provider:       string(provider),
		modelRequested: string(req.Selection.Model),
		modelServed:    modelServed(reply),
		elapsed:        time.Since(callStart),
		usage:          usage,
		err:            err,
		keyFP:          keyFP,
		retryAfterMs:   retryAfterMs,
		incomplete:     incomplete,
	})

	if err != nil {
		recordError(span, err)
		return nil, err
	}
	span.SetStatus(codes.Ok, "")
	return reply, nil
}

// Compile-time proof the decorator satisfies the port every host injects.
var _ pigmodel.Completer = (*Client)(nil)
