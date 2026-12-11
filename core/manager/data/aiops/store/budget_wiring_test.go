package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	glog "gorm.io/gorm/logger"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagebudget"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/alert"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/approval"
	alertstore "github.com/vincent-wuhan/opskeeper/core/manager/data/alert/store"
	approvalstore "github.com/vincent-wuhan/opskeeper/core/manager/data/approval/store"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	alertmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/alert"
	approvalmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

// budget_wiring_test.go — the whole D6 chain over real stores: ledger ->
// evaluator -> the REAL alert.Usecase.RecordFiring and the REAL
// approval.Usecase.Propose/Sign -> the registered executor -> Allow.
//
// The evaluator's own tests use fakes for the two collaborators; this
// file is the proof that the wiring the composition root writes in
// main.go (SetAlertRecorder / SetProposer / RegisterExecutor) holds with
// the production types, and that the two behaviours the design promises
// actually hold end to end: one incident per budget per window, and a
// block that only a human signature puts in force.
//
// The Proposer is the one place this file does not hand main.go's exact
// object to the evaluator. aiops does not import approval (decision 284),
// so *approval.Usecase does not satisfy usagebudget.Proposer directly;
// cmd/opskeeper/budget_proposer.go is the adapter main.go uses, and
// testBudgetProposer below is its same shape — it applies the same five
// declarations from the same constants. The real approval usecase is still
// behind it, so Sign and the registered executor run for real here. That
// the two adapters agree is checked from the composition root's side by
// cmd/opskeeper/budget_proposer_test.go.

// testBudgetProposer applies a budget block's five declarations onto the
// real approval usecase. Same shape as cmd/opskeeper's budgetProposer:
// Kind, Source, RiskClass and BlastRadius come from the usagebudget
// constants, Target from the request's scope. It exists because a store
// package cannot import the composition root, and because the alternative
// — handing *approval.Usecase straight to SetProposer — is the domain
// edge this slice had to remove.
type testBudgetProposer struct {
	uc *approval.Usecase
}

