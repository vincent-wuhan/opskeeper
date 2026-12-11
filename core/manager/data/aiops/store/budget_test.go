package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagebudget"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	approvalmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

var bBase = time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC) // a Monday

func budgetRow(scope string, period string, action string) *model.AIBudget {
	return &model.AIBudget{ScopeType: "user", ScopeID: scope, Period: period, Action: action, TokenLimit: i64Store(100), Enabled: true}
}

// Migrate is idempotent with ai_budgets registered, keeps rows, and the
// table carries the unique index and the CHECK constraints the model
// declares.
func TestBudgetMigrateIdempotent(t *testing.T) {
	db, _ := newUsageDB(t)
	repo := NewBudgetRepo(db)
	ctx := context.Background()
	if err := repo.Create(ctx, budgetRow("1", "daily", "alert")); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := Migrate(db); err != nil {
			t.Fatalf("Migrate run %d: %v", i+2, err)
		}
	}
	rows, err := repo.ListByFilter(ctx, "", "", "")
	if err != nil || len(rows) != 1 {
		t.Fatalf("after re-migrate rows = %d err = %v, want 1", len(rows), err)
	}
	idxs, err := db.Migrator().GetIndexes(&model.AIBudget{})
	if err != nil {
		t.Fatalf("indexes: %v", err)
	}
	found := false
	for _, ix := range idxs {
		unique, ok := ix.Unique()
		if ix.Name() == "idx_ai_budget_key" && ok && unique {
			found = true
		}
	}
	if !found {
		t.Errorf("unique index idx_ai_budget_key missing; have %v", idxs)
	}
}

// The ledger read: the scope column, the half-open window, the token
// sum (every segment, NULL as 0) and the reported-first cost fold.
func TestScopeUsage_ScopeWindowAndTokens(t *testing.T) {
	_, repo := newUsageDB(t)
	ctx := context.Background()
	from, to := bBase, bBase.Add(24*time.Hour)
	mk := func(ts time.Time, user string, in, out int64, cr, cw, rs *int64) *model.UsageRecord {
		r := &model.UsageRecord{TS: ts, Source: model.UsageSourceChat, Status: model.UsageStatusOK, UserID: user,
			InputTokens: in, OutputTokens: out, CacheReadTokens: cr, CacheWriteTokens: cw, ReasoningTokens: rs}
		return r
	}
	rows := []*model.UsageRecord{
		mk(bBase, "7", 100, 50, i64Store(10), i64Store(5), nil),        // 165
		mk(bBase.Add(time.Hour), "7", 1, 2, nil, nil, i64Store(3)),     // 6
		mk(bBase.Add(23*time.Hour), "7", 10, 0, i64Store(0), nil, nil), // 10
		mk(bBase.Add(-time.Nanosecond), "7", 9999, 0, nil, nil, nil),   // before: excluded
		mk(to, "7", 9999, 0, nil, nil, nil),                            // at To: excluded
		mk(bBase.Add(time.Hour), "8", 9999, 9999, nil, nil, nil),       // another user
	}
	if err := repo.BatchInsert(ctx, rows, 10); err != nil {
		t.Fatalf("seed: %v", err)
	}
	got, err := repo.ScopeUsage(ctx, "user", "7", from, to)
	if err != nil {
		t.Fatalf("ScopeUsage: %v", err)
	}
	if got.Tokens != 181 {
		t.Errorf("tokens = %d, want 181 (every segment summed, NULL as 0)", got.Tokens)
	}
	// The id is matched as a string, not a prefix or a number.
	if got, _ := repo.ScopeUsage(ctx, "user", "8", from, to); got.Tokens != 19998 {
		t.Errorf("other user tokens = %d", got.Tokens)
	}
	// The scope type selects the column.
	if got, _ := repo.ScopeUsage(ctx, "task", "7", from, to); got.Tokens != 0 {
		t.Errorf("user_id matched as a task_id: %d", got.Tokens)
	}
	if got, _ := repo.ScopeUsage(ctx, "consumer", "7", from, to); got.Tokens != 0 {
		t.Errorf("user_id matched as a consumer_key: %d", got.Tokens)
	}
	// An empty id matches nothing (it is the "absent" sentinel on the
	// ledger, not a scope).
	if got, _ := repo.ScopeUsage(ctx, "user", "", from, to); got.Tokens != 0 {
		t.Errorf("empty scope id matched rows: %d", got.Tokens)
	}
	// team has no ledger column: zero usage, no error.
	if got, err := repo.ScopeUsage(ctx, "team", "x", from, to); err != nil || got.Tokens != 0 {
		t.Errorf("team scope: %v %v", got, err)
	}
	if _, err := repo.ScopeUsage(ctx, "bogus", "x", from, to); !errors.Is(err, errs.ErrInvalid) {
		t.Errorf("unknown scope err = %v, want ErrInvalid", err)
	}
}

