package main

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagebudget"
	bizapproval "github.com/vincent-wuhan/opskeeper/core/manager/biz/approval"
	manageraistore "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
	modelapproval "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

// These tests cover the composition root's half of a budget block: the five
// things a block DECLARES ITSELF TO BE on the approval row.
//
// The budget package says what a block is ABOUT — the card text, the window
// payload, the scope it reaches — and cannot name approval.Usecase without
// restoring an edge that was removed on purpose (decision 284). So the
// declarations live here, and they used to be asserted in the budget
// package's own tests against approval.ProposeInput. Those assertions moved
// with the code; this file is where they landed. A Kind, Source or
// RiskClass that silently changed value would not fail any build — it would
// put a cut-every-AI-call proposal in front of a human under a tier the
// dual-sign policy treats as cheap.
//
// fakeApprovalRepo is the inbox adapter's test double, reused: it records
// every row Create is asked to store, which is exactly "what the inbox
// would hold".

func newWiredBudgetProposer(t *testing.T) (*budgetProposer, *fakeApprovalRepo) {
	t.Helper()
	// The fake's constructor, not a bare literal: its row map must exist
	// before Create stores into it.
	repo := newFakeApprovalRepo()
	p := newBudgetProposer(bizapproval.NewUsecase(repo, nil))
	if p == nil {
		t.Fatal("newBudgetProposer returned nil for a wired usecase")
	}
	return p, repo
}

var blockWindowStart = time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

func sampleBlockRequest() usagebudget.ProposalRequest {
	return usagebudget.ProposalRequest{
		Title:   "Cut AI spend for user/7 (daily)",
		Summary: "Budget #1 (daily block) for user/7 is over its limit.",
		Payload: usagebudget.BlockPayload{
			BudgetID: 1, ScopeType: "user", ScopeID: "7", Period: "daily",
			WindowStart: blockWindowStart, WindowEnd: blockWindowStart.Add(24 * time.Hour),
			Tokens: 500,
		},
		ScopeID: "7",
	}
}

// TestBudgetProposerDeclaresTheBlockOnTheApprovalRow is the moved
// assertion: every declaration, checked against the row the usecase was
// asked to store.
func TestBudgetProposerDeclaresTheBlockOnTheApprovalRow(t *testing.T) {
	p, repo := newWiredBudgetProposer(t)

	proposal, err := p.Propose(context.Background(), sampleBlockRequest())
	if err != nil {
		t.Fatalf("Propose: %v", err)
	}
	if len(repo.created) != 1 {
		t.Fatalf("the inbox stored %d rows, want 1", len(repo.created))
	}
	row := repo.created[0]

	if row.Kind != "ai_budget_block" {
		t.Errorf("kind = %q, want ai_budget_block — the executor is registered under exactly this name, so another value is a signature that cuts nothing", row.Kind)
	}
	if row.Source != "system" {
		t.Errorf("source = %q, want system — the card shows it verbatim, and \"agent\"/\"flow\" would tell the operator something asked that did not", row.Source)
	}
	if row.RiskClass != "destructive" {
		t.Errorf("risk class = %q, want destructive — approving this refuses every AI call in the scope", row.RiskClass)
	}
	if row.BlastRadius != "tenant_wide" {
		t.Errorf("blast radius = %q, want tenant_wide", row.BlastRadius)
	}
	if row.ProposedBy != 0 {
		t.Errorf("proposed_by = %d, want 0 — the system proposed this; no operator asked for the cut", row.ProposedBy)
	}
	if row.Target != "7" {
		t.Errorf("target = %q, want the request's scope id — the escalation looks its sensitivity label up by this", row.Target)
	}
	if row.Status != modelapproval.StatusPending {
		t.Errorf("status = %q, want pending: a proposal is a question, and the block is not in force until a person answers", row.Status)
	}
	if proposal.ID != row.ID {
		t.Errorf("returned id = %q, want the stored row's id %q — the evaluator records it to reconcile the answer later", proposal.ID, row.ID)
	}
}

