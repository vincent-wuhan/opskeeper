package agentkernel

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/ports"
)

// panickingGate proves the recover: whatever the wrapped gate was doing
// when it blew up, the answer the caller receives is a refusal phrased as
// re-ask, never a grant and never a bare panic unwinding into the kernel.
type panickingGate struct{}

func (panickingGate) Request(context.Context, ports.ApprovalRequest) (ports.Decision, error) {
	panic("the inbox store exploded")
}

func (panickingGate) Pending(context.Context, string) ([]ports.ApprovalRequest, error) {
	return nil, nil
}

type failingGate struct{ err error }

func (g failingGate) Request(context.Context, ports.ApprovalRequest) (ports.Decision, error) {
	return ports.Decision{}, g.err
}
func (failingGate) Pending(context.Context, string) ([]ports.ApprovalRequest, error) {
	return nil, nil
}

// A gate that cannot decide must refuse rather than grant: a panic in the
// approval path is a decision that was never made, and an undecided
// mutating call reaches a human again. The note names the direction so the
// console renders "decide again" and not "somebody said no".
func TestAPanickingGateRefusesAndAsksForAnotherHuman(t *testing.T) {
	g := NewRecoverGate(panickingGate{}, nil)

	d, err := g.Request(context.Background(), approvalRequest())
	if err == nil {
		t.Fatal("a panicked gate produced a decision")
	}
	if d.Decision == ports.ApprovalGranted {
		t.Fatalf("decision = %+v, want no grant out of a panic", d)
	}
	var ge *ports.GateError
	if !errors.As(err, &ge) || ge.Reason != ports.GateDenied {
		t.Fatalf("err = %v, want a denied GateError", err)
	}
	if !strings.Contains(err.Error(), "recover-to-human") || !strings.Contains(err.Error(), "re-ask") {
		t.Fatalf("err = %v, want the note that tells the operator to re-ask", err)
	}
}

// An error return is the gate saying it could not decide. The wrapper
// reports that refusal rather than translating it into access — and rather
// than retrying, which would double-ask the operator for one call.
func TestAnErroredGateRefusesWithoutGranting(t *testing.T) {
	boom := errors.New("inbox store unavailable")
	g := NewRecoverGate(failingGate{err: boom}, nil)

	d, err := g.Request(context.Background(), approvalRequest())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the gate's own error surfaced", err)
	}
	if d.Decision == ports.ApprovalGranted {
		t.Fatalf("decision = %+v, want no grant out of an error", d)
	}
}

// A healthy gate passes through untouched: the wrapper judges nothing, so
// a real grant with its binding digest reaches the kernel exactly as the
// wrapped gate made it.
func TestAHealthyGrantPassesThrough(t *testing.T) {
	req := approvalRequest()
	inner := &fakeGate{}
	g := NewRecoverGate(inner, nil)

	d, err := g.Request(context.Background(), req)
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if d.Decision != ports.ApprovalGranted || d.Digest != req.Digest {
		t.Fatalf("decision = %+v, want the inner grant unchanged", d)
	}
	if inner.seen.ID != req.ID {
		t.Fatalf("inner gate saw request %q, want %q", inner.seen.ID, req.ID)
	}
}

// An unbound grant is refused here rather than left for the kernel to
// catch: the invariant "a gate that answered nothing never grants" holds
// at this edge, whatever the wrapped gate returned.
func TestAnUnboundGrantIsRefusedAtThisEdge(t *testing.T) {
	inner := &fakeGate{decision: ports.Decision{RequestID: "row-1", Decision: ports.ApprovalGranted}}
	g := NewRecoverGate(inner, nil)

	req := approvalRequest()
	req.Digest = "" // an approval that names nothing cannot bind to this call
	_, err := g.Request(context.Background(), req)
	var ge *ports.GateError
	if !errors.As(err, &ge) || ge.Reason != ports.GateDenied {
		t.Fatalf("err = %v, want a denied GateError for the digestless grant", err)
	}
}

// fakeGate is the minimal healthy inner gate: it echoes the request's own
// digest, which is what a real gate does (InboxGate echoes it, DeferredGate
// grants with it).
type fakeGate struct {
	seen     ports.ApprovalRequest
	decision ports.Decision
}

func (f *fakeGate) Request(_ context.Context, req ports.ApprovalRequest) (ports.Decision, error) {
	f.seen = req
	if f.decision.Decision == "" {
		return ports.Decision{
			RequestID: req.ID,
			Digest:    req.Digest,
			Decision:  ports.ApprovalGranted,
		}, nil
	}
	d := f.decision
	if d.Digest == "" {
		d.Digest = req.Digest
	}
	return d, nil
}

func (f *fakeGate) Pending(context.Context, string) ([]ports.ApprovalRequest, error) {
	return nil, nil
}

// A nil inner gate refuses rather than invents a decision — the same
// fail-closed answer the deployment already gets, now from the wrapper.
func TestNoInnerGateRefuses(t *testing.T) {
	g := NewRecoverGate(nil, nil)
	_, err := g.Request(context.Background(), approvalRequest())
	if err == nil {
		t.Fatal("a gate with no inner granted a mutating call")
	}
}