// D4: reported first, computed as the fallback, decided PER ROW. Mixing
// the two columns into one sum would double-count the rows that have
// both.
func TestScopeUsage_CostReportedFirstComputedFallback(t *testing.T) {
	_, repo := newUsageDB(t)
	ctx := context.Background()
	from, to := bBase, bBase.Add(24*time.Hour)
	cost := func(reported, computed *float64) *model.UsageRecord {
		return &model.UsageRecord{TS: bBase, Source: model.UsageSourceChat, Status: model.UsageStatusOK, UserID: "7",
			CostReportedUSD: reported, CostComputedUSD: computed}
	}
	rows := []*model.UsageRecord{
		cost(f64Store(0.30), f64Store(0.99)), // reported wins: 0.30
		cost(nil, f64Store(0.20)),            // fallback: 0.20
		cost(f64Store(0.10), nil),            // 0.10
		cost(nil, nil),                       // nothing known: contributes nothing
		{TS: bBase, Source: model.UsageSourceChat, Status: model.UsageStatusOK, UserID: "8", CostReportedUSD: f64Store(50)},
	}
	if err := repo.BatchInsert(ctx, rows, 10); err != nil {
		t.Fatalf("seed: %v", err)
	}
	got, err := repo.ScopeUsage(ctx, "user", "7", from, to)
	if err != nil {
		t.Fatalf("ScopeUsage: %v", err)
	}
	if diff := got.CostUSD - 0.60; diff > 1e-9 || diff < -1e-9 {
		t.Errorf("cost = %.6f, want 0.60 (0.30 + 0.20 + 0.10)", got.CostUSD)
	}
	if !got.CostKnown {
		t.Error("CostKnown = false with cost rows in the window")
	}
}

// No rows / no cost at all: CostKnown is false, so a cost budget does
// not read "0 USD" as a real zero.
func TestScopeUsage_NoCostIsUnknown(t *testing.T) {
	_, repo := newUsageDB(t)
	ctx := context.Background()
	from, to := bBase, bBase.Add(24*time.Hour)
	got, err := repo.ScopeUsage(ctx, "user", "7", from, to)
	if err != nil || got.CostKnown || got.Tokens != 0 || got.CostUSD != 0 {
		t.Fatalf("empty window: %+v %v", got, err)
	}
	repo.BatchInsert(ctx, []*model.UsageRecord{{TS: bBase, Source: model.UsageSourceChat, Status: model.UsageStatusOK, UserID: "7", InputTokens: 5}}, 10)
	got, _ = repo.ScopeUsage(ctx, "user", "7", from, to)
	if got.CostKnown || got.Tokens != 5 {
		t.Errorf("tokens without cost: %+v, want tokens 5 and CostKnown false", got)
	}
	// One row with a cost among rows without: known, and the cost is
	// only that row's.
	repo.BatchInsert(ctx, []*model.UsageRecord{{TS: bBase, Source: model.UsageSourceChat, Status: model.UsageStatusOK, UserID: "7", CostComputedUSD: f64Store(0.4)}}, 10)
	got, _ = repo.ScopeUsage(ctx, "user", "7", from, to)
	if !got.CostKnown || got.CostUSD != 0.4 {
		t.Errorf("partial cost: %+v, want known and 0.4", got)
	}
}