func (p testBudgetProposer) Propose(ctx context.Context, in usagebudget.ProposalRequest) (*usagebudget.Proposal, error) {
	row, err := p.uc.Propose(ctx, approval.ProposeInput{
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

// wiredBudgets assembles what main.go assembles, on sqlite.
type wiredBudgets struct {
	db       *gorm.DB
	budgets  *usagebudget.Usecase
	allow    usagebudget.AllowFunc
	alerts   *alert.Usecase
	approve  *approval.Usecase
	ledger   *UsageRecordRepo
	budgetDB *BudgetRepo
}

func wireBudgets(t *testing.T) *wiredBudgets {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: glog.Default.LogMode(glog.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := Migrate(db); err != nil {
		t.Fatalf("aiops Migrate: %v", err)
	}
	if err := alertstore.Migrate(db); err != nil {
		t.Fatalf("alert Migrate: %v", err)
	}
	if err := db.AutoMigrate(&approvalmodel.Approval{}); err != nil {
		t.Fatalf("approval Migrate: %v", err)
	}
	w := &wiredBudgets{db: db, ledger: NewUsageRecordRepo(db), budgetDB: NewBudgetRepo(db)}
	w.alerts = alert.NewUsecase(alertstore.NewRepo(db), nil)
	w.approve = approval.NewUsecase(approvalstore.NewRepo(db), nil)
	// The lines the integrator writes. The budget store reads approval
	// statuses through a vocabulary the composition root supplies — it is a
	// required argument of NewBudgetService, so it cannot be forgotten
	// (see its note).
	w.budgets, w.allow = NewBudgetService(db, testApprovalStatusVocabulary{}, nil)
	w.budgets.SetAlertRecorder(w.alerts)
	w.budgets.SetProposer(testBudgetProposer{uc: w.approve})
	w.approve.RegisterExecutor(usagebudget.KindBlock, w.budgets.BlockExecutor())
	return w
}

// testApprovalStatusVocabulary is the same shape as cmd/opskeeper's
// approvalStatusVocabulary: it answers with model/approval's values and
// translates them into the budget package's outcome names. A store package
// cannot import the composition root; and without it the store reports no
// decided approvals, which would silently turn the refusal-reconciliation
// test below into a no-op.
type testApprovalStatusVocabulary struct{}

func (testApprovalStatusVocabulary) IsPending(status string) bool {
	return status == approvalmodel.StatusPending
}

func (testApprovalStatusVocabulary) BudgetOutcomeOf(status string) string {
	switch status {
	case approvalmodel.StatusRejected:
		return usagebudget.ApprovalRejected
	case approvalmodel.StatusExecuted:
		return usagebudget.ApprovalExecuted
	case approvalmodel.StatusApproved:
		return usagebudget.ApprovalApproved
	case approvalmodel.StatusFailed:
		return usagebudget.ApprovalFailed
	default:
		return status
	}
}

func seedBudget(t *testing.T, w *wiredBudgets, b *model.AIBudget) *model.AIBudget {
	t.Helper()
	b.Enabled = true
	got, err := w.budgets.Create(context.Background(), b)
	if err != nil {
		t.Fatalf("Create budget: %v", err)
	}
	return got
}

func ledgerRow(ts time.Time, user string, tokens int64, reported, computed *float64) *model.UsageRecord {
	return &model.UsageRecord{
		TS: ts, Source: model.UsageSourceChat, RouteID: "r", Status: model.UsageStatusOK,
		UserID: user, InputTokens: tokens, CostReportedUSD: reported, CostComputedUSD: computed,
	}
}

func seedLedger(t *testing.T, w *wiredBudgets, rows ...*model.UsageRecord) {
	t.Helper()
	if err := w.ledger.BatchInsert(context.Background(), rows, 10); err != nil {
		t.Fatalf("ledger: %v", err)
	}
}

var wireNow = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

func TestWired_AlertAction_OneIncidentPerWindow(t *testing.T) {
	w := wireBudgets(t)
	ctx := context.Background()
	b := seedBudget(t, w, &model.AIBudget{ScopeType: "user", ScopeID: "7", Period: "daily", Action: "alert", TokenLimit: i64Store(100)})
	seedLedger(t, w, ledgerRow(wireNow, "7", 150, nil, nil))

	var incidents int64
	countIncidents := func() int64 {
		t.Helper()
		var n int64
		if err := w.db.Table("alert_incidents").Where("dedupe_key LIKE ?", "ai_budget_exceeded:%").Count(&n).Error; err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}

	for i := 0; i < 3; i++ {
		res, err := w.budgets.EvaluateAll(ctx, wireNow.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatalf("evaluate %d: %v", i+1, err)
		}
		if len(res) != 1 || !res[0].Alerted {
			t.Fatalf("evaluate %d: res = %+v", i+1, res)
		}
	}
	incidents = countIncidents()
	if incidents != 1 {
		t.Fatalf("incidents after 3 evaluations in one window = %d, want 1", incidents)
	}

	// The incident is the one the dedupe key names, and it was bumped
	// rather than duplicated: three firings, one row.
	var inc alertmodel.Incident
	start, _ := usagebudget.PeriodStart("daily", wireNow)
	if err := w.db.Where("dedupe_key = ?", usagebudget.AlertDedupeKey(b.ID, start)).First(&inc).Error; err != nil {
		t.Fatalf("load incident: %v", err)
	}
	if inc.EventCount < 2 {
		t.Errorf("event count = %d, want >= 2 (repeat firings bump the incident)", inc.EventCount)
	}
	if inc.Severity != "warning" || inc.SourceType != alertmodel.RuleSourceBuiltin {
		t.Errorf("severity/source = %q/%q", inc.Severity, inc.SourceType)
	}
	if inc.LabelsJSON == "" || inc.RunbookURL == "" {
		t.Errorf("incident carries no labels/runbook: %+v", inc)
	}

	// A new window, still over (new usage in it), is a new incident.
	seedLedger(t, w, ledgerRow(wireNow.Add(24*time.Hour), "7", 150, nil, nil))
	if _, err := w.budgets.EvaluateAll(ctx, wireNow.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := countIncidents(); n != 2 {
		t.Errorf("incidents after the next window = %d, want 2", n)
	}
}

// A budget back inside its limit does not fire; one that was disabled
// is not evaluated at all.
func TestWired_AlertAction_InsideLimitAndDisabled(t *testing.T) {
	w := wireBudgets(t)
	ctx := context.Background()
	seedBudget(t, w, &model.AIBudget{ScopeType: "user", ScopeID: "7", Period: "daily", Action: "alert", TokenLimit: i64Store(100)})
	// Created enabled (the API default), then disabled the way an admin
	// does: PUT with enabled=false.
	off := seedBudget(t, w, &model.AIBudget{ScopeType: "user", ScopeID: "8", Period: "daily", Action: "alert", TokenLimit: i64Store(1)})
	off.Enabled = false
	if err := w.budgets.Update(context.Background(), off.ID, off); err != nil {
		t.Fatalf("disable: %v", err)
	}
	seedLedger(t, w, ledgerRow(wireNow, "7", 100, nil, nil), ledgerRow(wireNow, "8", 9999, nil, nil))

	res, err := w.budgets.EvaluateAll(ctx, wireNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Over || res[0].Alerted {
		t.Fatalf("res = %+v, want one budget, not over, not alerted", res)
	}
	var n int64
	w.db.Table("alert_incidents").Count(&n)
	if n != 0 {
		t.Errorf("incidents = %d, want 0", n)
	}
}

// The block lifecycle through the REAL approval usecase: propose is
// pending, one admin signature decides (the shipped policy's destructive
// rule requires an admin among the signers), the executor puts the block
// in force, and Allow refuses from then on.
func TestWired_Block_ApprovedPutsTheBlockInForce(t *testing.T) {
	w := wireBudgets(t)
	ctx := context.Background()
	b := seedBudget(t, w, &model.AIBudget{ScopeType: "consumer", ScopeID: "ck-1", Period: "daily", Action: "block", CostLimitUSD: f64Store(1)})
	seedLedger(t, w, &model.UsageRecord{
		TS: wireNow, Source: model.UsageSourceChat, RouteID: "r", Status: model.UsageStatusOK,
		ConsumerKey: "ck-1", InputTokens: 10, CostReportedUSD: f64Store(2.5),
	})

	if ok, _ := w.allow(ctx, "consumer", "ck-1"); !ok {
		t.Fatal("nothing proposed yet, the scope must flow")
	}
	res, err := w.budgets.EvaluateAll(ctx, wireNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || !res[0].Proposed {
		t.Fatalf("res = %+v, want proposed", res)
	}
	approvalID := res[0].ApprovalID

	// PENDING is not a cut.
	if ok, reason := w.allow(ctx, "consumer", "ck-1"); !ok {
		t.Fatalf("a pending proposal cut the scope: %q", reason)
	}

	// The human decides: an admin signs.
	decided, isDecided, err := w.approve.Sign(ctx, approval.Signer{UserID: 1, Role: "admin", At: wireNow}, approvalID)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if !isDecided || decided.Status != approvalmodel.StatusExecuted {
		t.Fatalf("after one admin signature: decided = %v status = %q, want executed", isDecided, decided.Status)
	}
	// The executor's result is the blocked row.
	if decided.ResultJSON == nil || !contains(*decided.ResultJSON, `"block_state":"approved"`) {
		t.Errorf("executor result = %v", decided.ResultJSON)
	}

	ok, reason := w.allow(ctx, "consumer", "ck-1")
	if ok || !contains(reason, "ck-1") {
		t.Errorf("Allow = %v %q, want refused with the budget named", ok, reason)
	}
	row, _ := w.budgets.Get(ctx, b.ID)
	if !row.Blocked || row.BlockState != model.BudgetBlockApproved {
		t.Errorf("row = blocked %v state %q", row.Blocked, row.BlockState)
	}
	// And the scope stays cut across further evaluations in the window.
	w.budgets.EvaluateAll(ctx, wireNow.Add(time.Hour))
	if ok, _ := w.allow(ctx, "consumer", "ck-1"); ok {
		t.Error("the block lifted inside its window")
	}
}

// A refused cut: the human rejects, the evaluator learns it from the
// inbox (Reject runs no executor), the scope keeps flowing and the
// question is not asked again for this window.
func TestWired_Block_RejectedKeepsTheScopeFlowing(t *testing.T) {
	w := wireBudgets(t)
	ctx := context.Background()
	b := seedBudget(t, w, &model.AIBudget{ScopeType: "user", ScopeID: "7", Period: "daily", Action: "block", TokenLimit: i64Store(100)})
	seedLedger(t, w, ledgerRow(wireNow, "7", 150, nil, nil))

	res, _ := w.budgets.EvaluateAll(ctx, wireNow)
	if len(res) != 1 || !res[0].Proposed {
		t.Fatalf("res = %+v", res)
	}
	if err := w.approve.Reject(ctx, 9, res[0].ApprovalID, "end of month, let it run"); err != nil {
		t.Fatalf("Reject: %v", err)
	}
	for i := 0; i < 2; i++ {
		res, err := w.budgets.EvaluateAll(ctx, wireNow.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 1 || res[0].Proposed {
			t.Fatalf("evaluation %d proposed again after a rejection: %+v", i+1, res)
		}
	}
	var n int64
	w.db.Table("approvals").Where("kind = ?", usagebudget.KindBlock).Count(&n)
	if n != 1 {
		t.Errorf("proposals = %d, want 1", n)
	}
	row, _ := w.budgets.Get(ctx, b.ID)
	if row.BlockState != model.BudgetBlockRejected || row.Blocked {
		t.Errorf("row state = %q blocked = %v", row.BlockState, row.Blocked)
	}
	if ok, reason := w.allow(ctx, "user", "7"); !ok {
		t.Errorf("a rejected block refused the scope: %q", reason)
	}
}

// Allow fails CLOSED: if the budget rows cannot be read the scope is
// refused, because "cannot tell whether a block is in force" must not
// answer "go ahead".
func TestWired_Allow_FailsClosedOnStoreError(t *testing.T) {
	w := wireBudgets(t)
	seedBudget(t, w, &model.AIBudget{ScopeType: "user", ScopeID: "7", Period: "daily", Action: "block", TokenLimit: i64Store(100)})
	if err := w.db.Migrator().DropTable(&model.AIBudget{}); err != nil {
		t.Fatalf("drop: %v", err)
	}
	ok, reason := w.allow(context.Background(), "user", "7")
	if ok {
		t.Fatal("Allow answered true with the budget table gone")
	}
	if !contains(reason, "ai budget check failed") {
		t.Errorf("reason = %q, want the failure named", reason)
	}
}

func i64Store(v int64) *int64     { return &v }
func f64Store(v float64) *float64 { return &v }

func contains(s, sub string) bool { return strings.Contains(s, sub) }
