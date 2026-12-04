package otelgenai

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigai"
	"github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"
)

// sinkSpy records every Capture so a test can assert on the row the
// decorator built. It is the ledger's stand-in: the real writer is async
// and batched, and none of that is what these tests are about.
type sinkSpy struct {
	recs []*LedgerRecord
}

func (s *sinkSpy) Capture(_ context.Context, r *LedgerRecord) { s.recs = append(s.recs, r) }

// usageClient returns a reply with every token segment set to a distinct
// non-zero value, so a test can tell "the field was read" from "the field
// defaulted to zero".
type usageClient struct {
	reply *pigai.AssistantMessage
	err   error
	// tuneCalled records whether the decorator wrapped Tune and the
	// registry seam was exercised.
	tuneCalled bool
}

func (u *usageClient) Complete(_ context.Context, req pigmodel.Request) (*pigai.AssistantMessage, error) {
	if req.Tune != nil {
		u.tuneCalled = true
		// Stand in for the registry: resolve the key, then hand the
		// options to Tune exactly as Registry.Complete does.
		opts := pigai.StreamOptions{APIKey: "sk-live-RAWSECRET"}
		req.Tune(&opts)
	}
	return u.reply, u.err
}

func fullUsageReply() *pigai.AssistantMessage {
	reasoning := 7
	reply := pigmodel.AssistantTurn("ok")
	reply.Model = "served-model"
	reply.Usage = pigai.Usage{
		Input: 11, Output: 13, CacheRead: 17, CacheWrite: 19,
		Reasoning: &reasoning, TotalTokens: 60,
	}
	reply.Usage.Cost.Total = 0.0042
	return &reply
}

func withRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	restore := otelSetTracerProviderForTest(t, provider)
	t.Cleanup(restore)
	return rec
}