func TestBudgetRepo_CRUDAndUniqueness(t *testing.T) {
	db, _ := newUsageDB(t)
	repo := NewBudgetRepo(db)
	ctx := context.Background()

	b := budgetRow("7", "daily", "alert")
	b.CostLimitUSD = nil
	if err := repo.Create(ctx, b); err != nil {
		t.Fatalf("create: %v", err)
	}
	// Same scope+period+action: conflict.
	if err := repo.Create(ctx, budgetRow("7", "daily", "alert")); !errors.Is(err, errs.ErrConflict) {
		t.Errorf("duplicate err = %v, want ErrConflict", err)
	}
	// Same scope+period, other action: the intended soft+hard pair.
	if err := repo.Create(ctx, budgetRow("7", "daily", "block")); err != nil {
		t.Errorf("alert+block pair rejected: %v", err)
	}
	// Same scope+action, other period.
	if err := repo.Create(ctx, budgetRow("7", "weekly", "alert")); err != nil {
		t.Errorf("second period rejected: %v", err)
	}
	// Other scope.
	if err := repo.Create(ctx, budgetRow("8", "daily", "alert")); err != nil {
		t.Errorf("other scope rejected: %v", err)
	}

	// Filters.
	if rows, _ := repo.ListByFilter(ctx, "user", "7", "daily"); len(rows) != 2 {
		t.Errorf("user/7/daily rows = %d, want 2", len(rows))
	}
	if rows, _ := repo.ListByFilter(ctx, "", "", "weekly"); len(rows) != 1 {
		t.Errorf("weekly rows = %d, want 1", len(rows))
	}
	if rows, _ := repo.ListEnabled(ctx); len(rows) != 4 {
		t.Errorf("enabled rows = %d, want 4", len(rows))
	}

	// Update is a full replace of the editable columns and can clear a
	// limit; created_by and the state columns are not editable.
	patch := &model.AIBudget{ScopeType: "user", ScopeID: "7", Period: "monthly", Action: "alert", CostLimitUSD: f64Store(5), Name: "renamed", Enabled: true,
		CreatedBy: 999, BlockState: model.BudgetBlockApproved}
	if err := repo.Update(ctx, b.ID, patch); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, _ := repo.Get(ctx, b.ID)
	if got.Period != "monthly" || got.TokenLimit != nil || got.CostLimitUSD == nil || *got.CostLimitUSD != 5 || got.Name != "renamed" {
		t.Errorf("update did not replace: %+v", got)
	}
	if got.CreatedBy == 999 {
		t.Error("update wrote created_by")
	}
	if got.BlockState != "" {
		t.Errorf("update wrote block_state: %q", got.BlockState)
	}
	// Moving onto an occupied key conflicts.
	if err := repo.Update(ctx, b.ID, &model.AIBudget{ScopeType: "user", ScopeID: "8", Period: "daily", Action: "alert", TokenLimit: i64Store(1), Enabled: true}); !errors.Is(err, errs.ErrConflict) {
		t.Errorf("update onto a duplicate err = %v, want ErrConflict", err)
	}
	if err := repo.Update(ctx, 999, patch); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("update missing err = %v", err)
	}
	if _, err := repo.Get(ctx, 999); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("get missing err = %v", err)
	}
	if err := repo.Delete(ctx, 999); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("delete missing err = %v", err)
	}
	if err := repo.Delete(ctx, b.ID); err != nil {
		t.Errorf("delete: %v", err)
	}
}