// TestBudgetProposerCarriesWhatTheBlockIsAbout: the request's own content
// reaches the row untouched. These are the parts a human reads and the
// executor acts on, so the adapter must pass them through rather than
// restate them.
func TestBudgetProposerCarriesWhatTheBlockIsAbout(t *testing.T) {
	p, repo := newWiredBudgetProposer(t)
	req := sampleBlockRequest()

	if _, err := p.Propose(context.Background(), req); err != nil {
		t.Fatalf("Propose: %v", err)
	}
	row := repo.created[0]

	if row.Title != req.Title || row.Summary != req.Summary {
		t.Errorf("card text changed in transit:\n title %q → %q\n summary %q → %q", req.Title, row.Title, req.Summary, row.Summary)
	}
	// The payload is serialized into the row; decode it and check the
	// window survived, since that is what makes a late approval harmless.
	var stored usagebudget.BlockPayload
	if err := json.Unmarshal([]byte(row.PayloadJSON), &stored); err != nil {
		t.Fatalf("payload is not the budget's BlockPayload: %v\n%s", err, row.PayloadJSON)
	}
	if stored.BudgetID != 1 || stored.ScopeID != "7" || stored.Tokens != 500 {
		t.Errorf("payload = %+v, want the request's", stored)
	}
	if !stored.WindowStart.Equal(blockWindowStart) || !stored.WindowEnd.Equal(blockWindowStart.Add(24*time.Hour)) {
		t.Errorf("window = [%s, %s), want the request's", stored.WindowStart, stored.WindowEnd)
	}
}

// TestBudgetProposerRefusesWhenNothingIsWired: an unwired approval usecase
// must not look like a successful proposal. The evaluator would otherwise
// record a proposal id for a row that does not exist and never ask again
// for that window.
func TestBudgetProposerRefusesWhenNothingIsWired(t *testing.T) {
	if newBudgetProposer(nil) != nil {
		t.Fatal("newBudgetProposer(nil) is non-nil: the budget usecase's nil-safe \"not wired\" path depends on it")
	}

	var absent *budgetProposer
	proposal, err := absent.Propose(context.Background(), sampleBlockRequest())
	if err == nil {
		t.Fatalf("an unwired proposer returned a proposal (%+v) instead of refusing", proposal)
	}
	if err != usagebudget.ErrProposerNotWired {
		t.Fatalf("err = %v, want ErrProposerNotWired — the evaluator keys its skip reason on this", err)
	}
	if proposal != nil {
		t.Errorf("proposal = %+v, want nil alongside the error", proposal)
	}
}

// TestBudgetProposerSurfacesTheInboxsOwnRefusal: a refusal from the
// approval usecase (a validation failure, a store error) is returned as
// is, so the evaluator can release the window it claimed and report why.
func TestBudgetProposerSurfacesTheInboxsOwnRefusal(t *testing.T) {
	p, _ := newWiredBudgetProposer(t)

	// An empty title is refused by approval.Usecase.Propose itself
	// ("kind + title required"), before any row is stored.
	_, err := p.Propose(context.Background(), usagebudget.ProposalRequest{ScopeID: "7"})
	if err == nil {
		t.Fatal("a request with no title was proposed; the inbox's own validation did not reach the caller")
	}
	if err == usagebudget.ErrProposerNotWired {
		t.Fatalf("err = ErrProposerNotWired for a WIRED usecase: the adapter is reporting its own state instead of the inbox's answer")
	}
}

// TestBudgetProposerSatisfiesThePort: the structural fact the budget
// package cannot check for itself — that its port has a production
// implementation at the composition root.
func TestBudgetProposerSatisfiesThePort(t *testing.T) {
	var _ usagebudget.Proposer = (*budgetProposer)(nil)
	// And the risk class it declares is a real ToolClass value, not a
	// string that happens to spell it: if the enum is renamed this stops
	// compiling rather than quietly sending the old spelling.
	if string(domain.ClassDestructive) != "destructive" {
		t.Fatalf("domain.ClassDestructive is now %q; update the expectation here and re-read the dual-sign policy, which matches on this string", string(domain.ClassDestructive))
	}
}

