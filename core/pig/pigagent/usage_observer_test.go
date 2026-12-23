package pigagent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MichaelKinsy/PiG/agent"
	"github.com/MichaelKinsy/PiG/ai"

	"github.com/vincent-wuhan/opskeeper/core/ports"
)

// These tests pin the kernel's usage observation port (ai-observability,
// change ai-usage-identity group B; change ai-observability design D3).
//
// The usage ledger stores a row per model call, and until this port existed
// no chat model call ever reached it: the chat kernel calls the provider
// directly and does not pass through the ledger decorator, so chat — the
// largest source of model spend in the deployment — was the one path the
// ledger could not see. The decorator reads identity and usage off a
// Completer call; the kernel has the usage at its own settlement point and
// needs a way to hand it out.
//
// The properties worth pinning are the ones that fail silently when wrong:
//
//   - one observation per model call, carrying that call's own usage (not a
//     running total, which double-bills every later round of a turn);
//   - provider and both model identities, off the reply rather than guessed;
//   - durations measured from the moment the call started, and reported as
//     unobserved rather than zero when that moment was never seen;
//   - a failed call is reported too;
//   - the turn is unaffected by the observer: an observer that errors, or
//     blocks, cannot change the reply or stop the turn.

// usageRecorder records what the kernel observed.
type usageRecorder struct {
	seen []usageRecord
	err  error
	// block, if set, makes Observe sleep for that long. The kernel settles
	// on the model call's own goroutine, so a slow observer is a slow turn.
	block time.Duration
}

type usageRecord struct {
	session string
	usage   ports.ModelCallUsage
	ctx     context.Context
}

func (u *usageRecorder) Observe(ctx context.Context, sessionID string, usage ports.ModelCallUsage) error {
	u.seen = append(u.seen, usageRecord{session: sessionID, usage: usage, ctx: ctx})
	if u.block > 0 {
		time.Sleep(u.block)
	}
	return u.err
}

// reply is one settled assistant reply with the fields the observation
// reads: usage, provider, the two model identities, a stop reason.
func reply(u *ai.Usage, mutate ...func(*agent.AssistantMessage)) agent.MessageEndEvent {
	m := &agent.AssistantMessage{
		Role:          agent.RoleAssistant,
		Content:       []ai.AssistantContentBlock{ai.TextContent{Text: "ok"}},
		Usage:         u,
		Provider:      "openai",
		ModelID:       "gpt-requested",
		ResponseModel: "gpt-served",
		StopReason:    ai.StopReasonStop,
		Timestamp:     int64(fixedClock()().Add(2 * time.Second).UnixMilli()),
	}
	for _, f := range mutate {
		f(m)
	}
	return agent.MessageEndEvent{Message: agent.AgentMessage{Assistant: m}}
}

func TestOneObservationPerSettledReplyCarryingItsOwnUsage(t *testing.T) {
	rec := &usageRecorder{}
	r, _ := harness(t, Deps{Observe: rec})
	r.model = "gpt-requested"

	r.onEvent(agent.TurnStartEvent{})
	r.onEvent(reply(&ai.Usage{Input: 100, Output: 20, TotalTokens: 120}))
	r.onEvent(reply(&ai.Usage{Input: 10, Output: 5, TotalTokens: 15}))
	r.onEvent(reply(&ai.Usage{Input: 7, Output: 3, TotalTokens: 10}))

	if len(rec.seen) != 3 {
		t.Fatalf("observations = %d, want one per model call (3)", len(rec.seen))
	}
	// Each carries its own call's usage. The running total (120, then 135,
	// then 145) would bill the first reply three times.
	wantIn := []int{100, 10, 7}
	for i, want := range wantIn {
		if got := rec.seen[i].usage.InputTokens; got != want {
			t.Errorf("observation %d input tokens = %d, want %d (this call's own, not the turn total)", i, got, want)
		}
	}
	for i, want := range []int{20, 5} {
		if got := rec.seen[i].usage.OutputTokens; got != want {
			t.Errorf("observation %d output tokens = %d, want %d", i, got, want)
		}
	}
	for i := range rec.seen {
		if rec.seen[i].session != "s-1" {
			t.Errorf("observation %d session = %q, want the turn's own session", i, rec.seen[i].session)
		}
	}
}

func TestObservationCarriesTheProviderAndBothModelIdentities(t *testing.T) {
	rec := &usageRecorder{}
	r, _ := harness(t, Deps{Observe: rec})
	r.onEvent(agent.TurnStartEvent{})
	r.onEvent(reply(&ai.Usage{Input: 1, Output: 1}))

	if len(rec.seen) != 1 {
		t.Fatalf("observations = %d, want 1", len(rec.seen))
	}
	got := rec.seen[0].usage
	if got.ProviderID != "openai" {
		t.Errorf("provider = %q, want the provider that answered", got.ProviderID)
	}
	if got.ModelRequested != "gpt-requested" {
		t.Errorf("model requested = %q, want the model the caller asked for", got.ModelRequested)
	}
	if got.ModelServed != "gpt-served" {
		t.Errorf("model served = %q, want the model the provider says answered — a routed model is the case the two columns exist for", got.ModelServed)
	}
}

