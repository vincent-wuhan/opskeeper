package usagebudget

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	alertmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/alert"
	approvalmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

func overAlert() *model.AIBudget {
	return &model.AIBudget{ScopeType: "user", ScopeID: "7", Period: "daily", Action: "alert", TokenLimit: i64(100), Enabled: true}
}

func overBlock() *model.AIBudget {
	return &model.AIBudget{ScopeType: "user", ScopeID: "7", Period: "daily", Action: "block", TokenLimit: i64(100), Enabled: true}
}

var overUsage = ScopeUsage{Tokens: 150}

// ---- alert (task 4.4) ----

func TestAlertAction_FiresAWarningIncident(t *testing.T) {
	u, _, _, al, pr := newEval(t, overAlert(), overUsage)
	r := eval(t, u)[0]
	if !r.Alerted || r.Skipped != "" {
		t.Fatalf("alerted = %v skipped = %q, want fired", r.Alerted, r.Skipped)
	}
	if len(pr.proposals) != 0 {
		t.Fatal("an alert-action budget produced a proposal")
	}
	if len(al.firings) != 1 {
		t.Fatalf("firings = %d, want 1", len(al.firings))
	}
	in := al.firings[0]
	start, _ := PeriodStart("daily", evalNow)
	wantKey := "ai_budget_exceeded:1:" + start.Format(time.RFC3339)
	if in.DedupeKey != wantKey {
		t.Errorf("dedupe key = %q, want %q", in.DedupeKey, wantKey)
	}
	if AlertDedupeKey(1, start) != wantKey {
		t.Error("AlertDedupeKey disagrees with the firing")
	}
	if in.Severity != "warning" {
		t.Errorf("severity = %q, want warning", in.Severity)
	}
	if in.SourceType != alertmodel.RuleSourceBuiltin {
		t.Errorf("source type = %q, want %q", in.SourceType, alertmodel.RuleSourceBuiltin)
	}
	if in.Rule != "ai_budget_exceeded" || in.ScopeType == "" || in.Title == "" {
		t.Errorf("firing is not recordable: %+v", in)
	}
	if in.Labels["scope_id"] != "7" || in.Labels["period"] != "daily" || in.Labels["budget_id"] != "1" {
		t.Errorf("labels = %v", in.Labels)
	}
}

// The dedupe key is what makes repeated evaluation idempotent: the same
// window produces the SAME key, so alert.RecordFiring bumps the one
// incident. A new window gets a new key, so a still-over budget alerts
// again next period. The bump itself is alert.RecordFiring's behaviour
// and is exercised against the real usecase in alert_dedupe_test.go.
func TestAlertAction_DedupeKeyPerWindow(t *testing.T) {
	u, _, _, al, _ := newEval(t, overAlert(), overUsage)
	eval(t, u)
	eval(t, u) // same window, a later tick
	eval(t, u)
	if len(al.firings) != 3 {
		t.Fatalf("firings = %d, want 3 (one per evaluation)", len(al.firings))
	}
	k0 := al.firings[0].DedupeKey
	for i, f := range al.firings {
		if f.DedupeKey != k0 {
			t.Errorf("firing %d has a different key inside one window", i)
		}
	}
	// Two different budgets in one window must not share an incident.
	if AlertDedupeKey(1, evalNow) == AlertDedupeKey(2, evalNow) {
		t.Error("two budgets share a dedupe key")
	}
	// The same budget in the next window must not share it either.
	if AlertDedupeKey(1, evalNow) == AlertDedupeKey(1, evalNow.Add(24*time.Hour)) {
		t.Error("two windows share a dedupe key")
	}
}

func TestAlertAction_NotWiredSkipsAndReports(t *testing.T) {
	repo := &fakeRepo{}
	repo.Create(context.Background(), overAlert())
	u := NewUsecase(repo, &fakeLedger{usage: overUsage}, nil)
	res, err := u.EvaluateAll(context.Background(), evalNow)
	if err != nil {
		t.Fatalf("an unwired alert loop must not fail the evaluation: %v", err)
	}
	if len(res) != 1 || !res[0].Over || res[0].Alerted || res[0].Skipped == "" {
		t.Fatalf("res = %+v, want over + not alerted + a skip reason", res)
	}
}

// ---- block (task 4.5) ----

