package usagebudget

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/alert"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/approval"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	approvalmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

// ---- fakes ----

type fakeRepo struct {
	rows     []*model.AIBudget
	nextID   uint64
	decided  map[string]string
	decidedN int

	resets int
	marks  []time.Time
	err    error
}

func (f *fakeRepo) cp(b *model.AIBudget) *model.AIBudget { c := *b; return &c }

func (f *fakeRepo) Create(_ context.Context, b *model.AIBudget) error {
	f.nextID++
	b.ID = f.nextID
	f.rows = append(f.rows, f.cp(b))
	return nil
}

func (f *fakeRepo) Get(_ context.Context, id uint64) (*model.AIBudget, error) {
	for _, r := range f.rows {
		if r.ID == id {
			return f.cp(r), nil
		}
	}
	return nil, errs.ErrNotFound
}

func (f *fakeRepo) ListByFilter(_ context.Context, scopeType, scopeID, period string) ([]*model.AIBudget, error) {
	var out []*model.AIBudget
	for _, r := range f.rows {
		if (scopeType == "" || r.ScopeType == scopeType) && (scopeID == "" || r.ScopeID == scopeID) && (period == "" || r.Period == period) {
			out = append(out, f.cp(r))
		}
	}
	return out, nil
}

func (f *fakeRepo) ListEnabled(_ context.Context) ([]*model.AIBudget, error) {
	var out []*model.AIBudget
	for _, r := range f.rows {
		if r.Enabled {
			out = append(out, f.cp(r))
		}
	}
	return out, nil
}

func (f *fakeRepo) ListAffecting(_ context.Context, scopeType, scopeID string) ([]*model.AIBudget, error) {
	var out []*model.AIBudget
	for _, r := range f.rows {
		if r.ScopeType == scopeType && r.ScopeID == scopeID && r.Enabled && r.BlockState != "" {
			out = append(out, f.cp(r))
		}
	}
	return out, nil
}

func (f *fakeRepo) Update(_ context.Context, id uint64, patch *model.AIBudget) error {
	for i, r := range f.rows {
		if r.ID == id {
			p := f.cp(patch)
			p.ID = id
			// state columns are not editable, as in the real store
			p.BlockState, p.BlockWindowStart, p.BlockApprovalID, p.AlertedWindowStart = r.BlockState, r.BlockWindowStart, r.BlockApprovalID, r.AlertedWindowStart
			f.rows[i] = p
			return nil
		}
	}
	return errs.ErrNotFound
}

func (f *fakeRepo) Delete(_ context.Context, id uint64) error {
	for i, r := range f.rows {
		if r.ID == id {
			f.rows = append(f.rows[:i], f.rows[i+1:]...)
			return nil
		}
	}
	return errs.ErrNotFound
}

func (f *fakeRepo) row(id uint64) *model.AIBudget {
	for _, r := range f.rows {
		if r.ID == id {
			return r
		}
	}
	return nil
}

func (f *fakeRepo) OpenProposal(_ context.Context, id uint64, windowStart time.Time) (bool, error) {
	r := f.row(id)
	if r == nil {
		return false, errs.ErrNotFound
	}
	if r.BlockWindowStart != nil && r.BlockWindowStart.Equal(windowStart) {
		return false, nil
	}
	r.BlockWindowStart, r.BlockState, r.BlockApprovalID = &windowStart, model.BudgetBlockPending, ""
	return true, nil
}

func (f *fakeRepo) SetProposalID(_ context.Context, id uint64, windowStart time.Time, approvalID string) error {
	return f.inWindow(id, windowStart, func(r *model.AIBudget) { r.BlockApprovalID = approvalID })
}

func (f *fakeRepo) SetBlockState(_ context.Context, id uint64, windowStart time.Time, state string) error {
	return f.inWindow(id, windowStart, func(r *model.AIBudget) {
		r.BlockState = state
		r.Blocked = state == model.BudgetBlockApproved
	})
}

func (f *fakeRepo) MarkAlerted(_ context.Context, id uint64, windowStart time.Time) error {
	f.marks = append(f.marks, windowStart)
	for _, r := range f.rows {
		if r.ID == id {
			w := windowStart
			r.AlertedWindowStart = &w
			return nil
		}
	}
	return errs.ErrNotFound
}

func (f *fakeRepo) ResetState(_ context.Context, id uint64) error {
	f.resets++
	for _, r := range f.rows {
		if r.ID == id {
			r.BlockWindowStart, r.BlockState, r.BlockApprovalID, r.AlertedWindowStart, r.Blocked = nil, "", "", nil, false
		}
	}
	return nil
}