func TestObservationKeepsTheCacheAndReasoningSegments(t *testing.T) {
	reasoning := 11
	rec := &usageRecorder{}
	r, _ := harness(t, Deps{Observe: rec})
	r.onEvent(agent.TurnStartEvent{})
	r.onEvent(reply(&ai.Usage{
		Input: 100, Output: 20, CacheRead: 40, CacheWrite: 5, Reasoning: &reasoning, TotalTokens: 165,
	}))

	got := rec.seen[0].usage
	if got.CacheReadTokens != 40 || got.CacheWriteTokens != 5 {
		t.Errorf("cache read/write = %d/%d, want 40/5 — folded into input they cannot be priced at their own rate", got.CacheReadTokens, got.CacheWriteTokens)
	}
	// The provider's own total is kept as reported; it is the bill.
	if got.ReportedTotal != 165 {
		t.Errorf("reported total = %d, want the provider's 165", got.ReportedTotal)
	}
}

// The duration is measured from the moment the call started, which the
// kernel observes as its stream function being entered.
func TestTotalIsMeasuredFromTheStartOfTheCall(t *testing.T) {
	rec := &usageRecorder{}
	r, _ := harness(t, Deps{Observe: rec})
	r.onEvent(agent.TurnStartEvent{})

	start := fixedClock()()
	r.callStarted(start)
	r.onEvent(reply(&ai.Usage{Input: 1, Output: 1})) // timestamped start + 2s

	if got := rec.seen[0].usage.TotalMs; got != 2000 {
		t.Errorf("total ms = %d, want 2000 (call start to reply settled)", got)
	}
}

func TestFirstTokenIsMeasuredFromTheStartOfTheCall(t *testing.T) {
	rec := &usageRecorder{}
	r, _ := harness(t, Deps{Observe: rec})

	// The harness's clock is fixed at one instant; TTFT is the distance
	// between two moments, so this test moves the clock by hand: the call
	// starts, the first content event arrives 300ms later, the reply settles
	// 1.7s after that. The reply's own timestamp is what TotalMs reads.
	now := fixedClock()()
	r.host.now = func() time.Time { return now }
	start := now

	r.onEvent(agent.TurnStartEvent{})
	r.callStarted(start)

	now = now.Add(300 * time.Millisecond)
	first := reply(&ai.Usage{Input: 1, Output: 1}, func(m *agent.AssistantMessage) {
		m.Timestamp = now.UnixMilli()
	})
	r.onEvent(agent.MessageStartEvent{Message: first.Message})

	now = now.Add(1700 * time.Millisecond)
	r.onEvent(reply(&ai.Usage{Input: 1, Output: 1}, func(m *agent.AssistantMessage) {
		m.Timestamp = now.UnixMilli()
	}))

	if got := rec.seen[0].usage.TTFTMs; got != 300 {
		t.Errorf("ttft ms = %d, want 300 (call start to first content event)", got)
	}
	if got := rec.seen[0].usage.TotalMs; got != 2000 {
		t.Errorf("total ms = %d, want 2000 (call start to reply settled)", got)
	}
}

func TestAnUnmeasuredDurationIsReportedAsUnobserved(t *testing.T) {
	rec := &usageRecorder{}
	r, _ := harness(t, Deps{Observe: rec})
	r.onEvent(agent.TurnStartEvent{})
	// No callStarted and no MessageStart: a reply that reached the kernel
	// without the kernel seeing the call open.
	r.onEvent(reply(&ai.Usage{Input: 1, Output: 1}))

	got := rec.seen[0].usage
	if got.TotalMs != ports.Unobserved {
		t.Errorf("total ms = %d, want Unobserved (%d): the start was never seen", got.TotalMs, ports.Unobserved)
	}
	if got.TTFTMs != ports.Unobserved {
		t.Errorf("ttft ms = %d, want Unobserved (%d)", got.TTFTMs, ports.Unobserved)
	}
}

// The start of the call is consumed by the reply it belongs to. A second
// reply in the same turn that was never preceded by a call start must not
// inherit the first call's start and report a duration that spans both.
func TestAStartIsConsumedByTheReplyItBelongsTo(t *testing.T) {
	rec := &usageRecorder{}
	r, _ := harness(t, Deps{Observe: rec})
	r.onEvent(agent.TurnStartEvent{})

	r.callStarted(fixedClock()())
	r.onEvent(reply(&ai.Usage{Input: 1, Output: 1}))
	r.onEvent(reply(&ai.Usage{Input: 1, Output: 1}))

	if len(rec.seen) != 2 {
		t.Fatalf("observations = %d, want 2", len(rec.seen))
	}
	if rec.seen[0].usage.TotalMs != 2000 {
		t.Errorf("first total ms = %d, want 2000", rec.seen[0].usage.TotalMs)
	}
	if rec.seen[1].usage.TotalMs != ports.Unobserved {
		t.Errorf("second total ms = %d, want Unobserved: it borrowed the first call's start", rec.seen[1].usage.TotalMs)
	}
}

