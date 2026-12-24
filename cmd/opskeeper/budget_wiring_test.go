package main

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	glog "gorm.io/gorm/logger"

	"github.com/vincent-wuhan/opskeeper/core/domain"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/agentkernel"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagebudget"
	managerbizapproval "github.com/vincent-wuhan/opskeeper/core/manager/biz/approval"
	manageraiopsdata "github.com/vincent-wuhan/opskeeper/core/manager/data/aiops/store"
	managerapprovaldata "github.com/vincent-wuhan/opskeeper/core/manager/data/approval/store"
	aiopsmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	approvalmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

// This file guards the wiring of the usage-budget loop (ai-usage-identity
// C 组): the evaluator, the alert recorder, the proposer, the block
// executor, and the kernel's Budget.Gate.
//
// usagebudget.Allow existed and was tested — and nothing called it on any
// model call. The whole ai_budgets slice (4.3–4.5) shipped as a library:
// rows could be written over the API, the evaluator could produce alerts
// and proposals, an approved block could land — and no call anywhere would
// be refused. The gap is exactly the shape the gate wiring test above
// records for RecoverGate: a type with green tests and no call site.
//
// What these tests pin is the assembly side of that: the builder function
// the composition root calls produces a budget whose Gate is the real
// usagebudget Allow over a real database, and the loop it starts drives
// that database. The gate's own behaviour (scope off the identity chain,
// store error refuses, unwired allows) is pinned in agentkernel; here it
// is the wiring that is the fact under test.

// newBudgetWiring is the shape buildAIOpsRuntime is handed: one function
// that returns the kernel's budget (cap + scope gate) and the loop parts
// (service, evaluator tick) the root starts. It is a named function for
// the same reason kernelApprovalGate is: a closure in main cannot be
// reached by a test, and an unwired gate is indistinguishable from a wired
// one until a budget is approved and nothing stops.
// newBudgetWiring is the shape buildAIOpsRuntime is handed: one function
// that returns the kernel's budget (cap + scope gate) and the loop the
// root starts. It is a named function for the same reason
// kernelApprovalGate is: a closure in main cannot be reached by a test,
// and an unwired gate is indistinguishable from a wired one until a
// budget is approved and nothing stops.
//
// The proposer and the block executor are attached here too — the whole
// approval half of the loop, in the order NewBudgetService's doc names.
func newBudgetWiring(db *gorm.DB, cap agentkernel.TokenBudget, approve *managerbizapproval.Usecase) (*agentkernel.Budget, *manageraiopsdata.BudgetLoop) {
	svc, gate := manageraiopsdata.NewBudgetService(db, approvalStatusVocabulary{}, discardLogger())
	loop := manageraiopsdata.NewBudgetLoop(svc)
	if svc != nil && approve != nil {
		svc.SetProposer(newBudgetProposer(approve))
		approve.RegisterExecutor(usagebudget.KindBlock, svc.BlockExecutor())
	}
	var b *agentkernel.Budget
	if cap != nil {
		b = agentkernel.NewBudget(cap, nil)
	} else {
		b = &agentkernel.Budget{}
	}
	b.Gate = gate
	return b, loop
}

func TestTheKernelsBudgetCarriesTheRealScopeGate(t *testing.T) {
	db := budgetTestDB(t)
	// An approved block on incident inc-7, the narrowest scope.
	seedBlockedBudget(t, db, "incident", "inc-7")

	b, _ := newBudgetWiring(db, nil, nil)
	if b.Gate == nil {
		t.Fatal("the kernel budget has no gate: an approved block would refuse nothing")
	}
	// The gate itself is exercised in agentkernel; here it is enough that
	// the same Allow the evaluator maintains refuses this scope.
	if allowed, _ := b.Gate(context.Background(), "incident", "inc-7"); allowed {
		t.Fatal("the gate the kernel carries does not refuse a scope with an approved block")
	}
}