func (f *fakeRepo) DecidedBlockApprovals(_ context.Context) (map[string]string, error) {
	f.decidedN++
	if f.err != nil {
		return nil, f.err
	}
	return f.decided, nil
}

func (f *fakeRepo) inWindow(id uint64, windowStart time.Time, fn func(*model.AIBudget)) error {
	r := f.row(id)
	if r == nil || r.BlockWindowStart == nil || !r.BlockWindowStart.Equal(windowStart) {
		return errs.ErrNotFound
	}
	fn(r)
	return nil
}

// fakeLedger answers per scope for one window.
type fakeLedger struct {
	usage ScopeUsage
	err   error
	calls []struct {
		scopeType, scopeID string
		from, to           time.Time
	}
}

func (f *fakeLedger) ScopeUsage(_ context.Context, scopeType, scopeID string, from, to time.Time) (ScopeUsage, error) {
	f.calls = append(f.calls, struct {
		scopeType, scopeID string
		from, to           time.Time
	}{scopeType, scopeID, from, to})
	return f.usage, f.err
}

type fakeAlerts struct {
	firings []alert.FiringInput
	err     error
}

func (f *fakeAlerts) RecordFiring(_ context.Context, in alert.FiringInput) (*alert.FiringResult, error) {
	f.firings = append(f.firings, in)
	return &alert.FiringResult{}, f.err
}

type fakeProposer struct {
	proposals []approval.ProposeInput
	err       error
}

func (f *fakeProposer) Propose(_ context.Context, in approval.ProposeInput) (*approvalmodel.Approval, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.proposals = append(f.proposals, in)
	return &approvalmodel.Approval{ID: "apr-" + in.Title[:3] + time.Now().Format("150405.000000000"), Status: approvalmodel.StatusPending}, nil
}

func i64(v int64) *int64        { return &v }
func f64(v float64) *float64    { return &v }
func tp(t time.Time) *time.Time { return &t }

var evalNow = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

