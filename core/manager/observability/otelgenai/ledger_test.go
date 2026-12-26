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
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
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
	if r.Status != "error" || r.ErrorClass != pigmodel.ErrorClassRateLimited {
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
	// The open-webui incomplete rule: an error return produced nothing
	// settled, so the row is incomplete.
	if !r.Incomplete {
		t.Fatal("error row must be incomplete=true")
	}
	if r.RetryAfterMs != nil {
		t.Fatalf("no response was observed, retry_after_ms = %v, want nil", r.RetryAfterMs)
	}
}

// TestLedgerIncompleteSemantics pins the settled-point rule: the error
// return and the nil reply are incomplete, a normal reply is not. The
// nil-reply-no-error shape is the documented-impossible one, but the row
// must still not claim completeness if it ever happens.
func TestLedgerIncompleteSemantics(t *testing.T) {
	_ = withRecorder(t)
	spy := &sinkSpy{}
	client := NewClientWithLedger(&usageClient{reply: fullUsageReply()}, spy, "chat")
	if _, err := client.Complete(context.Background(), pigmodel.Request{}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if spy.recs[0].Incomplete {
		t.Fatal("a settled reply must not be incomplete")
	}

	spy = &sinkSpy{}
	client = NewClientWithLedger(&usageClient{err: errors.New("boom")}, spy, "chat")
	if _, err := client.Complete(context.Background(), pigmodel.Request{}); err == nil {
		t.Fatal("want error")
	}
	if !spy.recs[0].Incomplete {
		t.Fatal("error row must be incomplete")
	}

	spy = &sinkSpy{}
	// nil reply, nil error — the impossible shape, guarded anyway.
	client = NewClientWithLedger(&usageClient{}, spy, "chat")
	if _, err := client.Complete(context.Background(), pigmodel.Request{}); err != nil {
		t.Fatalf("nil/nil should not error: %v", err)
	}
	if !spy.recs[0].Incomplete {
		t.Fatal("nil reply with nil error must still be incomplete")
	}
	if spy.recs[0].Status != "ok" {
		t.Fatalf("nil/nil is not an error; status = %q", spy.recs[0].Status)
	}
}

// TestRetryAfterFromHeaders pins the header parse: Retry-After-Ms wins
// over Retry-After, seconds are scaled, junk and negatives are ignored.
func TestRetryAfterFromHeaders(t *testing.T) {
	p := retryAfterFromHeaders
	if got := p(map[string]string{"Retry-After": "30"}); got == nil || *got != 30000 {
		t.Fatalf("Retry-After: 30s = %v, want 30000ms", got)
	}
	if got := p(map[string]string{"retry-after-ms": "1500"}); got == nil || *got != 1500 {
		t.Fatalf("retry-after-ms = %v, want 1500", got)
	}
	if got := p(map[string]string{"Retry-After": "30", "Retry-After-Ms": "2500"}); got == nil || *got != 2500 {
		t.Fatalf("both present = %v, want ms 2500 to win", got)
	}
	if got := p(map[string]string{"Retry-After": "Sat, 07 Dec 2026 00:00:00 GMT"}); got != nil {
		t.Fatalf("date-form Retry-After = %v, want nil (only delta-seconds parsed in phase 1)", got)
	}
	if got := p(map[string]string{"Retry-After": "-5"}); got != nil {
		t.Fatalf("negative = %v, want nil", got)
	}
	if got := p(nil); got != nil {
		t.Fatalf("no headers = %v, want nil", got)
	}
}

// TestObserveRetryAfterWiredThroughTune: when the ledger is on, the
// request carries an OnResponse hook that captures the hint off a
// non-2xx ProviderResponse; a 2xx response does not.
func TestObserveRetryAfterWiredThroughTune(t *testing.T) {
	_ = withRecorder(t)
	var hint *int64
	req := pigmodel.Request{}
	observeRetryAfter(&req, &hint)
	if req.Tune == nil {
		t.Fatal("Tune not wrapped")
	}
	opts := pigai.StreamOptions{}
	req.Tune(&opts)
	if opts.OnResponse == nil {
		t.Fatal("OnResponse not attached")
	}
	if err := opts.OnResponse(context.Background(), pigai.ProviderResponse{Status: 429, Headers: map[string]string{"retry-after": "12"}}, nil); err != nil {
		t.Fatalf("OnResponse: %v", err)
	}
	if hint == nil || *hint != 12000 {
		t.Fatalf("hint = %v, want 12000", hint)
	}
	hint = nil
	if err := opts.OnResponse(context.Background(), pigai.ProviderResponse{Status: 200, Headers: map[string]string{"retry-after": "12"}}, nil); err != nil {
		t.Fatalf("OnResponse: %v", err)
	}
	if hint != nil {
		t.Fatalf("2xx must not be read as a hint, got %v", *hint)
	}
}

func TestClassifyError(t *testing.T) {
	cases := map[string]struct {
		err  error
		want string
	}{
		"nil":            {nil, ""},
		"deadline":       {context.DeadlineExceeded, pigmodel.ErrorClassUpstreamError},
		"wrapped cancel": {errors.Join(context.Canceled), pigmodel.ErrorClassUpstreamError},
		"401":            {errors.New("pigmodel: resolve model: anthropic (401): invalid x-api-key"), pigmodel.ErrorClassAuthenticationFailed},
		"403":            {errors.New("openai (403): forbidden"), pigmodel.ErrorClassAuthenticationFailed},
		"429":            {errors.New("openai (429): slow down"), pigmodel.ErrorClassRateLimited},
		"500":            {errors.New("openai (500): boom"), pigmodel.ErrorClassServerFailed},
		"503":            {errors.New("openai (503): overloaded"), pigmodel.ErrorClassServerFailed},
		"400":            {errors.New("openai (400): bad request"), pigmodel.ErrorClassUpstreamError},
		"404 model":      {errors.New("pigmodel: resolve model: openai (404): model_not_found"), pigmodel.ErrorClassModelNotFound},
		"404 bare":       {errors.New("openai (404): resource not found"), pigmodel.ErrorClassUpstreamError},
		"no status":      {errors.New("dial tcp: connection refused"), pigmodel.ErrorClassUpstreamError},
		"http iface":     {&httpErr{code: 502}, pigmodel.ErrorClassServerFailed},
		"not a status":   {errors.New("foo (abc): bar"), pigmodel.ErrorClassUpstreamError},
		"out of range":   {errors.New("foo (99): bar"), pigmodel.ErrorClassUpstreamError},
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

func (e *httpErr) Error() string   { return "http error" }
func (e *httpErr) StatusCode() int { return e.code }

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

// ---- source is decided per call (change ai-usage-identity, group A.5) ----
//
// The decorator used to carry one source for its whole life, chosen at the
// composition root — on the assumption that the root builds one client per
// producing path. It builds one and hands it to all of them, so every
// loop, investigator and flow call was written to the ledger as "chat".
// Now the identity on the call's context decides: the agent role a call
// site stamps says which path it is.

// TestLedgerSourceFollowsTheCallersAgentRole: one decorator, several
// callers, each filed under its own source.
func TestLedgerSourceFollowsTheCallersAgentRole(t *testing.T) {
	_ = withRecorder(t)
	cases := []struct {
		name string
		role string
		want string
	}{
		{"an investigator call", "investigator", "investigator"},
		{"the alert investigator's verifier", "investigator_hypothesis_verifier", "investigator"},
		{"the alert investigator's extractor", "investigator_report_extractor", "investigator"},
		{"a loop phase", "detected", "loop"},
		{"another loop phase", "postmortem", "loop"},
		// Unstamped and unmapped roles keep the decorator's default. Flow
		// nodes used to be the gap here (A.5 filed them as chat rather than
		// break the batch); A.7 widened the constraint and taught sourceFor
		// the flow_ prefix, so they are now filed correctly.
		{"an unstamped call keeps the default", "", "chat"},
		{"a flow node is filed under flow (A.7)", "flow_llm_node", "flow"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spy := &sinkSpy{}
			client := NewClientWithLedger(&usageClient{reply: fullUsageReply()}, spy, "chat")
			ctx := domain.WithUsageAgentRole(context.Background(), c.role)

			if _, err := client.Complete(ctx, pigmodel.Request{}); err != nil {
				t.Fatalf("Complete: %v", err)
			}
			r := spy.recs[0]
			if r.Source != c.want {
				t.Fatalf("source = %q, want %q", r.Source, c.want)
			}
		})
	}
}

// TestLedgerUnmappedAgentRoleKeepsTheDecoratorsDefault: a role the
// mapping does not know — a chat persona, a caller this build has not
// met — is written with the source the decorator was built with.
//
// This is the intended behaviour and it is also a known gap, recorded
// here so it is not mistaken for completeness. ai_usage_records.source is
// CHECK-constrained to chat / investigator / loop / higress / flow, and
// the rows go in by batch: one row with a value outside that list fails
// its whole INSERT, and the ledger silently under-reports by every row in
// the batch. A label meaning "unknown" would cost more than the mislabel.
// (A flow call used to be this gap's example; A.7 widened the constraint
// and taught sourceFor the flow_ prefix, so flow is now filed correctly
// and the example here is the generic one.)
func TestLedgerUnmappedAgentRoleKeepsTheDecoratorsDefault(t *testing.T) {
	_ = withRecorder(t)
	for _, role := range []string{"incident-investigator", "some-future-caller"} {
		spy := &sinkSpy{}
		client := NewClientWithLedger(&usageClient{reply: fullUsageReply()}, spy, "chat")

		if _, err := client.Complete(domain.WithUsageAgentRole(context.Background(), role), pigmodel.Request{}); err != nil {
			t.Fatalf("Complete(%s): %v", role, err)
		}
		if len(spy.recs) != 1 || spy.recs[0].Source != "chat" {
			t.Errorf("role %q: rows = %+v; want one row with the decorator's default source", role, spy.recs)
		}
	}
}

// TestLedgerSourceIsAlwaysAValueTheColumnAccepts: the constraint the row
// has to fit, checked against the model's own vocabulary rather than a
// second list. A source derived here that the table rejects would drop a
// whole batch of rows.
func TestLedgerSourceIsAlwaysAValueTheColumnAccepts(t *testing.T) {
	_ = withRecorder(t)
	roles := []string{"", "investigator", "investigator_hypothesis_verifier", "investigator_report_extractor",
		"detected", "correlated", "investigated", "critiqued", "approved", "postmortem",
		"failed", "aborted", "flow_llm_node", "flow_generate", "rca", "something-new"}
	allowed := map[string]bool{
		model.UsageSourceChat: true, model.UsageSourceInvestigator: true,
		model.UsageSourceLoop: true, model.UsageSourceHigress: true,
		model.UsageSourceFlow: true,
	}
	for _, role := range roles {
		spy := &sinkSpy{}
		client := NewClientWithLedger(&usageClient{reply: fullUsageReply()}, spy, "chat")
		if _, err := client.Complete(domain.WithUsageAgentRole(context.Background(), role), pigmodel.Request{}); err != nil {
			t.Fatalf("Complete(%q): %v", role, err)
		}
		if got := spy.recs[0].Source; !allowed[got] {
			t.Errorf("role %q derived source %q, which ai_usage_records.source rejects; its whole batch would fail to insert", role, got)
		}
	}
}

// TestLedgerLoopPhaseRolesAreTheLoopsOwnPhases: the decorator matches loop
// phases by name and cannot import the loop package to get the names — a
// shared observability package does not depend on a business domain. So
// the list here is a copy, and this is what keeps the copy honest.
//
// The dependency direction is the other way: the loop package's tests may
// import the decorator. The test lives there (loop's usage_identity_test
// asks the decorator to file one call per real phase), so that adding a
// phase without teaching the decorator fails in the package that added it.
// What this side pins is the half it can see: every name the copy lists is
// accepted by the column, and none of them is an investigator role.
func TestLedgerLoopPhaseRolesAreFiledUnderLoop(t *testing.T) {
	for role := range loopPhaseRoles {
		if got := sourceFor(role, ledgerSourceChat); got != model.UsageSourceLoop {
			t.Errorf("sourceFor(%q) = %q, want %q", role, got, model.UsageSourceLoop)
		}
	}
}

// TestLedgerFlowRolesAreFiledUnderFlow: the flow designer's two seams
// (flow_generate, flow_llm_node) carry a flow_ prefix and land on the
// flow source — A.5 filed them as chat rather than break the batch, and
// A.7 widened the constraint to retire that mislabel.
func TestLedgerFlowRolesAreFiledUnderFlow(t *testing.T) {
	for _, role := range []string{"flow_generate", "flow_llm_node", "flow_something_future"} {
		if got := sourceFor(role, ledgerSourceChat); got != model.UsageSourceFlow {
			t.Errorf("sourceFor(%q) = %q, want flow", role, got)
		}
	}
	// A role that merely contains "flow" without the prefix is not the
	// flow designer's: prefix, not substring.
	if got := sourceFor("workflow_ordinator", ledgerSourceChat); got != ledgerSourceChat {
		t.Errorf("sourceFor(\"workflow_ordinator\") = %q, want the fallback — the match is a flow_ prefix, not a substring", got)
	}
}

// TestLedgerAttemptChainComesFromTheCallerThatRetries — when a retry loop
// stamps a route and a 1-based attempt ordinal on the call context
// (domain.WithUsageRoute / WithUsageAttempt), the ledger row must carry
// them instead of the decorator's own per-call mint (ai-observability D5,
// task 3.2). Two attempts of one route share RouteID and differ only in
// Attempt, which is what the failover-rate fold and the attempt-chain
// reconciliation read.
func TestLedgerAttemptChainComesFromTheCallerThatRetries(t *testing.T) {
	spy := &sinkSpy{}
	client := NewClientWithLedger(&usageClient{reply: fullUsageReply()}, spy, "loop")

	base := domain.WithUsageRoute(context.Background(), "route-3.2")
	for i, attempt := range []int{1, 2} {
		ctx := domain.WithUsageAttempt(base, attempt)
		if _, err := client.Complete(ctx, pigmodel.Request{Selection: domain.ModelSelection{Model: "req-model"}}); err != nil {
			t.Fatalf("attempt %d: Complete: %v", i+1, err)
		}
	}
	if len(spy.recs) != 2 {
		t.Fatalf("ledger rows = %d, want 2", len(spy.recs))
	}
	if spy.recs[0].RouteID != "route-3.2" || spy.recs[1].RouteID != "route-3.2" {
		t.Errorf("route ids = %q, %q; want the caller-stamped route-3.2", spy.recs[0].RouteID, spy.recs[1].RouteID)
	}
	if spy.recs[0].Attempt != 1 || spy.recs[1].Attempt != 2 {
		t.Errorf("attempts = %d, %d; want 1, 2 (1-based)", spy.recs[0].Attempt, spy.recs[1].Attempt)
	}
}
