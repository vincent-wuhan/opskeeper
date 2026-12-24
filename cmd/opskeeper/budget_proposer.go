// budget_proposer.go adapts the budget evaluator's Proposer port onto the
// approval usecase (ai-observability task 4.5, design D6: a block-action
// budget asks the human inbox; whether the cut happens is a person's
// decision).
//
// It lives here for the reason decision 284 records in
// scripts/domaincheck/main.go: the aiops -> approval domain edge was
// removed on purpose, and what that decision asked for is exactly this
// file's shape — the consumer states its need in its own vocabulary
// (usagebudget.ProposalRequest), and the one adapter that names the
// producer's concrete type sits at the composition root, where the only
// call to it already is. The first version of the budget slice had
// usagebudget import biz/approval directly and reuse approval.ProposeInput;
// the domain gate rejected it, correctly.
//
// What this adapter adds is everything a budget block DECLARES ITSELF TO
// BE on the approval row, and nothing about what it says:
//
//   - Kind       ai_budget_block — the executor registered for it turns a
//     signature into an in-force block.
//   - Source     system — not "agent" and not "flow": no session and no flow
//     node is asking, and the approval card shows Source verbatim.
//   - RiskClass  destructive — approving it refuses every AI call in a
//     scope, which is an outage for that scope's users. "write" would
//     describe the UPDATE the executor runs, not what a human is agreeing
//     to. destructive is the tier the default dual-sign policy makes
//     expensive on purpose.
//   - BlastRadius tenant_wide — it reaches a population of callers, not an
//     infrastructure scope.
//   - ProposedBy 0 — the system. No human typed this proposal into
//     existence, and inventing an operator id would put a person's name on
//     a cut they did not ask for.
//
// Target is the one field that comes from the request rather than from
// these constants: the escalation looks a sensitivity label up by it, so
// it has to be the scope the block actually reaches.
package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/llm"
	"github.com/vincent-wuhan/opskeeper/core/floor/config"
	"gorm.io/gorm"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/agentkernel"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagebudget"
	managerbizalert "github.com/vincent-wuhan/opskeeper/core/manager/biz/alert"
	managerbizapproval "github.com/vincent-wuhan/opskeeper/core/manager/biz/approval"
	manageraiopsdata "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	modelapproval "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

// budgetProposer adapts *approval.Usecase onto usagebudget.Proposer.
type budgetProposer struct {
	uc *managerbizapproval.Usecase
}

// newBudgetProposer wraps the approval usecase. A nil usecase yields a
// nil adapter, which leaves the budget usecase's Proposer unset: a
// block-action budget then logs and skips instead of failing the
// evaluation, and the alert-action budgets on the same pass still run.
func newBudgetProposer(uc *managerbizapproval.Usecase) *budgetProposer {
	if uc == nil {
		return nil
	}
	return &budgetProposer{uc: uc}
}

// Propose queues one budget block and returns enough of the row for the
// evaluator to record which approval governs the window.
func (p *budgetProposer) Propose(ctx context.Context, in usagebudget.ProposalRequest) (*usagebudget.Proposal, error) {
	if p == nil || p.uc == nil {
		// ErrGateNotWired is agentkernel's, for the kernel's gate; here the
		// honest answer is the approval usecase's own "not wired" rather than
		// another package's sentinel borrowed for its wording.
		return nil, usagebudget.ErrProposerNotWired
	}
	row, err := p.uc.Propose(ctx, managerbizapproval.ProposeInput{
		Kind:        usagebudget.KindBlock,
		Title:       in.Title,
		Summary:     in.Summary,
		Payload:     in.Payload,
		Source:      usagebudget.SourceSystem,
		ProposedBy:  0,
		RiskClass:   string(domain.ClassDestructive),
		BlastRadius: usagebudget.BlastRadiusTenantWide,
		Target:      in.ScopeID,
	})
	if err != nil {
		return nil, err
	}
	return &usagebudget.Proposal{ID: row.ID}, nil
}

