package usagebudget

import (
	"context"
	"errors"
	"testing"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// These tests pin Measure to what it exists for: the numbers a console
// shows beside a budget, produced without deciding anything.
//
// The read-only property is the one worth a test. Measure recomputes from
// the same two calls the evaluator uses, so the tempting implementation is
// to call the evaluator and read its Result — and that implementation
// fires alerts and opens proposals on every page refresh. The first test
// here is over a budget that IS over its limit, with both collaborators
// wired, precisely so that shortcut cannot be taken without turning it
// red.

// anOverBudgetBlock is a block budget whose usage is over the limit, so
// any evaluation pass would open a proposal for it.
func anOverBudgetBlock(id string) *model.AIBudget {
	return &model.AIBudget{
		ScopeType: "user", ScopeID: "7", Period: "daily",
		Action: model.BudgetActionBlock, TokenLimit: i64(100), Enabled: true,
	}
}

func TestMeasureTakesNoActionEvenWhenOverTheLimit(t *testing.T) {
	u, repo, _, alerts, proposer := newEval(t, anOverBudgetBlock("b"), ScopeUsage{Tokens: 500, CostKnown: true, CostUSD: 3})

	before := *repo.row(1) // copy: the fake hands out pointers to its rows
	ms, err := u.Measure(context.Background(), evalNow)
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}

	if len(proposer.proposals) != 0 {
		t.Fatalf("Measure opened %d proposal(s); a page refresh must not be able to ask a human to cut a scope", len(proposer.proposals))
	}
	if len(alerts.firings) != 0 {
		t.Fatalf("Measure fired %d alert(s); a page refresh must not be able to notify anybody", len(alerts.firings))
	}
	if repo.resets != 0 {
		t.Fatalf("Measure reset budget state %d time(s); it reports the window, it does not roll it", repo.resets)
	}
	if len(repo.marks) != 0 {
		t.Fatalf("Measure marked %d alert window(s)", len(repo.marks))
	}
	after := repo.row(1)
	if after.BlockState != before.BlockState || after.Blocked != before.Blocked ||
		(after.BlockWindowStart == nil) != (before.BlockWindowStart == nil) ||
		(after.AlertedWindowStart == nil) != (before.AlertedWindowStart == nil) {
		t.Fatalf("Measure changed the row:\n before=%+v\n after=%+v", before, *after)
	}

	if len(ms) != 1 {
		t.Fatalf("measurements = %d, want 1", len(ms))
	}
	m := ms[0]
	if m.BudgetID != 1 {
		t.Errorf("budget id = %d, want 1", m.BudgetID)
	}
	if m.Tokens != 500 {
		t.Errorf("tokens = %d, want the ledger's 500", m.Tokens)
	}
	if !m.CostKnown || m.CostUSD != 3 {
		t.Errorf("cost = %v (known=%v), want 3 known", m.CostUSD, m.CostKnown)
	}
	// The window is reported so a console can label the figure. Daily
	// periods are UTC calendar days, so evalNow's window is that day.
	wantStart := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	wantEnd := wantStart.Add(24 * time.Hour)
	if !m.WindowStart.Equal(wantStart) || !m.WindowEnd.Equal(wantEnd) {
		t.Errorf("window = [%s, %s), want [%s, %s)", m.WindowStart, m.WindowEnd, wantStart, wantEnd)
	}
}

