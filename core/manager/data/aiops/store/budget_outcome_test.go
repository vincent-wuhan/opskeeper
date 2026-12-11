package store

import (
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagebudget"
	approvalmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

// The budget package and the approval model each spell the four outcomes a
// block proposal can have. The evaluator matches on the budget spelling and
// the approvals table stores the model's, and budgetApprovalOutcome is the
// one place the two meet. If either side renames a value and the other
// does not follow, nothing fails to compile and nothing fails at runtime:
// a rejected block simply stops matching its case, stays pending, and the
// evaluator keeps reporting it as awaiting an answer a human already gave.
//
// This file is where test-only imports may cross the aiops -> approval
// edge (the gate excludes them), which is exactly what makes it the right
// place to hold the two spellings together.

// TestBudgetApprovalOutcomesMatchTheApprovalModel: each budget outcome
// translates its model counterpart and nothing else does.
func TestBudgetApprovalOutcomesMatchTheApprovalModel(t *testing.T) {
	cases := []struct {
		name   string
		status string
		want   string
	}{
		{"rejected", approvalmodel.StatusRejected, usagebudget.ApprovalRejected},
		{"executed", approvalmodel.StatusExecuted, usagebudget.ApprovalExecuted},
		{"approved", approvalmodel.StatusApproved, usagebudget.ApprovalApproved},
		{"failed", approvalmodel.StatusFailed, usagebudget.ApprovalFailed},
	}
	for _, c := range cases {
		if got := budgetApprovalOutcome(c.status); got != c.want {
			t.Errorf("%s: budgetApprovalOutcome(%q) = %q, want the budget package's %q — the evaluator would no longer recognise this outcome",
				c.name, c.status, got, c.want)
		}
	}
}

// TestBudgetOutcomeVocabularyIsExactlyTheModels: the two spellings are
// identical strings today, and that is load-bearing rather than
// incidental — the approvals table is written by the approval usecase with
// the model's values and read here. A new status added to the model
// without a budget counterpart must show up in this test, not surface as
// a block that never resolves.
func TestBudgetOutcomeVocabularyIsExactlyTheModels(t *testing.T) {
	budget := map[string]bool{
		usagebudget.ApprovalRejected: true,
		usagebudget.ApprovalExecuted: true,
		usagebudget.ApprovalApproved: true,
		usagebudget.ApprovalFailed:   true,
	}
	model := map[string]bool{
		approvalmodel.StatusRejected: true,
		approvalmodel.StatusExecuted: true,
		approvalmodel.StatusApproved: true,
		approvalmodel.StatusFailed:   true,
		// Pending is excluded on both sides: a pending row is not an
		// outcome, and the repo's query filters it out before mapping.
	}
	for v := range budget {
		if !model[v] {
			t.Errorf("the budget package declares outcome %q, which model/approval does not have — the evaluator can never see it", v)
		}
	}
	for v := range model {
		if !budget[v] {
			t.Errorf("model/approval declares outcome %q with no budget counterpart — a block decided this way stays pending forever", v)
		}
	}
}

// TestBudgetApprovalOutcomeKeepsAnUnknownStatus: a status this build does
// not know is passed through untouched. The alternative — mapping it to a
// known outcome — would be a guess about what a human decided; passed
// through, it matches none of the evaluator's cases and the block is
// reported as still pending, which is true as far as this build knows.
func TestBudgetApprovalOutcomeKeepsAnUnknownStatus(t *testing.T) {
	for _, unknown := range []string{"escalated", "expired", "", "REJECTED"} {
		if got := budgetApprovalOutcome(unknown); got != unknown {
			t.Errorf("budgetApprovalOutcome(%q) = %q, want it passed through unchanged", unknown, got)
		}
	}
}

// TestPendingIsNotAnOutcome: "pending" must not map to any of the four
// outcomes. The repo's query already excludes pending rows; this pins that
// the mapping would not silently start treating one as decided if that
// filter were ever relaxed.
func TestPendingIsNotAnOutcome(t *testing.T) {
	got := budgetApprovalOutcome(approvalmodel.StatusPending)
	for _, outcome := range []string{
		usagebudget.ApprovalRejected, usagebudget.ApprovalExecuted,
		usagebudget.ApprovalApproved, usagebudget.ApprovalFailed,
	} {
		if got == outcome {
			t.Fatalf("pending mapped to %q: an unanswered proposal would be reconciled as decided", outcome)
		}
	}
	if got != approvalmodel.StatusPending {
		t.Errorf("pending = %q, want it passed through unchanged", got)
	}
}