// Compile-time proof the adapter satisfies the port it exists to bridge.
var _ usagebudget.Proposer = (*budgetProposer)(nil)

// approvalStatusVocabulary is the read half of the same boundary: how the
// budget store reads the approvals table's status column without naming
// model/approval itself. The store sits in the aiops domain (see
// ApprovalStatusVocabulary's comment in data/aiops/store/budget.go), so the
// approval model's spellings are supplied from here, where every other
// producer that sets them already lives.
type approvalStatusVocabulary struct{}

// IsPending reports whether an approval row is still awaiting a human.
func (approvalStatusVocabulary) IsPending(status string) bool {
	return status == modelapproval.StatusPending
}

// BudgetOutcomeOf translates a decided row's status into the budget
// package's outcome vocabulary. The two spellings are identical today; the
// translation exists so that stays a checked fact (see
// budget_proposer_test.go) instead of an assumption — a renamed value on
// either side would otherwise leave a rejected block matching no case and
// reported as pending forever. Anything this build does not recognise is
// returned unchanged.
func (approvalStatusVocabulary) BudgetOutcomeOf(status string) string {
	switch status {
	case modelapproval.StatusRejected:
		return usagebudget.ApprovalRejected
	case modelapproval.StatusExecuted:
		return usagebudget.ApprovalExecuted
	case modelapproval.StatusApproved:
		return usagebudget.ApprovalApproved
	case modelapproval.StatusFailed:
		return usagebudget.ApprovalFailed
	default:
		return status
	}
}

// Compile-time proof the vocabulary satisfies the store's port.
var _ manageraiopsdata.ApprovalStatusVocabulary = approvalStatusVocabulary{}

// budgetEvalInterval reads the evaluator tick from the environment, with a
// default of one minute: the same order as the alert evaluator's interval,
// and a window in which an approved block is noticed without the gate
// polling the store on every call (Allow reads live, the tick only
// maintains alerts and proposals).
func budgetEvalInterval(cfg *config.Config) time.Duration {
	if v := os.Getenv("OPSKEEPER_AI_BUDGET_EVAL_INTERVAL"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return time.Minute
}

// BudgetWiring is what main hands buildAIOpsRuntime: the kernel's scope
// gate, and the service whose routes the router block mounts later.
type BudgetWiring struct {
	Gate func(ctx context.Context, scopeType, scopeID string) (bool, string)
	Svc  *usagebudget.Usecase
}

// assembleBudgetLoop builds the whole ai-budget loop in main's scope,
// where the collaborators live (approvalUC for proposals and the block
// executor, alertUC for the alert action), and returns the gate the
// kernel needs plus the service for route mounting in the router block.
//
// The shape mirrors newBudgetWiring in budget_wiring_test.go — the test
// drives this assembly's parts against a real database; what it cannot
// reach (main's variable scope) is the three lines at the call site.
func assembleBudgetLoop(db *gorm.DB, cap *llm.InMemoryBudget, approve *managerbizapproval.Usecase,
	alerts *managerbizalert.Usecase, ctx context.Context, cfg *config.Config, log *slog.Logger) *BudgetWiring {
	var tokenCap agentkernel.TokenBudget
	if cap != nil {
		// Typed nil must not become a non-nil interface (see the same note
		// at the kernel budget site in buildAIOpsRuntime).
		tokenCap = cap
	}
	_ = tokenCap // the cap itself is composed at the kernel site, not here
	svc, gate := manageraiopsdata.NewBudgetService(db, approvalStatusVocabulary{}, log)
	if svc == nil {
		return &BudgetWiring{}
	}
	loop := manageraiopsdata.NewBudgetLoop(svc)
	if approve != nil {
		svc.SetProposer(newBudgetProposer(approve))
		approve.RegisterExecutor(usagebudget.KindBlock, svc.BlockExecutor())
	}
	if alerts != nil {
		svc.SetAlertRecorder(alerts)
	}
	go loop.Run(ctx, budgetEvalInterval(cfg), log.With(slog.String("comp", "ai-budget")))
	return &BudgetWiring{Gate: gate, Svc: svc}
}
