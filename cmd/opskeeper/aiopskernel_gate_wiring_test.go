package main

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/agentkernel"
	"github.com/vincent-wuhan/opskeeper/core/ports"
)

// This file guards the wiring of RecoverGate onto the agent kernel's
// approval gate (open-webui-adopt-governance, recover-to-human).
//
// RecoverGate is tested where it lives (agentkernel/recovergate_test.go): a
// panic becomes a refusal, an error stays a refusal, a healthy grant passes.
// What those tests cannot see is whether the kernel is actually handed the
// wrapped gate. The wrapper was written for exactly one call — the handoff in
// buildAIOpsRuntime — and that handoff sat in main.go behind a closure no
// test could reach. It was merged unwired: the type existed, its tests were
// green, and no mutating call went through it.
//
// kernelApprovalGate exists so that is a fact with a witness. The tests below
// build the real assembly shape — a *DeferredGate over an inner gate, which
// is what main constructs — and drive it through the same function main
// calls. They assert behaviour, not type: a returned *RecoverGate that did
// not actually sit in front of the kernel's answer would satisfy a type
// assertion and protect nothing.

// explodingInnerGate is the store-backed gate under the DeferredGate,
// failing the way a real one does when its store is gone.
type explodingInnerGate struct{}

func (explodingInnerGate) Request(context.Context, ports.ApprovalRequest) (ports.Decision, error) {
	panic("the inbox store exploded")
}

func (explodingInnerGate) Pending(context.Context, string) ([]ports.ApprovalRequest, error) {
	return nil, nil
}

// grantingInnerGate is the healthy case: a mutating call whose approval the
// tool itself owns, which the DeferredGate settles without the inbox.
type grantingInnerGate struct{}

func (grantingInnerGate) Request(_ context.Context, req ports.ApprovalRequest) (ports.Decision, error) {
	return ports.Decision{
		RequestID: req.ID,
		Digest:    req.Digest,
		Decision:  ports.ApprovalGranted,
	}, nil
}

func (grantingInnerGate) Pending(context.Context, string) ([]ports.ApprovalRequest, error) {
	return nil, nil
}

// The request every case uses: a mutating call that is NOT in the settled
// list, so the DeferredGate must forward it to the inner gate rather than
// answering itself. That is the path the wrapper has to protect.
func kernelGateProbeRequest() ports.ApprovalRequest {
	return ports.ApprovalRequest{
		ID:        "req_probe",
		ToolName:  "host_restart_service",
		SessionID: "sess_probe",
		Digest:    "digest-probe",
		Arguments: []byte(`{"unit":"nginx"}`),
	}
}

// TestTheKernelGateRefusesWhatItsStoreCouldNotAnswer is the reason the
// wrapper is wired: the kernel's gate, built the way main builds it, turns
// a store panic into a refusal rather than letting it unwind into the tool
// hook.
//
// The deferred gate is deliberately constructed with an empty settled list,
// so nothing short-circuits before the inner gate.
func TestTheKernelGateRefusesWhatItsStoreCouldNotAnswer(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("the panic reached the kernel's caller: %v", r)
		}
	}()

	deferred := agentkernel.NewDeferredGate(explodingInnerGate{}, nil)
	kernelGate := kernelApprovalGate(deferred, nil)
	if kernelGate == nil {
		t.Fatal("kernelApprovalGate returned nil for a non-nil gate; the kernel would have no approval gate")
	}

	d, err := kernelGate.Request(context.Background(), kernelGateProbeRequest())

	if err == nil {
		t.Fatal("a panicked store produced a decision; the kernel gate is not behind RecoverGate")
	}
	if d.Decision == ports.ApprovalGranted {
		t.Fatalf("decision = %+v, want no grant out of a store panic", d)
	}
	var ge *ports.GateError
	if !errors.As(err, &ge) || ge.Reason != ports.GateDenied {
		t.Fatalf("err = %v, want a denied GateError", err)
	}
	if !strings.Contains(err.Error(), "recover-to-human") {
		t.Fatalf("err = %v, want RecoverGate's own note — this is not the wrapper answering", err)
	}
}

// TestTheKernelGateStillGrantsWhatTheStoreGranted: wrapping must not cost
// the healthy path. A gate that over-refuses is as broken as one that
// over-grants — every mutating call would bounce to a human forever — and
// the recover wrapper's whole claim is that it judges nothing itself.
func TestTheKernelGateStillGrantsWhatTheStoreGranted(t *testing.T) {
	deferred := agentkernel.NewDeferredGate(grantingInnerGate{}, nil)
	kernelGate := kernelApprovalGate(deferred, nil)

	d, err := kernelGate.Request(context.Background(), kernelGateProbeRequest())
	if err != nil {
		t.Fatalf("Request: %v (a healthy grant must pass through the wrapper)", err)
	}
	if d.Decision != ports.ApprovalGranted {
		t.Fatalf("decision = %q, want granted", d.Decision)
	}
	// The grant must still be bound to the exact call: the wrapper must not
	// rebuild the decision and lose the digest, or a grant for one argument
	// set would start authorising another.
	if d.Digest != "digest-probe" {
		t.Errorf("digest = %q, want the request's digest carried through", d.Digest)
	}
}