// AfterFind derives Blocked from BlockState, and the CHECK constraints
// refuse undeclared values.
func TestBudgetRepo_BlockedIsDerivedAndCheckConstraints(t *testing.T) {
	db, _ := newUsageDB(t)
	repo := NewBudgetRepo(db)
	ctx := context.Background()
	repo.Create(ctx, budgetRow("7", "daily", "block"))
	start := bBase
	won, err := repo.OpenProposal(ctx, 1, start)
	if err != nil || !won {
		t.Fatalf("OpenProposal: %v %v", won, err)
	}
	// The claim is once per window.
	if won, _ := repo.OpenProposal(ctx, 1, start); won {
		t.Error("a second OpenProposal on the same window won")
	}
	row, _ := repo.Get(ctx, 1)
	if row.BlockState != model.BudgetBlockPending || row.Blocked {
		t.Errorf("state = %q blocked = %v", row.BlockState, row.Blocked)
	}
	if err := repo.SetBlockState(ctx, 1, start, model.BudgetBlockApproved); err != nil {
		t.Fatal(err)
	}
	row, _ = repo.Get(ctx, 1)
	if !row.Blocked {
		t.Error("Blocked is not derived from an approved state")
	}
	// A different window: refused.
	if err := repo.SetBlockState(ctx, 1, start.Add(24*time.Hour), model.BudgetBlockRejected); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("state write for another window err = %v, want ErrNotFound", err)
	}
	// ListAffecting is Allow's read.
	aff, _ := repo.ListAffecting(ctx, "user", "7")
	if len(aff) != 1 || aff[0].BlockState != model.BudgetBlockApproved {
		t.Errorf("affecting = %+v", aff)
	}
	if aff, _ := repo.ListAffecting(ctx, "user", "8"); len(aff) != 0 {
		t.Errorf("another scope has affecting rows: %+v", aff)
	}
	// Reset clears everything.
	if err := repo.ResetState(ctx, 1); err != nil {
		t.Fatal(err)
	}
	row, _ = repo.Get(ctx, 1)
	if row.BlockState != "" || row.BlockWindowStart != nil || row.Blocked {
		t.Errorf("after reset: %+v", row)
	}
	if aff, _ := repo.ListAffecting(ctx, "user", "7"); len(aff) != 0 {
		t.Errorf("after reset affecting = %+v", aff)
	}

	// The CHECK constraints refuse undeclared values at the store.
	bad := []*model.AIBudget{
		{ScopeType: "galaxy", ScopeID: "9", Period: "daily", Action: "alert", TokenLimit: i64Store(1), Enabled: true},
		{ScopeType: "user", ScopeID: "9", Period: "hourly", Action: "alert", TokenLimit: i64Store(1), Enabled: true},
		{ScopeType: "user", ScopeID: "9", Period: "daily", Action: "throttle", TokenLimit: i64Store(1), Enabled: true},
	}
	for i, b := range bad {
		if err := repo.Create(ctx, b); err == nil {
			t.Errorf("case %d: an undeclared scope/period/action was stored", i)
		}
	}
	if rows, _ := repo.ListByFilter(ctx, "user", "9", ""); len(rows) != 0 {
		t.Errorf("a refused row is in the table: %+v", rows)
	}
}

// The budget store reads approval statuses through a vocabulary the
// composition root supplies; it is in the aiops domain and must not name
// model/approval (decision 284). These two tests pin the store's side of
// that: it consults the vocabulary, and it does not invent one.