func TestBlockAction_ProposesOncePerWindow(t *testing.T) {
	u, repo, _, al, pr := newEval(t, overBlock(), overUsage)
	r := eval(t, u)[0]
	if !r.Proposed || len(pr.proposals) != 1 {
		t.Fatalf("proposed = %v, proposals = %d, want one", r.Proposed, len(pr.proposals))
	}
	if len(al.firings) != 0 {
		t.Error("a block-action budget fired an alert incident")
	}
	in := pr.proposals[0]
	start, end := PeriodStart("daily", evalNow)

	// What the request carries. The Kind / Source / RiskClass /
	// BlastRadius a budget block declares are applied by the
	// composition-root adapter (cmd/opskeeper), not by this package —
	// aiops does not import approval (decision 284) — and they are
	// asserted where they are set. Here the names of those declarations
	// are pinned so the adapter cannot be wired to a value that drifted.
	if KindBlock != "ai_budget_block" {
		t.Errorf("KindBlock = %q, want ai_budget_block", KindBlock)
	}
	if SourceSystem != "system" || BlastRadiusTenantWide != "tenant_wide" {
		t.Errorf("block declares source %q / blast radius %q; the adapter applies these verbatim",
			SourceSystem, BlastRadiusTenantWide)
	}
	if in.ScopeID != "7" {
		t.Errorf("scope id = %q, want the scope id — the escalation looks its label up by this", in.ScopeID)
	}
	// Payload is a concrete BlockPayload on the request, so a wrong type
	// is a compile error rather than a runtime one.
	p := in.Payload
	if p.BudgetID != 1 || !p.WindowStart.Equal(start) || !p.WindowEnd.Equal(end) || p.Tokens != 150 {
		t.Errorf("payload = %+v", p)
	}
	if in.Title == "" || !strings.Contains(in.Summary, "7") {
		t.Errorf("title/summary do not name the scope: %q / %q", in.Title, in.Summary)
	}

	// A pending proposal is not re-asked on the next tick.
	for i := 0; i < 3; i++ {
		if r := eval(t, u)[0]; r.Proposed {
			t.Fatalf("tick %d proposed again", i+2)
		}
	}
	if len(pr.proposals) != 1 {
		t.Fatalf("proposals = %d, want 1", len(pr.proposals))
	}
	row := repo.row(1)
	if row.BlockState != model.BudgetBlockPending || row.BlockApprovalID == "" {
		t.Errorf("row state = %q / %q, want pending with the approval id", row.BlockState, row.BlockApprovalID)
	}
}

func TestBlockAction_NewWindowAsksAgain(t *testing.T) {
	u, repo, _, _, pr := newEval(t, overBlock(), overUsage)
	eval(t, u)
	next := evalNow.Add(24 * time.Hour)
	u.EvaluateAll(context.Background(), next)
	if len(pr.proposals) != 2 {
		t.Fatalf("proposals = %d, want 2 (one per window)", len(pr.proposals))
	}
	start, _ := PeriodStart("daily", next)
	if p := pr.proposals[1].Payload; !p.WindowStart.Equal(start) {
		t.Errorf("second proposal is for %s, want %s", p.WindowStart, start)
	}
	if repo.row(1).BlockState != model.BudgetBlockPending {
		t.Errorf("state = %q, want pending", repo.row(1).BlockState)
	}
}

// An approval that a human REFUSED is not re-asked while its window lasts.
func TestBlockAction_RejectedIsNotReAsked(t *testing.T) {
	u, repo, _, _, pr := newEval(t, overBlock(), overUsage)
	eval(t, u)
	apr := repo.row(1).BlockApprovalID
	repo.decided = map[string]string{apr: approvalmodel.StatusRejected}
	for i := 0; i < 3; i++ {
		u.EvaluateAll(context.Background(), evalNow)
	}
	if len(pr.proposals) != 1 {
		t.Fatalf("proposals = %d, want 1 (a refusal is final for the window)", len(pr.proposals))
	}
	if repo.row(1).BlockState != model.BudgetBlockRejected {
		t.Errorf("state = %q, want rejected", repo.row(1).BlockState)
	}
	if ok, _ := u.Allow(context.Background(), "user", "7"); !ok {
		t.Error("a rejected block refuses the scope")
	}
}

func TestBlockAction_ProposeFailureReleasesTheClaim(t *testing.T) {
	u, repo, _, _, pr := newEval(t, overBlock(), overUsage)
	pr.err = errors.New("inbox down")
	res, err := u.EvaluateAll(context.Background(), evalNow)
	if err == nil || !res[0].Over {
		t.Fatalf("want the over result and the propose error, got %+v %v", res, err)
	}
	if repo.row(1).BlockState != "" {
		t.Fatalf("a failed proposal left the window claimed: %q", repo.row(1).BlockState)
	}
	pr.err = nil
	if r := eval(t, u)[0]; !r.Proposed {
		t.Fatal("the next evaluation did not retry")
	}
}