func TestLedgerReceivesSixTokenSegmentsAndSpanID(t *testing.T) {
	rec := withRecorder(t)
	spy := &sinkSpy{}
	client := NewClientWithLedger(&usageClient{reply: fullUsageReply()}, spy, "chat")

	ctx := domain.WithUsageIdentity(context.Background(), domain.UsageIdentity{
		SessionID: "sess-1", UserID: "42", AgentRole: "default", TaskID: "task-9",
	})
	if _, err := client.Complete(ctx, pigmodel.Request{
		Selection: domain.ModelSelection{Provider: "openai", Model: "req-model"},
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	if len(spy.recs) != 1 {
		t.Fatalf("ledger rows = %d, want 1", len(spy.recs))
	}
	r := spy.recs[0]
	if r.InputTokens != 11 || r.OutputTokens != 13 || r.TotalTokens != 60 {
		t.Fatalf("tokens in/out/total = %d/%d/%d, want 11/13/60", r.InputTokens, r.OutputTokens, r.TotalTokens)
	}
	if r.CacheReadTokens == nil || *r.CacheReadTokens != 17 {
		t.Fatalf("cache_read = %v, want 17", r.CacheReadTokens)
	}
	if r.CacheWriteTokens == nil || *r.CacheWriteTokens != 19 {
		t.Fatalf("cache_write = %v, want 19", r.CacheWriteTokens)
	}
	if r.ReasoningTokens == nil || *r.ReasoningTokens != 7 {
		t.Fatalf("reasoning = %v, want 7", r.ReasoningTokens)
	}
	if r.CostReportedUSD == nil || *r.CostReportedUSD != 0.0042 {
		t.Fatalf("cost_reported = %v, want 0.0042", r.CostReportedUSD)
	}
	// The span id on the row must be the span the recorder saw, which is
	// the whole point of writing both from the same point (D1).
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("span count = %d, want 1", len(spans))
	}
	if r.SpanID == "" || r.SpanID == "0000000000000000" {
		t.Fatalf("span_id = %q, want a recording span id", r.SpanID)
	}
	if want := spans[0].SpanContext().SpanID().String(); r.SpanID != want {
		t.Fatalf("span_id = %q, want the emitted span's %q", r.SpanID, want)
	}
	if r.RouteID != spans[0].SpanContext().TraceID().String() {
		t.Fatalf("route_id = %q, want the span's trace id %q", r.RouteID, spans[0].SpanContext().TraceID().String())
	}
	if r.ModelRequested != "req-model" || r.ModelServed != "served-model" {
		t.Fatalf("model requested/served = %q/%q", r.ModelRequested, r.ModelServed)
	}
	if r.Status != "ok" || r.ErrorClass != "" {
		t.Fatalf("status/error_class = %q/%q, want ok/\"\"", r.Status, r.ErrorClass)
	}
	if r.TotalMs == nil {
		t.Fatal("total_ms = nil, want measured")
	}
	if r.TTFTMs != nil {
		t.Fatalf("ttft_ms = %v, want nil in phase 1", r.TTFTMs)
	}
	// Identity chain read from ctx.
	if r.SessionID != "sess-1" || r.UserID != "42" || r.AgentRole != "default" || r.TaskID != "task-9" {
		t.Fatalf("identity = %+v", r)
	}
	if r.Source != "chat" || r.Attempt != 0 {
		t.Fatalf("source/attempt = %q/%d", r.Source, r.Attempt)
	}
	// Secrets rule: the key is a SHA-256 prefix and nothing else.
	if len(r.KeyFingerprint) != 16 || strings.Contains(strings.ToLower(r.KeyFingerprint), "sk-") {
		t.Fatalf("key_fingerprint = %q, want 16 hex chars", r.KeyFingerprint)
	}
	if got := keyFingerprint("sk-live-RAWSECRET"); r.KeyFingerprint != got {
		t.Fatalf("key_fingerprint = %q, want %q", r.KeyFingerprint, got)
	}
}

func TestLedgerMissingIdentityFallsToUnattributed(t *testing.T) {
	_ = withRecorder(t)
	spy := &sinkSpy{}
	client := NewClientWithLedger(&usageClient{reply: fullUsageReply()}, spy, "")

	if _, err := client.Complete(context.Background(), pigmodel.Request{}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	r := spy.recs[0]
	if r.SessionID != "unattributed" {
		t.Fatalf("session_id = %q, want unattributed", r.SessionID)
	}
	if r.UserID != "" || r.AgentRole != "" || r.TaskID != "" || r.IncidentID != "" {
		t.Fatalf("empty identity should stay empty: %+v", r)
	}
	if r.Source != "chat" {
		t.Fatalf("empty source should default to chat, got %q", r.Source)
	}
}

// A partial identity (investigator shape: incident, no session) keeps
// the unattributed bucket while carrying the incident.
func TestLedgerIncidentWithoutSessionStaysUnattributed(t *testing.T) {
	_ = withRecorder(t)
	spy := &sinkSpy{}
	client := NewClientWithLedger(&usageClient{reply: fullUsageReply()}, spy, "investigator")

	ctx := domain.WithUsageIncident(domain.WithUsageAgentRole(context.Background(), "investigator"), "inc-7")
	if _, err := client.Complete(ctx, pigmodel.Request{}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	r := spy.recs[0]
	if r.SessionID != "unattributed" || r.IncidentID != "inc-7" || r.AgentRole != "investigator" {
		t.Fatalf("identity = %+v", r)
	}
	if r.Source != "investigator" {
		t.Fatalf("source = %q", r.Source)
	}
}

func TestLedgerErrorRowIsWrittenAndClassified(t *testing.T) {
	rec := withRecorder(t)
	spy := &sinkSpy{}
	client := NewClientWithLedger(&usageClient{err: errors.New("pigmodel: chat completion: openai (429): rate limited")}, spy, "chat")

	if _, err := client.Complete(context.Background(), pigmodel.Request{
		Selection: domain.ModelSelection{Provider: "openai", Model: "m"},
	}); err == nil {
		t.Fatal("Complete: want error")
	}
	if len(spy.recs) != 1 {
		t.Fatalf("ledger rows = %d, want 1 on error too", len(spy.recs))
	}
	r := spy.recs[0]
	if r.Status != "error" || r.ErrorClass != "rate_limit" {
		t.Fatalf("status/error_class = %q/%q", r.Status, r.ErrorClass)
	}
	if r.InputTokens != 0 || r.CostReportedUSD != nil {
		t.Fatalf("failed call must carry no usage: %+v", r)
	}
	if want := rec.Ended()[0].SpanContext().SpanID().String(); r.SpanID != want {
		t.Fatalf("error row span_id = %q, want %q", r.SpanID, want)
	}
	if r.TotalMs == nil {
		t.Fatal("error row should still measure total_ms")
	}
}

func TestClassifyError(t *testing.T) {
	cases := map[string]struct {
		err  error
		want string
	}{
		"nil":            {nil, ""},
		"deadline":       {context.DeadlineExceeded, "timeout"},
		"wrapped cancel": {errors.Join(context.Canceled), "canceled"},
		"401":            {errors.New("pigmodel: resolve model: anthropic (401): invalid x-api-key"), "auth"},
		"403":            {errors.New("openai (403): forbidden"), "auth"},
		"429":            {errors.New("openai (429): slow down"), "rate_limit"},
		"500":            {errors.New("openai (500): boom"), "server_error"},
		"503":            {errors.New("openai (503): overloaded"), "server_error"},
		"400":            {errors.New("openai (400): bad request"), "client_error"},
		"404 model":      {errors.New("pigmodel: resolve model: unknown provider"), "error"},
		"no status":      {errors.New("dial tcp: connection refused"), "error"},
		"http iface":     {&httpErr{code: 502}, "server_error"},
		"not a status":   {errors.New("foo (abc): bar"), "error"},
		"out of range":   {errors.New("foo (99): bar"), "error"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := classifyError(tc.err); got != tc.want {
				t.Fatalf("classifyError(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

type httpErr struct{ code int }

func (e *httpErr) Error() string      { return "http error" }
func (e *httpErr) StatusCode() int    { return e.code }

// The ledger-off path must be indistinguishable from before: no Capture,
// and — crucially — Tune is NOT wrapped, so the inner sees the caller's
// Tune untouched and nothing observes the key.
func TestNilLedgerLeavesBehaviourUnchanged(t *testing.T) {
	rec := withRecorder(t)
	inner := &usageClient{reply: fullUsageReply()}
	// Tuned request so the "Tune was not wrapped" claim is testable.
	tuneCalled := false
	client := NewClient(inner) // ledger nil

	if _, err := client.Complete(context.Background(), pigmodel.Request{
		Tune: func(*pigai.StreamOptions) { tuneCalled = true },
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if !tuneCalled {
		t.Fatal("caller's Tune was not invoked")
	}
	if inner.tuneCalled == false {
		t.Fatal("inner should have seen Tune")
	}
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("span count = %d, want 1", len(spans))
	}
	attrs := spanAttributes(spans[0].Attributes())
	for key, want := range map[string]string{
		"gen_ai.usage.input_tokens":  "11",
		"gen_ai.usage.output_tokens": "13",
		"gen_ai.usage.total_tokens":  "60",
		"gen_ai.response.model":      "served-model",
	} {
		if attrs[key] != want {
			t.Fatalf("%s = %q, want %q", key, attrs[key], want)
		}
	}
	// With a nil sink passed explicitly, same story.
	spyless := NewClientWithLedger(&usageClient{reply: fullUsageReply()}, nil, "chat")
	if _, err := spyless.Complete(context.Background(), pigmodel.Request{}); err != nil {
		t.Fatalf("Complete with nil sink: %v", err)
	}
	if len(rec.Ended()) != 2 {
		t.Fatalf("span count = %d, want 2", len(rec.Ended()))
	}
}

func TestNilClientAndNilInner(t *testing.T) {
	if NewClientWithLedger(nil, &sinkSpy{}, "chat") != nil {
		t.Fatal("nil inner should yield nil client")
	}
	var c *Client
	if _, err := c.Complete(context.Background(), pigmodel.Request{}); err == nil {
		t.Fatal("nil client should error")
	}
}

// ms keeps "measured zero" distinct from "not measured".
func TestMs(t *testing.T) {
	if got := ms(0); got == nil || *got != 0 {
		t.Fatalf("ms(0) = %v, want pointer to 0", got)
	}
	if got := ms(1500 * time.Microsecond); *got != 1 {
		t.Fatalf("ms(1.5ms) = %d, want 1", *got)
	}
}