// ---- the read half: how the budget store reads approval statuses ----
//
// The store is in the aiops domain and must not name model/approval, so
// approvalStatusVocabulary answers for it from here. The tests below are
// the guard that used to sit in data/aiops/store (budget_outcome_test.go);
// they moved with the code when the mapping did.

// TestApprovalVocabularyMapsEachOutcome: every outcome the approval model
// declares translates to its budget counterpart, and nothing else does.
func TestApprovalVocabularyMapsEachOutcome(t *testing.T) {
	v := approvalStatusVocabulary{}
	cases := []struct {
		name   string
		status string
		want   string
	}{
		{"rejected", modelapproval.StatusRejected, usagebudget.ApprovalRejected},
		{"executed", modelapproval.StatusExecuted, usagebudget.ApprovalExecuted},
		{"approved", modelapproval.StatusApproved, usagebudget.ApprovalApproved},
		{"failed", modelapproval.StatusFailed, usagebudget.ApprovalFailed},
	}
	for _, c := range cases {
		if got := v.BudgetOutcomeOf(c.status); got != c.want {
			t.Errorf("%s: BudgetOutcomeOf(%q) = %q, want the budget package's %q — the evaluator would no longer recognise this outcome",
				c.name, c.status, got, c.want)
		}
	}
}

// TestApprovalOutcomeVocabularyIsExactlyTheModels: the two spellings are
// identical strings today, and that is load-bearing — the approvals table
// is written by the approval usecase with the model's values and read
// through this vocabulary. A status added to the model without a budget
// counterpart must show up here, not surface as a block that never
// resolves.
func TestApprovalOutcomeVocabularyIsExactlyTheModels(t *testing.T) {
	budget := map[string]bool{
		usagebudget.ApprovalRejected: true,
		usagebudget.ApprovalExecuted: true,
		usagebudget.ApprovalApproved: true,
		usagebudget.ApprovalFailed:   true,
	}
	model := map[string]bool{
		modelapproval.StatusRejected: true,
		modelapproval.StatusExecuted: true,
		modelapproval.StatusApproved: true,
		modelapproval.StatusFailed:   true,
		// Pending is excluded on both sides: it is not an outcome.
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

// TestApprovalVocabularyKeepsAnUnknownStatus: a status this build does not
// know is passed through untouched. Mapping it to a known outcome would
// be a guess about what a human decided; passed through, it matches none
// of the evaluator's cases and the block is reported as still pending.
func TestApprovalVocabularyKeepsAnUnknownStatus(t *testing.T) {
	v := approvalStatusVocabulary{}
	for _, unknown := range []string{"escalated", "expired", "", "REJECTED"} {
		if got := v.BudgetOutcomeOf(unknown); got != unknown {
			t.Errorf("BudgetOutcomeOf(%q) = %q, want it passed through unchanged", unknown, got)
		}
		if v.IsPending(unknown) {
			t.Errorf("IsPending(%q) = true; only the model's pending value is pending", unknown)
		}
	}
	if !v.IsPending(modelapproval.StatusPending) {
		t.Errorf("IsPending(%q) = false; a row still awaiting a human would be reported as a decided outcome", modelapproval.StatusPending)
	}
}

// TestPendingIsNotAnOutcome: "pending" must not map to any of the four
// outcomes, whatever IsPending says — the two are checked independently
// so a regression in either is caught on its own.
func TestPendingIsNotAnOutcome(t *testing.T) {
	v := approvalStatusVocabulary{}
	got := v.BudgetOutcomeOf(modelapproval.StatusPending)
	for _, outcome := range []string{
		usagebudget.ApprovalRejected, usagebudget.ApprovalExecuted,
		usagebudget.ApprovalApproved, usagebudget.ApprovalFailed,
	} {
		if got == outcome {
			t.Fatalf("pending mapped to %q: an unanswered proposal would be reconciled as decided", outcome)
		}
	}
}

// TestApprovalVocabularySatisfiesTheStoresPort: the structural fact the
// store cannot check for itself.
func TestApprovalVocabularySatisfiesTheStoresPort(t *testing.T) {
	var _ manageraistore.ApprovalStatusVocabulary = approvalStatusVocabulary{}
}
