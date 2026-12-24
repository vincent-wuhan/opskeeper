package agentkernel

import (
	"context"
	"errors"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/domain"
)

// The budget gate (ai-usage-identity group C): the block budgets an
// operator approves in the ai_budgets table must actually stop AI calls.
// Until this file, Allow existed — the evaluator produced alerts and
// proposals — but nothing consulted it on any model call: the block was a
// row that said "cut spending" and a system that kept spending.
//
// The gate composes with the existing per-day cap rather than replacing
// it: both answers must be "go ahead", and the properties worth pinning
// are the two a wrong composition makes invisible —
//
//   - the scope comes off the call's ctx (the identity chain the ledger
//     already attributes usage by), never off the session id alone;
//   - an unwired gate or a store error refuses nothing silently: an
//     unwired gate allows (that is "no budgets exist"), a store error
//     refuses (a control that cannot read cannot answer "go ahead").

// scopeGate is a minimal AllowFunc stand-in: records the scope it was
// asked about and answers from a table.
type scopeGate struct {
	answers map[string]struct{ ok bool; reason string }
	err     error
	asked   []string
}

func (g *scopeGate) allow(_ context.Context, scopeType, scopeID string) (bool, string) {
	g.asked = append(g.asked, scopeType+"/"+scopeID)
	if g.err != nil {
		return false, g.err.Error()
	}
	if a, ok := g.answers[scopeType+"/"+scopeID]; ok {
		return a.ok, a.reason
	}
	return true, ""
}

func TestBudgetGateBlocksAScopeApprovedOnTheCtx(t *testing.T) {
	gate := &scopeGate{answers: map[string]struct {
		ok     bool
		reason string
	}{"incident/inc-7": {false, "budget “rca” is over its limit"}}}
	b := &Budget{Checker: allowAllChecker{}, Gate: gate.allow}

	ctx := domain.WithUsageIdentity(context.Background(), domain.UsageIdentity{
		IncidentID: "inc-7", AgentRole: "investigator",
	})
	allowed, reason := b.Allow(ctx, "any-session")
	if allowed {
		t.Fatal("a call whose incident scope has an approved block was allowed")
	}
	if reason != "budget “rca” is over its limit" {
		t.Errorf("reason = %q, want the gate's own reason", reason)
	}
	// The gate was asked about the incident, not the session.
	if len(gate.asked) != 1 || gate.asked[0] != "incident/inc-7" {
		t.Errorf("gate asked about %v, want [incident/inc-7] — the scope comes off the identity chain", gate.asked)
	}
}

func TestBudgetGateChecksEveryScopeTheIdentityNames(t *testing.T) {
	// One identity names up to three scopes (incident, task, user). Each
	// is consulted, in that order, and any one of them can refuse.
	gate := &scopeGate{}
	b := &Budget{Checker: allowAllChecker{}, Gate: gate.allow}
	_, _ = b.Allow(domain.WithUsageIdentity(context.Background(), domain.UsageIdentity{
		IncidentID: "i", TaskID: "k", UserID: "u",
	}), "s")
	want := []string{"incident/i", "task/k", "user/u"}
	if len(gate.asked) != len(want) {
		t.Fatalf("gate asked about %v, want %v", gate.asked, want)
	}
	for i, w := range want {
		if gate.asked[i] != w {
			t.Errorf("ask[%d] = %q, want %q", i, gate.asked[i], w)
		}
	}
}

func TestBudgetGateRefusesWhenTheStoreErrors(t *testing.T) {
	gate := &scopeGate{err: errors.New("db down")}
	b := &Budget{Checker: allowAllChecker{}, Gate: gate.allow}

	allowed, reason := b.Allow(context.Background(), "s")
	if allowed {
		t.Fatal("a store error was allowed: a control that cannot read its budgets must not answer go ahead")
	}
	if reason == "" {
		t.Error("the refusal carries no reason; the operator cannot tell a cut from an outage of the budget table")
	}
}

func TestBudgetGateAllowsWhenNothingIsWired(t *testing.T) {
	// "No gate" is "no budgets exist", not "everything is blocked".
	b := &Budget{Checker: allowAllChecker{}}
	if allowed, _ := b.Allow(context.Background(), "s"); !allowed {
		t.Fatal("an unwired gate refused a call")
	}
}

func TestBudgetGateWithNoLegacyCheckerStillGates(t *testing.T) {
	// The composition root builds the legacy cap and the scope gate from
	// different places; the scope gate must work when only it is wired.
	gate := &scopeGate{answers: map[string]struct {
		ok     bool
		reason string
	}{"user/42": {false, "cut"}}}
	b := &Budget{Gate: gate.allow}
	allowed, _ := b.Allow(domain.WithUsageIdentity(context.Background(), domain.UsageIdentity{UserID: "42"}), "s")
	if allowed {
		t.Fatal("a nil legacy checker silently disabled the scope gate")
	}
}

func TestBudgetGateKeepsTheLegacyCapRefusal(t *testing.T) {
	// The gate does not shadow the per-day cap: the cap's refusal comes
	// back as the reason when the scopes allow.
	gate := &scopeGate{}
	b := &Budget{Checker: refuseAllChecker{}, Gate: gate.allow}
	allowed, reason := b.Allow(context.Background(), "s")
	if allowed || reason != "daily cap reached" {
		t.Fatalf("allowed=%v reason=%q; want the legacy cap's refusal to survive composition", allowed, reason)
	}
}

// allowAllChecker / refuseAllChecker stand in for the legacy per-day cap.
type allowAllChecker struct{}

func (allowAllChecker) Check(context.Context, uint64, int) error { return nil }

type refuseAllChecker struct{}

func (refuseAllChecker) Check(context.Context, uint64, int) error {
	return errors.New("daily cap reached")
}