// TestMeasureAndEvaluateAgreeOnTheWindowAndTheFigure: the number an
// operator sees and the number that trips the action come from the same
// PeriodStart + ScopeUsage pair. If they ever diverge — a console showing
// 90% while the evaluator fires on 110% — the budget page is lying about
// the thing it exists to show.
func TestMeasureAndEvaluateAgreeOnTheWindowAndTheFigure(t *testing.T) {
	for _, period := range []string{model.BudgetPeriodDaily, model.BudgetPeriodWeekly, model.BudgetPeriodMonthly} {
		t.Run(period, func(t *testing.T) {
			row := &model.AIBudget{ScopeType: "task", ScopeID: "t-1", Period: period, Action: model.BudgetActionAlert, TokenLimit: i64(1000), Enabled: true}
			u, _, ledger, _, _ := newEval(t, row, ScopeUsage{Tokens: 4321, CostKnown: true, CostUSD: 0.42})

			// Measure alone, first, with a spy ledger that has no memory of
			// an evaluation: the window it computed must stand on its own.
			ms, err := u.Measure(context.Background(), evalNow)
			if err != nil {
				t.Fatalf("Measure: %v", err)
			}
			measureCall := ledger.calls[len(ledger.calls)-1]

			if _, err := u.EvaluateAll(context.Background(), evalNow); err != nil {
				t.Fatalf("EvaluateAll: %v", err)
			}
			evalCall := ledger.calls[len(ledger.calls)-1]

			if measureCall.from != evalCall.from || measureCall.to != evalCall.to {
				t.Fatalf("window differs between Measure and Evaluate: [%s,%s) vs [%s,%s)",
					measureCall.from, measureCall.to, evalCall.from, evalCall.to)
			}
			if measureCall.scopeType != evalCall.scopeType || measureCall.scopeID != evalCall.scopeID {
				t.Fatalf("scope differs between Measure and Evaluate: %s/%s vs %s/%s",
					measureCall.scopeType, measureCall.scopeID, evalCall.scopeType, evalCall.scopeID)
			}
			if ms[0].Tokens != 4321 {
				t.Errorf("Measure tokens = %d, want the ledger's 4321", ms[0].Tokens)
			}
		})
	}
}

// TestMeasureReportsCostUnknownSeparately: a window no row of which carried
// a cost is not a window that cost zero. The console renders the two
// differently, so the distinction has to survive Measure.
func TestMeasureReportsCostUnknownSeparately(t *testing.T) {
	// CostKnown false with CostUSD 0: the ledger's shape for "nothing
	// priced this window".
	u, _, _, _, _ := newEval(t,
		&model.AIBudget{ScopeType: "incident", ScopeID: "i-9", Period: "monthly", Action: model.BudgetActionAlert, CostLimitUSD: f64(5), Enabled: true},
		ScopeUsage{Tokens: 10, CostUSD: 0, CostKnown: false})

	ms, err := u.Measure(context.Background(), evalNow)
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if ms[0].CostKnown {
		t.Fatalf("CostKnown = true for a window with no cost data; the page would show USD 0 spent")
	}
	if ms[0].Tokens != 10 {
		t.Errorf("tokens = %d, want 10 — token usage is known even when cost is not", ms[0].Tokens)
	}
}

// TestMeasureIncludesDisabledBudgets: the console lists every row, so a
// disabled budget still needs its figure — unlike EvaluateAll, which
// only judges enabled ones.
func TestMeasureIncludesDisabledBudgets(t *testing.T) {
	u, _, _, _, _ := newEval(t,
		&model.AIBudget{ScopeType: "user", ScopeID: "1", Period: "daily", Action: model.BudgetActionAlert, TokenLimit: i64(1), Enabled: false},
		ScopeUsage{Tokens: 7})

	ms, err := u.Measure(context.Background(), evalNow)
	if err != nil {
		t.Fatalf("Measure: %v", err)
	}
	if len(ms) != 1 {
		t.Fatalf("measurements = %d, want 1: a disabled budget is still listed and still has usage", len(ms))
	}
	if ms[0].Tokens != 7 {
		t.Errorf("tokens = %d, want 7", ms[0].Tokens)
	}
}

