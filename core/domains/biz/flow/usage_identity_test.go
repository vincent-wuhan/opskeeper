package flow

import (
	"context"
	"sync"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/domain"
)

// These tests pin what a flow model call's usage identity says (change
// ai-usage-identity, group A).
//
// The ledger decorator reads the identity off the call's context. Until
// this change neither flow call site stamped anything, so every flow model
// call reached the ledger with no role.
//
// Flow stamps the agent role and nothing else, and that is the whole of
// what it honestly knows:
//
//   - GenerateGraph turns an administrator's sentence into a graph. There
//     is no incident and no session behind it — it is design-time work —
//     so both of those are truly absent.
//   - An llm node runs inside a RunContext whose Trigger is a free-form
//     map whose shape depends on what fired the flow (alert, schedule,
//     manual, chat). Finding an incident id in it would mean guessing from
//     request content which key is the incident, which is exactly what the
//     ledger's identity rule forbids. If flow runs should be attributable
//     to an incident, the trigger has to say so in a typed field; until it
//     does, a blank incident is a true statement and a guessed one is not.

// identityLLM records the usage identity on the context of each call.
type identityLLM struct {
	mu   sync.Mutex
	seen []domain.UsageIdentity
}

func (f *identityLLM) RunLLM(ctx context.Context, _, _ string) (string, error) {
	f.mu.Lock()
	f.seen = append(f.seen, domain.UsageIdentityFromContext(ctx))
	f.mu.Unlock()
	return "{}", nil
}

func (f *identityLLM) snapshot() []domain.UsageIdentity {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.UsageIdentity(nil), f.seen...)
}

// TestGenerateGraphStampsItsRole: graph generation is design-time work and
// says so on the ledger.
func TestGenerateGraphStampsItsRole(t *testing.T) {
	llm := &identityLLM{}
	u := (&Usecase{}).WithLLM(llm)

	_, _ = u.GenerateGraph(context.Background(), "page the on-call when cpu is high")

	seen := llm.snapshot()
	if len(seen) == 0 {
		t.Fatal("the model was never called; the assertion below would be vacuous")
	}
	if seen[0].AgentRole != UsageAgentRoleGenerate {
		t.Errorf("agent role = %q, want %q", seen[0].AgentRole, UsageAgentRoleGenerate)
	}
	if seen[0].IncidentID != "" || seen[0].SessionID != "" {
		t.Errorf("graph generation claimed an identity it does not have: %+v", seen[0])
	}
}

// TestLLMNodeStampsItsRole: an llm node's model call carries the node's
// role, whatever the flow and whatever fired it.
func TestLLMNodeStampsItsRole(t *testing.T) {
	llm := &identityLLM{}
	_, err := execLLM(context.Background(), Executors{LLM: llm}, map[string]any{"prompt": "summarise"},
		&RunContext{Trigger: map[string]any{"incident_id": "7"}})
	if err != nil {
		t.Fatalf("execLLM: %v", err)
	}

	seen := llm.snapshot()
	if len(seen) == 0 {
		t.Fatal("the model was never called; the assertion below would be vacuous")
	}
	if seen[0].AgentRole != UsageAgentRoleLLMNode {
		t.Errorf("agent role = %q, want %q", seen[0].AgentRole, UsageAgentRoleLLMNode)
	}
	// The trigger payload names an incident, and the node still must not
	// claim one: which key of the free-form trigger is "the incident" is a
	// guess, and the ledger's identity rule forbids guessing from content.
	if seen[0].IncidentID != "" {
		t.Errorf("the node inferred incident %q from the trigger payload; that is the content guess the ledger forbids", seen[0].IncidentID)
	}
}

// TestFlowStampsKeepWhatTheCallerAlreadyPutThere: a caller that does know
// the identity (one that runs a flow on behalf of an incident) has it
// survive both call sites — the role stamp is narrow.
func TestFlowStampsKeepWhatTheCallerAlreadyPutThere(t *testing.T) {
	llm := &identityLLM{}
	ctx := domain.WithUsageIdentity(context.Background(), domain.UsageIdentity{IncidentID: "7", UserID: "42"})

	u := (&Usecase{}).WithLLM(llm)
	_, _ = u.GenerateGraph(ctx, "page the on-call when cpu is high")
	_, err := execLLM(ctx, Executors{LLM: llm}, map[string]any{"prompt": "summarise"}, &RunContext{})
	if err != nil {
		t.Fatalf("execLLM: %v", err)
	}

	for i, seen := range llm.snapshot() {
		if seen.IncidentID != "7" || seen.UserID != "42" {
			t.Errorf("call %d: identity = %+v; stamping the role erased what the caller stated", i, seen)
		}
	}
}

// TestFlowUsageRolesAreDistinctAndNamed: two call sites, two roles, so a
// per-role cost breakdown can tell design-time generation apart from
// in-flow inference.
func TestFlowUsageRolesAreDistinctAndNamed(t *testing.T) {
	if UsageAgentRoleGenerate == UsageAgentRoleLLMNode {
		t.Fatalf("both flow call sites declare the role %q; the ledger could not tell them apart", UsageAgentRoleGenerate)
	}
	for _, r := range []string{UsageAgentRoleGenerate, UsageAgentRoleLLMNode} {
		if r == "" {
			t.Fatal("a flow usage role is empty; an empty role stamps nothing")
		}
	}
}