// TestBudgetRepoDecidedConsultsTheWiredVocabulary: the store does not decide
// for itself which statuses are pending or what they mean in the budget's
// vocabulary — it asks. A store that guessed "anything not in a hard-coded
// list is decided" would reconcile a block on a status the evaluator has
// never heard of.
func TestBudgetRepoDecidedConsultsTheWiredVocabulary(t *testing.T) {
	db, _ := newUsageDB(t)
	// The approvals table belongs to the approval domain; create it the way
	// the wiring test does, so the store's read has something to read.
	if err := db.AutoMigrate(&approvalmodel.Approval{}); err != nil {
		t.Fatalf("approvals migrate: %v", err)
	}
	repo := NewBudgetRepo(db)
	if err := repo.Create(context.Background(), &model.AIBudget{ScopeType: "user", ScopeID: "7", Period: "daily", Action: "block", TokenLimit: i64Store(10), Enabled: true}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	spy := &recordingVocabulary{pending: map[string]bool{"waiting": true}}
	repo.SetApprovalStatusVocabulary(spy)
	// The approvals table is the approval domain's; the store only reads
	// it. Seed one row per status shape directly.
	for id, status := range map[string]string{"a-wait": "waiting", "a-rej": "refused", "a-odd": "something-new"} {
		if err := db.Exec("INSERT INTO approvals (id, kind, status, title, payload_json) VALUES (?, ?, ?, ?, ?)", id, usagebudget.KindBlock, status, "seed "+id, "{}").Error; err != nil {
			t.Fatalf("seed approval %s: %v", id, err)
		}
	}

	decided, err := repo.DecidedBlockApprovals(context.Background())
	if err != nil {
		t.Fatalf("DecidedBlockApprovals: %v", err)
	}

	// Pending is excluded, and only the wired vocabulary says which is pending.
	if _, ok := decided["a-wait"]; ok {
		t.Errorf("the pending row was reported as decided")
	}
	if got := decided["a-rej"]; got != "refused-in-budget-terms" {
		t.Errorf("decided[refused] = %q, want the vocabulary's translation", got)
	}
	if got := decided["a-odd"]; got != "refused-in-budget-terms" {
		t.Errorf("decided[unknown status] = %q, want the vocabulary's answer for it, not the store's guess", got)
	}
}

// TestBudgetRepoDecidedWithoutAVocabularyReportsNothing: unwired, the store
// cannot tell which statuses are decided and says so by reporting none,
// rather than reading the table with assumptions. The evaluator then keeps
// every pending block pending — the honest state for "I cannot read the
// inbox" — and the alert-action budgets on the same pass still run.
func TestBudgetRepoDecidedWithoutAVocabularyReportsNothing(t *testing.T) {
	db, _ := newUsageDB(t)
	if err := db.AutoMigrate(&approvalmodel.Approval{}); err != nil {
		t.Fatalf("approvals migrate: %v", err)
	}
	repo := NewBudgetRepo(db)
	if err := db.Exec("INSERT INTO approvals (id, kind, status, title, payload_json) VALUES (?, ?, ?, ?, ?)", "a-rej", usagebudget.KindBlock, "rejected", "seed a-rej", "{}").Error; err != nil {
		t.Fatalf("seed approval: %v", err)
	}

	decided, err := repo.DecidedBlockApprovals(context.Background())
	if err != nil {
		t.Fatalf("DecidedBlockApprovals with no vocabulary: %v", err)
	}
	if len(decided) != 0 {
		t.Errorf("decided = %v with no vocabulary wired, want none: the store cannot read the inbox without being told what its statuses mean", decided)
	}
}

// TestNewBudgetServiceRefusesAnUnwiredVocabulary: the vocabulary is a
// required argument, not a setter. A forgotten one must not yield a
// working-looking budget service whose blocks never lift after a refusal.
func TestNewBudgetServiceRefusesAnUnwiredVocabulary(t *testing.T) {
	db, _ := newUsageDB(t)

	u, allow := NewBudgetService(db, nil, nil)
	if u != nil || allow != nil {
		t.Fatalf("NewBudgetService(db, nil, nil) = (%v, %v), want (nil, nil): an unreadable inbox must fail at first use, not silently never lift a block", u, allow != nil)
	}

	u, allow = NewBudgetService(db, approvalStatusVocabularyForTest{}, nil)
	if u == nil || allow == nil {
		t.Fatal("NewBudgetService with a vocabulary returned nil")
	}
}

// recordingVocabulary answers from its own made-up spellings, so a store
// that bypassed it and hard-coded the approval model's values would fail
// the test that uses it.
type recordingVocabulary struct{ pending map[string]bool }

func (v recordingVocabulary) IsPending(status string) bool { return v.pending[status] }

func (v recordingVocabulary) BudgetOutcomeOf(status string) string {
	return "refused-in-budget-terms"
}

// approvalStatusVocabularyForTest is any non-nil vocabulary; its answers
// are not exercised by the test that uses it.
type approvalStatusVocabularyForTest struct{}

func (approvalStatusVocabularyForTest) IsPending(string) bool           { return false }
func (approvalStatusVocabularyForTest) BudgetOutcomeOf(s string) string { return s }