// TestANilKernelGateIsNotWrapped: the kernel's constructor refuses a nil
// gate as an assembly error. Wrapping nil would turn that clear failure into
// a gate that denies every call — still safe, but it would read in the field
// as "the agent refuses to do anything" rather than as the wiring mistake it
// is. The error should stay loud.
func TestANilKernelGateIsNotWrapped(t *testing.T) {
	if got := kernelApprovalGate(nil, nil); got != nil {
		t.Errorf("kernelApprovalGate(nil) = %T, want nil so newAgentKernel reports the missing gate", got)
	}
}

// TestMainHandsTheKernelTheWrappedGate is the guard the three tests above
// cannot be.
//
// They call kernelApprovalGate and prove it wraps. They cannot prove
// buildAIOpsRuntime calls it: handing the kernel `wiring.Gate` directly
// compiles (the concrete type satisfies the port), every test above stays
// green, and the kernel runs an unwrapped gate. That is not hypothetical —
// it was measured while writing this file. With the call site mutated to
// `Gate: wiring.Gate`, `go build` passed and the whole cmd/opskeeper suite
// was green apart from an unrelated local failure.
//
// It is the same shape as the defect this wiring closes: RecoverGate was
// merged with its own tests passing and no caller. A wrapper nobody calls
// and a wrapper called nowhere are indistinguishable by behaviour tests.
//
// So this one is textual, against main.go's own source, which is how this
// package already guards the wirings no compiler checks (see
// report_runner_wiring_test.go for the reasoning).
//
// Scope is the part that took care. main.go hands an approval gate to two
// different literals, and only one of them is the kernel:
//
//	kernelWiring{        Gate: kernelGate,               }  // *DeferredGate
//	agentKernelInput{    Gate: kernelApprovalGate(wiring.Gate, …) }
//
// The first MUST stay the concrete gate: the MCP registrar calls Add on it
// and the boot check reads Declared(), both methods of *DeferredGate, so it
// cannot be a ports.ApprovalGate. A guard that matched every `Gate:` line
// flagged that one too — an earlier version of this test did exactly that
// and went red on correct code. So this reads only the Gate field inside
// the `newAgentKernel(agentKernelInput{` literal, found by brace matching
// rather than by line proximity, and asserts nothing about the other.
func TestMainHandsTheKernelTheWrappedGate(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	text := string(src)

	const opener = "newAgentKernel(agentKernelInput{"
	at := strings.Index(text, opener)
	if at < 0 {
		t.Fatal("main.go no longer builds the kernel through newAgentKernel(agentKernelInput{...}).\n" +
			"If the handoff moved, move this guard with it — it is the only thing that " +
			"checks the kernel gets its approval gate behind RecoverGate.")
	}
	if strings.Count(text, opener) > 1 {
		t.Fatalf("main.go builds the kernel in %d places; this guard reads only the first, "+
			"so it would not see an unwrapped gate in the others", strings.Count(text, opener))
	}
	literal := braceSlice(text[at+len(opener)-1:], t)

	gateField := regexp.MustCompile(`(?m)^\s*Gate:\s*(.+?),?\s*$`).FindStringSubmatch(literal)
	if gateField == nil {
		t.Fatal("the agentKernelInput literal in main.go sets no Gate field; " +
			"newAgentKernel would refuse it, so the kernel could not be built at all")
	}
	value := strings.TrimSpace(gateField[1])

	if !strings.Contains(value, "kernelApprovalGate(") {
		t.Errorf("the kernel's approval gate is handed over unwrapped:\n\n\tGate: %s\n\n"+
			"buildAIOpsRuntime must pass it through kernelApprovalGate so RecoverGate sits in "+
			"front of the kernel's decisions. Without it a panic in the approval store unwinds "+
			"into the tool hook instead of becoming a refusal.", value)
	}
}

// braceSlice returns the text from the opening brace at s[0] through its
// matching close, brace for brace. String literals are not parsed: no brace
// inside a quoted string in this literal is balanced, and the Go parser is
// not what this guard is for.
func braceSlice(s string, t *testing.T) string {
	t.Helper()
	if len(s) == 0 || s[0] != '{' {
		t.Fatalf("braceSlice: expected the literal to open with '{{', got %q", firstOr(s, 1))
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[:i+1]
			}
		}
	}
	t.Fatal("braceSlice: the agentKernelInput literal never closes in main.go")
	return ""
}

func firstOr(s string, n int) string {
	if len(s) < n {
		return s
	}
	return s[:n]
}