func TestTheEvaluatorLoopDrivesTheGateDatabase(t *testing.T) {
	db := budgetTestDB(t)
	// A budget at 10 tokens with 50 spent in the current window: the
	// evaluator's first pass must put a pending block on it.
	seedBudgetAndSpend(t, db, "user", "42", 10, 50)

	approve := managerbizapproval.NewUsecase(managerapprovaldata.NewRepo(db), discardLogger())
	_, loop := newBudgetWiring(db, nil, approve)
	res, err := loop.EvaluateOnce(context.Background(), time.Now().UTC())
	if err != nil {
		t.Fatalf("EvaluateOnce: %v", err)
	}
	if len(res) == 0 {
		t.Fatal("the evaluator saw no budgets; the loop the root starts drives an empty system")
	}
	// Over its limit with a block action and a proposer: the row must now
	// carry a pending block and an approval id — the cut is a human's
	// decision, and the loop's job is to have asked.
	var row aiopsmodel.AIBudget
	if err := db.Where("scope_type = ? AND scope_id = ?", "user", "42").First(&row).Error; err != nil {
		t.Fatalf("read budget row: %v", err)
	}
	if row.BlockState != aiopsmodel.BudgetBlockPending || row.BlockApprovalID == "" {
		t.Fatalf("row = state %q approval %q; want a pending block with an approval id — the loop must have asked", row.BlockState, row.BlockApprovalID)
	}

	// The human approves; the next evaluation executes the block; the
	// kernel's budget (the same wiring) now refuses the scope. This is
	// C.3's end-to-end half, minus the alert notification, in one test.
	decided, isDecided, err := approve.Sign(ctx(t), managerbizapproval.Signer{UserID: 1, Role: "admin", At: time.Now().UTC()}, row.BlockApprovalID)
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if err != nil || !isDecided {
		t.Fatalf("approve: decided=%v err=%v", isDecided, err)
	}
	if decided.ResultJSON == nil || !strings.Contains(*decided.ResultJSON, `"block_state":"approved"`) {
		t.Fatalf("the approval did not execute the block: %v", decided.ResultJSON)
	}
	b, _ := newBudgetWiring(db, nil, approve)
	if allowed, _ := b.Allow(domain.WithUsageIdentity(ctx(t), domain.UsageIdentity{UserID: "42"}), "any"); allowed {
		t.Fatal("after an approved block the kernel budget still allows the scope")
	}
}

func budgetTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: glog.Default.LogMode(glog.Silent)})
	if err != nil {
		t.Fatalf("sqlite: %v", err)
	}
	if err := manageraiopsdata.Migrate(db); err != nil {
		t.Fatalf("migrate aiops: %v", err)
	}
	// The evaluator reconciles decided approvals, so the approvals table
	// must exist even when these tests create none of its rows.
	if err := db.AutoMigrate(&approvalmodel.Approval{}); err != nil {
		t.Fatalf("migrate approvals: %v", err)
	}
	return db
}

func seedBlockedBudget(t *testing.T, db *gorm.DB, scopeType, scopeID string) {
	t.Helper()
	limit := int64(10)
	start := time.Now().UTC().Add(-time.Hour)
	row := &aiopsmodel.AIBudget{
		Name: "cut rca", ScopeType: scopeType, ScopeID: scopeID,
		Period: "daily", Action: aiopsmodel.BudgetActionBlock,
		TokenLimit: &limit, Enabled: true,
		BlockState:       aiopsmodel.BudgetBlockApproved,
		BlockWindowStart: &start,
	}
	if err := db.Create(row).Error; err != nil {
		t.Fatalf("seed budget: %v", err)
	}
}

func seedBudgetAndSpend(t *testing.T, db *gorm.DB, scopeType, scopeID string, limit, spent int) {
	t.Helper()
	l := int64(limit)
	if err := db.Create(&aiopsmodel.AIBudget{
		Name: "cap", ScopeType: scopeType, ScopeID: scopeID,
		Period: "daily", Action: aiopsmodel.BudgetActionBlock,
		TokenLimit: &l, Enabled: true,
	}).Error; err != nil {
		t.Fatalf("seed budget: %v", err)
	}
	for i := 0; i < spent; i++ {
		if err := db.Create(&aiopsmodel.UsageRecord{
			TS: time.Now().UTC().Add(-time.Minute), Source: aiopsmodel.UsageSourceChat,
			UserID: scopeID, InputTokens: 1,
		}).Error; err != nil {
			t.Fatalf("seed usage row: %v", err)
		}
	}
}

// discardLogger is the loop-side logger for these tests: evaluation
// failures on the adversarial fixtures must not spam the test log.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// ctx is Background with a shorter name; the tests pass it repeatedly.
func ctx(t *testing.T) context.Context { t.Helper(); return context.Background() }