func TestBlockAction_NotWiredSkipsAndReports(t *testing.T) {
	repo := &fakeRepo{}
	repo.Create(context.Background(), overBlock())
	u := NewUsecase(repo, &fakeLedger{usage: overUsage}, nil)
	res, err := u.EvaluateAll(context.Background(), evalNow)
	if err != nil || len(res) != 1 || !res[0].Over || res[0].Proposed || res[0].Skipped == "" {
		t.Fatalf("res = %+v err = %v, want over + not proposed + a skip reason", res, err)
	}
	// Nothing was claimed, so wiring it later still proposes.
	pr := &fakeProposer{}
	u.SetProposer(pr)
	if r := eval(t, u)[0]; !r.Proposed || len(pr.proposals) != 1 {
		t.Fatalf("after wiring: proposed = %v", r.Proposed)
	}
}

// ---- Allow and the executor: the full lifecycle ----

// The real sequence D6 describes: over limit -> proposal -> human
// approves -> executor marks the row -> Allow refuses. Then the window
// rolls and the scope flows again without anyone un-blocking it.
func TestBlockLifecycle_ApproveThenAllowRefuses(t *testing.T) {
	u, repo, _, _, _ := newEval(t, overBlock(), overUsage)
	ctx := context.Background()

	if ok, reason := u.Allow(ctx, "user", "7"); !ok {
		t.Fatalf("before any proposal the scope must flow (reason %q)", reason)
	}
	eval(t, u)
	// PENDING is not a cut: D6 says whether to cut is the human's call.
	if ok, reason := u.Allow(ctx, "user", "7"); !ok {
		t.Fatalf("a pending proposal cut the scope before the human answered: %q", reason)
	}

	// The approval executor, as approval.Usecase would run it: over the
	// stored payload JSON, which names the window the human was asked
	// about (the period's start, not the evaluation instant).
	exec := u.BlockExecutor()
	start, _ := PeriodStart("daily", evalNow)
	payload := `{"budget_id":1,"scope_type":"user","scope_id":"7","period":"daily","window_start":"` +
		start.Format(time.RFC3339) + `","tokens":150}`
	result, err := exec(ctx, payload)
	if err != nil {
		t.Fatalf("executor: %v", err)
	}
	if !strings.Contains(result, `"block_state":"approved"`) || !strings.Contains(result, `"blocked":true`) {
		t.Errorf("executor result = %s", result)
	}

	ok, reason := u.Allow(ctx, "user", "7")
	if ok {
		t.Fatal("an approved block did not refuse the scope")
	}
	if !strings.Contains(reason, "user") || !strings.Contains(reason, "daily") {
		t.Errorf("reason does not name the budget: %q", reason)
	}
	// Another scope is untouched.
	if ok, reason := u.Allow(ctx, "user", "8"); !ok {
		t.Errorf("a different user was refused: %q", reason)
	}
	if ok, _ := u.Allow(ctx, "consumer", "7"); !ok {
		t.Error("the same id under another scope type was refused")
	}

	// Evaluation keeps reporting the row as approved-blocked.
	r := eval(t, u)[0]
	if r.ApprovalID == "" {
		t.Error("result does not carry the approval id")
	}

	// The window rolls: the block was for a window that has closed.
	u.EvaluateAll(ctx, evalNow.Add(24*time.Hour))
	if repo.row(1).BlockState == model.BudgetBlockApproved {
		t.Fatalf("a block outlived its window: %q", repo.row(1).BlockState)
	}
	// (The new window's proposal is pending again because usage is still
	// over; pending is not a cut.)
	if ok, _ := u.Allow(ctx, "user", "7"); !ok {
		t.Error("the scope is still cut in the new window")
	}
}

// A late approval - executed after its window ended - must not cut the
// NEXT window, which nobody was shown.
func TestBlockExecutor_LateApprovalDoesNotCutTheNextWindow(t *testing.T) {
	u, _, _, _, _ := newEval(t, overBlock(), overUsage)
	ctx := context.Background()
	eval(t, u)
	start, _ := PeriodStart("daily", evalNow)
	payload := `{"budget_id":1,"window_start":"` + start.Format(time.RFC3339) + `"}`
	u.EvaluateAll(ctx, evalNow.Add(24*time.Hour)) // the window rolled

	_, err := u.BlockExecutor()(ctx, payload)
	if !errors.Is(err, errs.ErrNotFound) {
		t.Fatalf("late approval err = %v, want ErrNotFound", err)
	}
	if ok, _ := u.Allow(ctx, "user", "7"); !ok {
		t.Error("a stale approval cut the new window")
	}
}

