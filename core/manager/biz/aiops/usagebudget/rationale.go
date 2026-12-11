package usagebudget

import (
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// rationale.go — the decisions D6 leaves open, and why each went the way
// it did. In the package rather than the PR description because these
// are the parts a reader will want to challenge, and the code is where
// they will be reading.
//
// # RiskClass: destructive
//
// approval.ProposeInput.RiskClass is "the producer's own statement of how
// far the action reaches", and the dual-sign rules key on it
// (cmd/opskeeper/dualsigngate.go scopeKeys: RiskClass, BlastRadius, Kind
// are each matched against policy/opskeeper/casbin/tenant_wide.json,
// whose resources are {read,write,destructive} ∪ blast radii).
//
// The three classes (core/domain/safety.go):
//
//	read         a pure observation, touches no external system
//	write        mutates OpsKeeper-managed state
//	destructive  mutates state outside OpsKeeper's control
//
// What the approved proposal DOES is a one-row write in ai_budgets — by
// the letter, "write". But the class is not a description of the SQL; it
// is the reach of the action, and the action's effect is that every AI
// call in the scope is refused: the assistant, the investigator, the
// loop. That is an outage of a feature for everyone in the scope, which
// is the blast the destructive tier exists to make expensive to sign.
// The cloud_bash precedent in main.go reasons the same way against the
// tool's self-declared "read": "双签规则看的正是这一行".
//
// The practical consequence: the shipped policy has a "destructive"
// rule whose role is admin, so an admin must be among the signers; and
// if the target carries a stricter sensitivity label the escalator can
// only raise the class from here, never lower it. "write" would have put
// the row below every destructive rule for the sake of a word that fits
// the UPDATE statement better than the consequence.
//
// # BlastRadius: "tenant_wide"
//
// Not one of domain's Radius* values. Those (pod, single-ns, namespace,
// cluster) bound infrastructure reach; a budget block reaches none, it
// reaches a population of callers. "tenant_wide" is already in the
// policy file as a resource with its own rule, is in approvalmodel's
// documented blast-radius vocabulary ("pod" / "namespace" / "cluster" /
// "tenant_wide"), and is what hitl uses for its widest radius
// (loop/mcp_adapter.go: dangerous -> tenant_wide). It is the only word
// in the tree that says "a whole population, not a thing".
//
// # Source: "system" (a new value)
//
// The model documents two: "agent" (a chat) and "flow" (an approval
// node). Neither is true here — there is no session and no node — and
// Source is displayed raw on the inbox card (web/src/pages/
// Approvals.tsx renders a.source), so "flow" would tell the operator a
// workflow asked when the evaluator did. Nothing in Go branches on
// Source for this kind (the one consumer, hitl/agentteams.go, checks
// its own kind). The column has no CHECK constraint, so "system" needs
// no migration. It is declared here as a constant, not added to
// model/approval, because that package is the inbox's and which origins
// exist is its vocabulary to grow; the integrator can lift it there if
// more system producers follow.
//
// # ProposedBy: 0
//
// The column is `not null;default:0`, and hitl/proposal.go already
// documents 0 as "系统提单" for its own proposal table. In biz/approval,
// ProposedBy is written to the row and read by nothing that decides:
// Sign/Reject take the SIGNER from the caller, the gate counts signers,
// and the escalator reads the target's label. An empty ProposedBy is
// therefore accepted as-is rather than inventing a system user id, which
// would put a fake human on rows that have none. The card shows the
// scope in the title instead.
//
// # Duplicate policy: (scope, period, action) unique
//
// Same scope + period is allowed twice when the actions differ: an
// alert row as the soft warning and a block row as the hard stop is the
// intended shape. Same scope + period + ACTION is refused (409): for
// alert it would be two incidents for one fact, for block two proposals
// and two answers for one flow.

// windowEndText renders the end of the window a blocked budget belongs
// to, for Allow's reason. Unknown when no window was ever recorded.
func windowEndText(b *model.AIBudget) string {
	if b == nil || b.BlockWindowStart == nil {
		return "an unknown time"
	}
	_, end := PeriodStart(b.Period, *b.BlockWindowStart)
	if end.IsZero() {
		return "an unknown time"
	}
	return end.UTC().Format(time.RFC3339)
}