func newEval(t *testing.T, b *model.AIBudget, usage ScopeUsage) (*Usecase, *fakeRepo, *fakeLedger, *fakeAlerts, *fakeProposer) {
	t.Helper()
	repo := &fakeRepo{}
	if err := repo.Create(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	led := &fakeLedger{usage: usage}
	u := NewUsecase(repo, led, nil)
	al := &fakeAlerts{}
	pr := &fakeProposer{}
	u.SetAlertRecorder(al)
	u.SetProposer(pr)
	return u, repo, led, al, pr
}

func eval(t *testing.T, u *Usecase) []Result {
	t.Helper()
	res, err := u.EvaluateAll(context.Background(), evalNow)
	if err != nil {
		t.Fatalf("EvaluateAll: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("results = %d, want 1", len(res))
	}
	return res
}

func TestEvaluateAll_Limits(t *testing.T) {
	alertRow := func(tok *int64, cost *float64) *model.AIBudget {
		return &model.AIBudget{ScopeType: "user", ScopeID: "3", Period: "daily", Action: "alert", TokenLimit: tok, CostLimitUSD: cost, Enabled: true}
	}
	cases := []struct {
		name      string
		budget    *model.AIBudget
		usage     ScopeUsage
		over      bool
		overToken bool
		overCost  bool
	}{
		{"under the limit", alertRow(i64(100), nil), ScopeUsage{Tokens: 99, CostKnown: false}, false, false, false},
		{"exactly equal to the limit is NOT over", alertRow(i64(100), nil), ScopeUsage{Tokens: 100}, false, false, false},
		{"one over the limit is over", alertRow(i64(100), nil), ScopeUsage{Tokens: 101}, true, true, false},
		{"no usage in the window", alertRow(i64(100), f64(5)), ScopeUsage{}, false, false, false},
		{"token over, cost under", alertRow(i64(100), f64(5)), ScopeUsage{Tokens: 200, CostUSD: 1, CostKnown: true}, true, true, false},
		{"token under, cost over", alertRow(i64(100), f64(5)), ScopeUsage{Tokens: 10, CostUSD: 6, CostKnown: true}, true, false, true},
		{"cost exactly equal is NOT over", alertRow(nil, f64(5)), ScopeUsage{Tokens: 10, CostUSD: 5, CostKnown: true}, false, false, false},
		{"cost limit with no cost in the ledger is not over", alertRow(nil, f64(5)), ScopeUsage{Tokens: 10}, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u, _, _, al, _ := newEval(t, c.budget, c.usage)
			r := eval(t, u)[0]
			if r.Over != c.over || r.OverToken != c.overToken || r.OverCost != c.overCost {
				t.Errorf("over/token/cost = %v/%v/%v, want %v/%v/%v", r.Over, r.OverToken, r.OverCost, c.over, c.overToken, c.overCost)
			}
			if r.Over != c.over {
				return
			}
			if !c.over && (len(al.firings) != 0) {
				t.Errorf("fired %d alerts for a budget inside its limit", len(al.firings))
			}
		})
	}
}

// The window handed to the ledger is PeriodStart's, and the scope is the
// row's, unmodified.
func TestEvaluateAll_QueriesTheCurrentWindow(t *testing.T) {
	b := &model.AIBudget{ScopeType: "consumer", ScopeID: "consumer-x", Period: "monthly", Action: "alert", TokenLimit: i64(1), Enabled: true}
	u, _, led, _, _ := newEval(t, b, ScopeUsage{Tokens: 5})
	eval(t, u)
	if len(led.calls) != 1 {
		t.Fatalf("ledger calls = %d, want 1", len(led.calls))
	}
	c := led.calls[0]
	if c.scopeType != "consumer" || c.scopeID != "consumer-x" {
		t.Errorf("scope = %s/%s", c.scopeType, c.scopeID)
	}
	wantStart, wantEnd := PeriodStart("monthly", evalNow)
	if !c.from.Equal(wantStart) || !c.to.Equal(wantEnd) {
		t.Errorf("window = [%s, %s), want [%s, %s)", c.from, c.to, wantStart, wantEnd)
	}
}

func TestEvaluateAll_DisabledAndEmpty(t *testing.T) {
	repo := &fakeRepo{}
	repo.Create(context.Background(), &model.AIBudget{ScopeType: "user", ScopeID: "1", Period: "daily", Action: "alert", TokenLimit: i64(1), Enabled: false})
	led := &fakeLedger{usage: ScopeUsage{Tokens: 999}}
	u := NewUsecase(repo, led, nil)
	res, err := u.EvaluateAll(context.Background(), evalNow)
	if err != nil || len(res) != 0 {
		t.Fatalf("disabled budget: res = %v err = %v, want none", res, err)
	}
	if len(led.calls) != 0 {
		t.Error("a disabled budget was read from the ledger")
	}
	res, err = u.EvaluateAll(context.Background(), evalNow)
	if err != nil || len(res) != 0 {
		t.Fatalf("no budgets: res = %v err = %v", res, err)
	}
}

// One budget's ledger failure does not stop the rest; the error names it.
func TestEvaluateAll_OneFailureDoesNotStopTheOthers(t *testing.T) {
	repo := &fakeRepo{}
	repo.Create(context.Background(), &model.AIBudget{ScopeType: "team", ScopeID: "t", Period: "daily", Action: "alert", TokenLimit: i64(1), Enabled: true})
	repo.Create(context.Background(), &model.AIBudget{ScopeType: "user", ScopeID: "2", Period: "daily", Action: "alert", TokenLimit: i64(1), Enabled: true})
	led := &fakeLedger{usage: ScopeUsage{Tokens: 9}}
	u := NewUsecase(repo, led, nil)
	al := &fakeAlerts{err: errors.New("incident store down")}
	u.SetAlertRecorder(al)
	res, err := u.EvaluateAll(context.Background(), evalNow)
	if err == nil {
		t.Fatal("want an error for the budget whose alert failed")
	}
	if len(res) != 2 {
		t.Fatalf("results = %d, want both budgets reported (got error %v)", len(res), err)
	}
	if !containsSub(err.Error(), "budget 1") {
		t.Errorf("error does not name the failing budget: %v", err)
	}
}

func containsSub(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestEvaluateAll_Unwired(t *testing.T) {
	var u *Usecase
	if _, err := u.EvaluateAll(context.Background(), evalNow); !errors.Is(err, errs.ErrNotWiredYet) {
		t.Errorf("nil usecase: err = %v, want ErrNotWiredYet", err)
	}
	if _, err := NewUsecase(nil, nil, nil).EvaluateAll(context.Background(), evalNow); !errors.Is(err, errs.ErrNotWiredYet) {
		t.Errorf("unwired usecase: err = %v, want ErrNotWiredYet", err)
	}
}