func TestBlockExecutor_BadPayload(t *testing.T) {
	u, _, _, _, _ := newEval(t, overBlock(), overUsage)
	if _, err := u.BlockExecutor()(context.Background(), `{not json`); !errors.Is(err, errs.ErrInvalid) {
		t.Errorf("bad payload err = %v, want ErrInvalid", err)
	}
	if _, err := u.BlockExecutor()(context.Background(), `{"budget_id":999,"window_start":"2026-12-10T00:00:00Z"}`); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("unknown budget err = %v, want ErrNotFound", err)
	}
}

func TestAllow_IgnoresDisabledAndOtherStates(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		state    string
		enabled  bool
		wantDeny bool
	}{
		{model.BudgetBlockApproved, true, true},
		{model.BudgetBlockApproved, false, false},
		{model.BudgetBlockPending, true, false},
		{model.BudgetBlockRejected, true, false},
		{model.BudgetBlockNone, true, false},
	} {
		repo := &fakeRepo{}
		repo.Create(ctx, overBlock())
		repo.row(1).BlockState = tc.state
		repo.row(1).Enabled = tc.enabled
		u := NewUsecase(repo, &fakeLedger{}, nil)
		ok, reason := u.Allow(ctx, "user", "7")
		if ok == tc.wantDeny {
			t.Errorf("state %q enabled %v: Allow = %v (%q), want deny = %v", tc.state, tc.enabled, ok, reason, tc.wantDeny)
		}
		// The same gate as a function value.
		okF, _ := u.AllowFunc()(ctx, "user", "7")
		if okF != ok {
			t.Errorf("AllowFunc disagrees with Allow")
		}
	}
	// An unrouted usecase is not a gate: Allow on a nil receiver answers
	// "no budget subsystem", it does not panic and does not refuse.
	var nilU *Usecase
	if ok, reason := nilU.Allow(ctx, "user", "7"); !ok || reason != "" {
		t.Errorf("nil usecase: Allow = %v %q, want true", ok, reason)
	}
}

// approval.Usecase.Reject runs no executor, so the evaluator learns a
// refusal by reading the inbox. An approved row whose executor has not
// run (not registered) is finished by the evaluator too.
func TestBlockAction_ReconcilesDecidedApprovals(t *testing.T) {
	start, _ := PeriodStart("daily", evalNow)
	for _, tc := range []struct {
		status string
		want   string
	}{
		{approvalmodel.StatusRejected, model.BudgetBlockRejected},
		{approvalmodel.StatusApproved, model.BudgetBlockApproved},
		// Executed: the executor already wrote approved; unchanged.
		{approvalmodel.StatusExecuted, model.BudgetBlockApproved},
		// Failed: the write never landed, so no cut. Same reading as the
		// agentkernel inbox gives a failed row.
		{approvalmodel.StatusFailed, model.BudgetBlockPending},
		// Still pending / unknown: untouched.
		{approvalmodel.StatusPending, model.BudgetBlockPending},
		{"", model.BudgetBlockPending},
	} {
		u, repo, _, _, _ := newEval(t, overBlock(), overUsage)
		ctx := context.Background()
		eval(t, u)
		if tc.status == approvalmodel.StatusExecuted {
			// The executor ran first, as it does in production.
			if _, err := u.BlockExecutor()(ctx, `{"budget_id":1,"window_start":"`+start.Format(time.RFC3339)+`"}`); err != nil {
				t.Fatal(err)
			}
		}
		repo.decided = map[string]string{repo.row(1).BlockApprovalID: tc.status}
		if _, err := u.EvaluateAll(ctx, evalNow); err != nil {
			t.Fatalf("%s: %v", tc.status, err)
		}
		if got := repo.row(1).BlockState; got != tc.want {
			t.Errorf("%s: state = %q, want %q", tc.status, got, tc.want)
		}
		ok, _ := u.Allow(ctx, "user", "7")
		if wantDeny := tc.want == model.BudgetBlockApproved; ok == wantDeny {
			t.Errorf("%s: Allow = %v, want deny = %v", tc.status, ok, wantDeny)
		}
	}
}