// A failed call is a row. Dropping it would make the provider's error rate
// look better than it is, by exactly the number of calls that failed.
func TestAFailedCallIsObservedWithItsError(t *testing.T) {
	rec := &usageRecorder{}
	r, _ := harness(t, Deps{Observe: rec})
	r.onEvent(agent.TurnStartEvent{})
	r.onEvent(reply(&ai.Usage{Input: 0, Output: 0}, func(m *agent.AssistantMessage) {
		m.StopReason = ai.StopReasonError
		m.ErrorMessage = "HTTP 429: rate limit exceeded"
	}))

	if len(rec.seen) != 1 {
		t.Fatalf("observations = %d, want 1: a failed call is still a call", len(rec.seen))
	}
	got := rec.seen[0].usage
	if !got.Failed {
		t.Error("Failed = false for an error reply")
	}
	if got.ErrorMessage != "HTTP 429: rate limit exceeded" {
		t.Errorf("error message = %q, want the provider's text", got.ErrorMessage)
	}
}

func TestASuccessfulCallIsNotFailed(t *testing.T) {
	rec := &usageRecorder{}
	r, _ := harness(t, Deps{Observe: rec})
	r.onEvent(agent.TurnStartEvent{})
	r.onEvent(reply(&ai.Usage{Input: 1, Output: 1}))

	if rec.seen[0].usage.Failed || rec.seen[0].usage.ErrorMessage != "" {
		t.Errorf("a successful reply reported Failed=%v with error %q", rec.seen[0].usage.Failed, rec.seen[0].usage.ErrorMessage)
	}
}

// An observer that errors cannot fail the turn. The provider has already
// been paid; refusing to answer because the accounting failed trades a real
// reply for a missing row.
func TestAnObserverErrorDoesNotFailTheTurn(t *testing.T) {
	rec := &usageRecorder{err: errors.New("ledger unavailable")}
	r, sink := harness(t, Deps{Observe: rec})
	r.onEvent(agent.TurnStartEvent{})
	r.onEvent(reply(&ai.Usage{Input: 100, Output: 20}))

	if r.stopped != "" {
		t.Errorf("the turn stopped with %q because the observer errored", r.stopped)
	}
	// The turn's own accounting is unaffected.
	if r.usage.InputTokens != 100 {
		t.Errorf("turn usage input = %d, want 100: the observer's error leaked into the turn", r.usage.InputTokens)
	}
	for _, f := range sink.frames {
		if f.Type == "error" {
			t.Errorf("the observer's error surfaced to the console as an error frame: %+v", f)
		}
	}
}

// Without an observer nothing is observed, and nothing panics. Same nil
// discipline as a Deps without a Spender.
func TestWithoutAnObserverNothingIsObserved(t *testing.T) {
	r, _ := harness(t, Deps{})
	r.onEvent(agent.TurnStartEvent{})
	r.onEvent(reply(&ai.Usage{Input: 100, Output: 20}))

	if r.usage.InputTokens != 100 {
		t.Errorf("turn usage input = %d, want 100: the turn's accounting must not depend on an observer", r.usage.InputTokens)
	}
}

// A message that is not an assistant reply is not a model call.
func TestANonAssistantMessageIsNotObserved(t *testing.T) {
	rec := &usageRecorder{}
	r, _ := harness(t, Deps{Observe: rec})
	r.onEvent(agent.TurnStartEvent{})
	r.onEvent(agent.MessageEndEvent{Message: agent.AgentMessage{
		ToolResult: &agent.ToolResultMessage{Role: agent.RoleToolResult, ToolCallID: "tc-1", ToolName: "x"},
	}})
	r.onEvent(agent.ToolExecutionEndEvent{ToolCallID: "tc-1", ToolName: "x"})

	if len(rec.seen) != 0 {
		t.Fatalf("observations = %d, want 0: a tool result is not a model call", len(rec.seen))
	}
}

// The turn ctx carries the ledger's identity chain (chatruntime's
// stampUsageIdentity), and the observation must arrive on that ctx — an
// adapter downstream reads the identity off it. A Background ctx here would
// make every chat row land as unattributed even though chatruntime did the
// stamping, which is exactly the hole the ai-usage-identity change exists
// to close.
func TestTheObservationArrivesOnTheTurnCtx(t *testing.T) {
	rec := &usageRecorder{}
	r, _ := harness(t, Deps{Observe: rec})
	turnCtx := context.WithValue(context.Background(), ctxKey{}, "stamped")
	r.turnCtx = turnCtx
	r.onEvent(agent.TurnStartEvent{})
	r.onEvent(reply(&ai.Usage{Input: 1, Output: 1}))

	if len(rec.seen) != 1 {
		t.Fatalf("observations = %d, want 1", len(rec.seen))
	}
	if got := rec.seen[0].ctx; got != turnCtx {
		t.Errorf("the observation arrived on %v, want the turn's ctx — the identity chain is read off it downstream", got)
	}
}

type ctxKey struct{}