// TestMeasureKeepsMeasuringPastOneFailure: one budget's ledger read
// failing must not blank the rest of the page. The failed one is present
// with its window and no figure, and the error is returned.
func TestMeasureKeepsMeasuringPastOneFailure(t *testing.T) {
	repo := &fakeRepo{}
	good := &model.AIBudget{ScopeType: "user", ScopeID: "1", Period: "daily", Action: model.BudgetActionAlert, TokenLimit: i64(10), Enabled: true}
	bad := &model.AIBudget{ScopeType: "user", ScopeID: "2", Period: "daily", Action: model.BudgetActionAlert, TokenLimit: i64(10), Enabled: true}
	for _, b := range []*model.AIBudget{good, bad} {
		if err := repo.Create(context.Background(), b); err != nil {
			t.Fatal(err)
		}
	}
	boom := errors.New("ledger unavailable")
	led := &countingFailingLedger{failFor: "2", err: boom}
	u := NewUsecase(repo, led, nil)

	ms, err := u.Measure(context.Background(), evalNow)
	if err == nil {
		t.Fatal("Measure returned no error although one budget's ledger read failed")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the ledger's own error", err)
	}
	if len(ms) != 2 {
		t.Fatalf("measurements = %d, want 2: the failed budget is reported unmeasured, not dropped", len(ms))
	}
	// Order follows the repo's. The first is good, the second failed.
	if ms[0].Tokens != 0 && ms[0].CostKnown {
		t.Errorf("first measurement = %+v, want the good budget's", ms[0])
	}
	if ms[1].WindowStart.IsZero() {
		t.Errorf("the failed budget reports no window; it should still say which window it could not measure")
	}
	if ms[1].CostKnown {
		t.Errorf("the failed budget reports CostKnown; a failed read is not a measured zero")
	}
}

// countingFailingLedger answers zero usage but fails for one scope id.
type countingFailingLedger struct {
	failFor string
	err     error
}

func (f *countingFailingLedger) ScopeUsage(_ context.Context, scopeType, scopeID string, from, to time.Time) (ScopeUsage, error) {
	if scopeID == f.failFor {
		return ScopeUsage{}, f.err
	}
	return ScopeUsage{Tokens: 0}, nil
}

// TestMeasureOnAnUnwiredUsecase: nil receiver, nil repo or nil ledger
// reads as "nothing to measure" rather than panicking, the same nil
// discipline as Allow.
func TestMeasureOnAnUnwiredUsecase(t *testing.T) {
	var absent *Usecase
	if ms, err := absent.Measure(context.Background(), evalNow); ms != nil || err != nil {
		t.Fatalf("nil receiver: (%v, %v), want (nil, nil)", ms, err)
	}
	if ms, err := (&Usecase{}).Measure(context.Background(), evalNow); ms != nil || err != nil {
		t.Fatalf("unwired usecase: (%v, %v), want (nil, nil)", ms, err)
	}
}

// TestMeasureReportsAnUndeclaredPeriodAsAnEmptyWindow: a row whose period
// is not one of the three declared values cannot be placed in a window.
// It is returned with zero bounds rather than skipped, so it is visibly
// unmeasured on its own page instead of silently missing.
func TestMeasureReportsAnUndeclaredPeriodAsAnEmptyWindow(t *testing.T) {
	// Bypass Validate by writing the row straight into the fake.
	repo := &fakeRepo{}
	if err := repo.Create(context.Background(), &model.AIBudget{ScopeType: "user", ScopeID: "5", Period: "fortnightly", Action: model.BudgetActionAlert, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	led := &fakeLedger{usage: ScopeUsage{Tokens: 999}}
	u := NewUsecase(repo, led, nil)

	ms, err := u.Measure(context.Background(), evalNow)
	if err != nil {
		t.Fatalf("Measure: %v (an undeclared period is reported, not an error)", err)
	}
	if len(ms) != 1 {
		t.Fatalf("measurements = %d, want 1", len(ms))
	}
	if !ms[0].WindowStart.IsZero() || !ms[0].WindowEnd.IsZero() {
		t.Errorf("window = [%s, %s), want zero-valued bounds for an undeclared period", ms[0].WindowStart, ms[0].WindowEnd)
	}
	if len(led.calls) != 0 {
		t.Errorf("the ledger was read %d time(s) for a budget that has no window", len(led.calls))
	}
}
