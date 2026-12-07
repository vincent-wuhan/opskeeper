// recovergate.go is the recover-to-human bottom of the kernel's risk
// decision (open-webui-adopt-governance, recover-to-human).
//
// OpsKeeper has no LLM risk-scoring surface to wrap — severity is pure
// rule classification (core/manager/biz/hitl/policy.go, the tool's Class)
// and an approval comes from a human in the inbox, never from a model.
// So there is no "auto infrastructure unavailable → downgrade to ask"
// path to protect: every non-read call already ends at a human or a
// refusal.
//
// What a plain rules surface can still lose is the Go-level failure of
// the gate itself. The wrapped gate sits on an inbox that talks to a
// store, a console session, a decision writer; a panic in any of those
// today unwinds the turn's hook, and how the turn is then reported is
// whichever kernel is driving it. This wrapper makes the invariant
// structural instead of per-kernel: whatever the wrapped gate does —
// panic, error, or a decision the port cannot express — the answer that
// reaches the call is a refusal or a re-queue, never a grant.
//
// The direction is the one the rest of this package already holds:
// InboxGate refuses a misconfiguration rather than passing the call
// through, and DeferredGate turns "not settled" into a question. This is
// the same rule at the outermost edge: a risk decision that failed is a
// decision that was never made, and an undecided mutating call must
// reach a human again — it must never silently become full access.
package agentkernel

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/vincent-wuhan/opskeeper/core/ports"
)

// RecoverGate wraps an ApprovalGate so that no failure of the gate can
// become a grant.
//
// It is the outermost wrapper: it judges nothing itself, it only guarantees
// that the wrapped gate's answer survives delivery. A panic is recovered
// and reported as a refusal. A returned error is likewise a refusal — the
// error already is the gate saying "I could not decide", and a caller that
// translated that into access would be second-guessing a refusal it did
// not understand.
type RecoverGate struct {
	inner ports.ApprovalGate
	log   *slog.Logger
}

// NewRecoverGate wraps inner. A nil inner is accepted: the wrapper then
// refuses every mutating call, which is the same fail-closed answer a
// deployment with no gate at all already gets (see ports.ApprovalGate's
// documented contract), now delivered through one wrapper instead of
// sprinkled over the callers.
func NewRecoverGate(inner ports.ApprovalGate, log *slog.Logger) *RecoverGate {
	if log == nil {
		log = slog.Default()
	}
	return &RecoverGate{inner: inner, log: log}
}

// Request answers one mutating call.
//
// The invariant, stated so it cannot be read as an accident:
//
//	a gate that panicked, errored, or returned nothing never grants —
//	it must never silently become full access.
//
// A refusal here is not a denial the operator made. That difference is
// carried in the note ("recover-to-human: ..."), so the console can render
// "the approval machinery failed; decide again" as distinct from "somebody
// said no".
func (g *RecoverGate) Request(ctx context.Context, req ports.ApprovalRequest) (d ports.Decision, err error) {
	if g == nil {
		return ports.Decision{}, &ports.GateError{
			Reason: ports.GateDenied,
			Err:    fmt.Errorf("no gate is wired for tool %q", req.ToolName),
		}
	}
	d, err = g.request(ctx, req)
	if err != nil {
		// An error from the gate is a failure to decide, and a failure to
		// decide is a refusal. It is reported rather than retried here: the
		// gate already owns whatever retry policy its store allows, and a
		// wrapper retrying an approval flow could double-ask an operator
		// for one call.
		g.log.Warn("approval gate failed; refusing the call",
			slog.String("tool", req.ToolName),
			slog.String("request", req.ID),
			slog.Any("err", err))
		return ports.Decision{}, err
	}
	if d.Decision == ports.ApprovalGranted && d.Digest == "" && g.inner != nil {
		// A grant with no digest cannot bind to this call, and the kernel
		// refuses it downstream anyway. Surfacing it here as the refusal it
		// will become keeps the invariant in one place rather than relying
		// on every future consumer to re-derive it.
		g.log.Warn("approval gate returned an unbound grant; refusing",
			slog.String("tool", req.ToolName),
			slog.String("request", req.ID))
		return ports.Decision{}, &ports.GateError{
			Reason: ports.GateDenied,
			Err:    fmt.Errorf("the gate granted without a digest for tool %q", req.ToolName),
		}
	}
	return d, nil
}

// request runs the wrapped gate under a recover. Split from Request so the
// error path above stays readable.
func (g *RecoverGate) request(ctx context.Context, req ports.ApprovalRequest) (d ports.Decision, err error) {
	defer func() {
		if r := recover(); r != nil {
			g.log.Error("approval gate panicked; refusing the call",
				slog.String("tool", req.ToolName),
				slog.String("request", req.ID),
				slog.Any("panic", r))
			// The panic swallowed whatever state the gate was mid-way
			// through writing — the row may or may not exist, the decision
			// may or may not have landed. The only answer that is safe for
			// every one of those worlds is a refusal, phrased so the
			// operator re-asks rather than assumes the call ran.
			d = ports.Decision{}
			err = &ports.GateError{
				Reason: ports.GateDenied,
				Err:    fmt.Errorf("recover-to-human: approval gate panicked while deciding tool %q; re-ask", req.ToolName),
			}
		}
	}()
	if g.inner == nil {
		return ports.Decision{}, &ports.GateError{
			Reason: ports.GateDenied,
			Err:    fmt.Errorf("no approval path is wired for tool %q", req.ToolName),
		}
	}
	return g.inner.Request(ctx, req)
}

// Pending answers a reconnecting console's question about a session's
// queue. A read path cannot authorise anything, so failures here surface
// as they are rather than being folded into the refuse rule above.
func (g *RecoverGate) Pending(ctx context.Context, sessionID string) ([]ports.ApprovalRequest, error) {
	if g == nil || g.inner == nil {
		return nil, ErrGateNotWired
	}
	return g.inner.Pending(ctx, sessionID)
}

var _ ports.ApprovalGate = (*RecoverGate)(nil)
