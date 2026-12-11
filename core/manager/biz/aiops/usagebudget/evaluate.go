package usagebudget

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/notify"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/alert"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	alertmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/alert"
	approvalmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

// BlockPayload is the proposal payload a block-action budget carries. It
// names the budget row and the window, and nothing else: the executor's
// whole job is to write "approved" against that (row, window) pair.
type BlockPayload struct {
	BudgetID     uint64    `json:"budget_id"`
	ScopeType    string    `json:"scope_type"`
	ScopeID      string    `json:"scope_id"`
	Period       string    `json:"period"`
	WindowStart  time.Time `json:"window_start"`
	WindowEnd    time.Time `json:"window_end"`
	Tokens       int64     `json:"tokens"`
	TokenLimit   *int64    `json:"token_limit,omitempty"`
	CostUSD      *float64  `json:"cost_usd,omitempty"`
	CostLimitUSD *float64  `json:"cost_limit_usd,omitempty"`
}

// Result is one budget's evaluation. One per enabled budget, in id order.
type Result struct {
	BudgetID   uint64
	ScopeType  string
	ScopeID    string
	Period     string
	Action     string
	WindowEnd  time.Time
	OverToken  bool
	OverCost   bool
	Over       bool
	Tokens     int64
	TokenLimit *int64
	// CostUSD is nil when no ledger row in the window carried any cost.
	CostUSD      *float64
	CostLimitUSD *float64
	// Alerted: an over-limit alert budget whose incident was recorded.
	Alerted bool
	// Proposed: an over-limit block budget whose proposal was queued.
	Proposed bool
	// ApprovalID is the proposal governing this window, when one exists.
	ApprovalID string
	// Skipped names a reason the action was not taken (collaborator not
	// wired). Empty when there was nothing to do or it was done.
	Skipped string
}

// AllowFunc is the gate the composition root calls before an AI call.
// It is the only enforcement surface this package has (D6: no interceptor).
type AllowFunc func(ctx context.Context, scopeType, scopeID string) (bool, string)

// EvaluateAll evaluates every enabled budget against the ledger at now
// and performs each over-limit row's action. It is a pure entry point
// for a cron scheduler: no goroutine, no ticker, no state between calls.
//
// One budget failing does not stop the others — the error carries every
// failure with errors.Join, and the results that did complete are
// returned with it.
//
// Evaluation is per row and in id order. Two rows may cover the same
// scope (e.g. a daily alert and a monthly block): each is judged on its
// own window, so a monthly block can be pending while the daily alert
// fires and resolves repeatedly.
func (u *Usecase) EvaluateAll(ctx context.Context, now time.Time) ([]Result, error) {
	if u == nil || u.repo == nil || u.ledger == nil {
		return nil, errs.ErrNotWiredYet
	}
	now = now.UTC()
	budgets, err := u.repo.ListEnabled(ctx)
	if err != nil {
		return nil, err
	}
	// A human may have refused a cut since the last pass. Approval's
	// Reject runs no executor, so this is where a refusal is learned.
	decided, err := u.repo.DecidedBlockApprovals(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Result, 0, len(budgets))
	var errs_ error
	for _, b := range budgets {
		res, err := u.evaluateOne(ctx, b, now, decided)
		if res != nil {
			out = append(out, *res)
		}
		if err != nil {
			errs_ = errors.Join(errs_, fmt.Errorf("budget %d: %w", b.ID, err))
			if u.log != nil {
				u.log.Warn("ai budget evaluation failed",
					slog.Uint64("budget_id", b.ID), slog.Any("err", err))
			}
		}
	}
	return out, errs_
}

// evaluateOne judges one row. The Result is returned even on error — a
// caller is owed the numbers that were read before the action failed.
func (u *Usecase) evaluateOne(ctx context.Context, b *model.AIBudget, now time.Time, decided map[string]string) (*Result, error) {
	start, end := PeriodStart(b.Period, now)
	if start.IsZero() {
		return nil, fmt.Errorf("%w: undeclared period %q", errs.ErrInvalid, b.Period)
	}

	// A new window ends the previous window's story. The block state and
	// the alert marker are both for a window that has closed: carried
	// forward, a block would keep a scope cut that nobody was asked about
	// for THIS window, and the marker would claim an alert fired here
	// that has not. They are cleared, not rolled onto the new start.
	if (b.BlockWindowStart != nil && !b.BlockWindowStart.Equal(start)) ||
		(b.AlertedWindowStart != nil && !b.AlertedWindowStart.Equal(start)) {
		if err := u.repo.ResetState(ctx, b.ID); err != nil {
			return nil, err
		}
		b.BlockWindowStart, b.BlockState, b.BlockApprovalID = nil, model.BudgetBlockNone, ""
		b.Blocked, b.AlertedWindowStart = false, nil
	}

	// Reconcile a pending proposal against the inbox before judging:
	// the window has not rolled, but a human may have answered.
	if b.BlockState == model.BudgetBlockPending && b.BlockApprovalID != "" {
		switch decided[b.BlockApprovalID] {
		case approvalmodel.StatusRejected:
			// A human refused the cut. Final for this window.
			if err := u.repo.SetBlockState(ctx, b.ID, start, model.BudgetBlockRejected); err != nil {
				return nil, err
			}
			b.BlockState = model.BudgetBlockRejected
		case approvalmodel.StatusExecuted:
			// Approved and the executor ran: the executor already wrote
			// "approved". Nothing to do; fall through with the state as is.
		case approvalmodel.StatusApproved:
			// Approved while no executor is registered for the kind, so the
			// row was decided and never run. The human's answer stands on
			// its own; the block is put in force here rather than left as
			// a "yes" that cut nothing.
			if err := u.repo.SetBlockState(ctx, b.ID, start, model.BudgetBlockApproved); err != nil {
				return nil, err
			}
			b.BlockState = model.BudgetBlockApproved
		case approvalmodel.StatusFailed:
			// Approved, and the executor errored — the write did not land.
			// Treated as NOT in force, the same way the agentkernel inbox
			// reads a failed row (ApprovalDenied, cmd/opskeeper/
			// agentkernel_approval_inbox.go): an outcome that did not
			// happen is not enforced as though it had. The row stays
			// pending so the next evaluation reports it honestly; the
			// failed result is on the approval for the operator.
		}
		b.Blocked = b.BlockState == model.BudgetBlockApproved
	}
	usage, err := u.ledger.ScopeUsage(ctx, b.ScopeType, b.ScopeID, start, end)
	if err != nil {
		return nil, err
	}

	res := &Result{
		BudgetID: b.ID, ScopeType: b.ScopeType, ScopeID: b.ScopeID,
		Period: b.Period, Action: b.Action, WindowEnd: end,
		Tokens: usage.Tokens, TokenLimit: b.TokenLimit, CostLimitUSD: b.CostLimitUSD,
		ApprovalID: b.BlockApprovalID,
	}

	// Over is STRICTLY greater. A limit is the amount that may be spent,
	// so spending exactly the limit is inside the budget.
	if b.TokenLimit != nil {
		res.OverToken = usage.Tokens > *b.TokenLimit
	}
	if b.CostLimitUSD != nil {
		if usage.CostKnown {
			c := usage.CostUSD
			res.CostUSD = &c
		}
		// No cost at all in the window is no evidence of overspend.
		res.OverCost = usage.CostKnown && usage.CostUSD > *b.CostLimitUSD
	}
	res.Over = res.OverToken || res.OverCost
	if !res.Over {
		return res, nil
	}

	switch b.Action {
	case model.BudgetActionAlert:
		res.Alerted, res.Skipped, err = u.fireAlert(ctx, b, start, now, res)
	case model.BudgetActionBlock:
		res.Proposed, res.Skipped, err = u.proposeBlock(ctx, b, start, end, res)
	}
	return res, err
}

// AlertDedupeKey is the dedupe key of a budget alert incident:
// rule : budget id : window start (RFC3339). Budget id makes budgets
// apart, the window start makes windows apart — so every evaluation of
// one budget in one window lands on the same incident (RecordFiring
// bumps it rather than opening a second), and the next window opens a
// new one.
func AlertDedupeKey(budgetID uint64, windowStart time.Time) string {
	return fmt.Sprintf("%s:%d:%s", AlertRule, budgetID, windowStart.UTC().Format(time.RFC3339))
}

// fireAlert records one warning incident. Dedupe is alert.RecordFiring's:
// the same key finds the existing incident and bumps it, so a repeated
// evaluation in the same window does not open a second incident. If an
// operator resolved it, RecordFiring REOPENS it (IsReopen) — that is the
// existing loop's behaviour for a still-true condition and is left as is;
// AlertedWindowStart is only the API reader's "fired this window" flag.
//
// The third return is non-empty when no alert recorder is wired.
func (u *Usecase) fireAlert(ctx context.Context, b *model.AIBudget, start time.Time, now time.Time, res *Result) (bool, string, error) {
	if u.alerts == nil {
		return false, "alert_loop_not_wired", nil
	}
	desc := fmt.Sprintf("Budget %q (%s/%s, %s): tokens %d", b.Name, b.ScopeType, b.ScopeID, b.Period, res.Tokens)
	if res.TokenLimit != nil {
		desc += fmt.Sprintf(" / limit %d", *res.TokenLimit)
	}
	if res.CostUSD != nil && res.CostLimitUSD != nil {
		desc += fmt.Sprintf("; cost %.4f USD / limit %.4f USD", *res.CostUSD, *res.CostLimitUSD)
	}
	_, err := u.alerts.RecordFiring(ctx, alert.FiringInput{
		ScopeType:   alertmodel.RuleScopeGlobal,
		Scope:       "ai_budget",
		Rule:        AlertRule,
		RuleName:    "AI budget exceeded",
		Severity:    string(notify.SeverityWarning),
		OccurredAt:  now,
		DedupeKey:   AlertDedupeKey(b.ID, start),
		SourceType:  alertmodel.RuleSourceBuiltin,
		Title:       "AI budget exceeded",
		Summary:     fmt.Sprintf("budget %q over its %s limit: tokens %d", b.Name, b.Period, res.Tokens),
		Description: desc,
		Labels: map[string]string{
			"budget_id": fmt.Sprint(b.ID), "scope_type": b.ScopeType, "scope_id": b.ScopeID,
			"period": b.Period, "window_start": start.UTC().Format(time.RFC3339),
		},
		Annotations: map[string]string{"over_token": fmt.Sprint(res.OverToken), "over_cost": fmt.Sprint(res.OverCost)},
		RunbookURL:  AlertRunbook,
	})
	if err != nil {
		return false, "", err
	}
	if err := u.repo.MarkAlerted(ctx, b.ID, start); err != nil {
		return true, "", err
	}
	return true, "", nil
}

// proposeBlock queues one approval per budget per window. OpenProposal
// is the claim: it wins once per window, so a proposal still pending, or
// one a human already rejected, is not re-asked on every tick.
//
// If Propose fails after the claim, the claim is released so the next
// evaluation retries.
func (u *Usecase) proposeBlock(ctx context.Context, b *model.AIBudget, start, end time.Time, res *Result) (bool, string, error) {
	if u.approve == nil {
		return false, "approver_not_wired", nil
	}
	won, err := u.repo.OpenProposal(ctx, b.ID, start)
	if err != nil {
		return false, "", err
	}
	if !won {
		return false, "", nil
	}
	// What a budget block IS — its Kind, Source, RiskClass and BlastRadius
	// — stays this package's vocabulary (the consts above) and is applied by
	// the composition-root adapter. Only what THIS proposal says travels
	// here: the card text, the window payload, and the scope it reaches.
	a, err := u.approve.Propose(ctx, ProposalRequest{
		Title: fmt.Sprintf("Cut AI spend for %s/%s (%s)", b.ScopeType, b.ScopeID, b.Period),
		// The scope, not the row's name: the name is optional and a
		// human decision should not turn on whether an admin typed one.
		Summary: fmt.Sprintf("Budget #%d (%s %s) for %s/%s is over its limit. If approved, every AI call in this scope is refused until %s.",
			b.ID, b.Period, b.Action, b.ScopeType, b.ScopeID, end.UTC().Format(time.RFC3339)),
		Payload: BlockPayload{
			BudgetID: b.ID, ScopeType: b.ScopeType, ScopeID: b.ScopeID, Period: b.Period,
			WindowStart: start, WindowEnd: end, Tokens: res.Tokens,
			TokenLimit: res.TokenLimit, CostUSD: res.CostUSD, CostLimitUSD: res.CostLimitUSD,
		},
		ScopeID: b.ScopeID,
	})
	if err != nil {
		if relErr := u.repo.ResetState(ctx, b.ID); relErr != nil {
			err = errors.Join(err, relErr)
		}
		return false, "", err
	}
	if err := u.repo.SetProposalID(ctx, b.ID, start, a.ID); err != nil {
		return true, "", err
	}
	res.ApprovalID = a.ID
	return true, "", nil
}

// Allow refuses a scope while any of its enabled block budgets is in the
// approved state. It is a query-time check and nothing more: where it is
// called is the composition root's decision.
//
// Allow never fails open on a store error — a scope whose budgets cannot
// be read is refused, with the error in the reason. A control that cannot
// tell whether a block is in force must not answer "go ahead".
func (u *Usecase) Allow(ctx context.Context, scopeType, scopeID string) (bool, string) {
	if u == nil || u.repo == nil {
		return true, ""
	}
	rows, err := u.repo.ListAffecting(ctx, scopeType, scopeID)
	if err != nil {
		return false, fmt.Sprintf("ai budget check failed for %s/%s: %v", scopeType, scopeID, err)
	}
	for _, b := range rows {
		if b.BlockState == model.BudgetBlockApproved && b.Enabled {
			return false, fmt.Sprintf("AI budget %q (%s %s) is over its limit and an approved block is in force until %s",
				b.Name, b.ScopeType, b.Period, windowEndText(b))
		}
	}
	return true, ""
}

// Allow returns the gate as a function value, for a caller that wants to
// hold it rather than the usecase.
func (u *Usecase) AllowFunc() AllowFunc { return u.Allow }

// Measurement is what a budget has consumed in its current window, with
// nothing decided about it. It is the read-only half of evaluateOne:
// the numbers a console shows next to a budget, and no more.
type Measurement struct {
	BudgetID uint64
	// Tokens is the window's token total. Always known: a window with no
	// ledger rows is a true zero.
	Tokens int64
	// CostUSD is the window's cost. Meaningful only when CostKnown.
	CostUSD float64
	// CostKnown is false when no ledger row in the window carried any
	// cost. It keeps "nothing priced this" from rendering as "spent 0".
	CostKnown bool
	// WindowStart and WindowEnd bound the window the numbers describe,
	// so a console can label the figure instead of implying it is all-time.
	WindowStart time.Time
	WindowEnd   time.Time
}

// Measure reports each budget's usage in the window containing now. It
// takes no action: no alert is fired, no proposal is opened, no state is
// reset — a page refresh must not be able to notify anybody.
//
// It deliberately recomputes through the same two calls evaluateOne uses
// (PeriodStart, then Ledger.ScopeUsage) rather than sharing a cached
// figure, so the number an operator sees and the number that trips the
// alert cannot drift apart. A budget whose period is not declared is
// reported with zero-valued bounds rather than skipped: a row that
// silently vanished from its own budget page is harder to notice than a
// visibly empty one.
//
// One budget failing to read does not hide the others; the error is
// returned alongside whatever was measured.
func (u *Usecase) Measure(ctx context.Context, now time.Time) ([]Measurement, error) {
	if u == nil || u.repo == nil || u.ledger == nil {
		return nil, nil
	}
	// UTC for the same reason EvaluateAll does it: PeriodStart cuts on UTC
	// boundaries, and a local-clock `now` would place the same instant in
	// a different window depending on where the caller runs.
	now = now.UTC()
	// Every row, disabled ones included: a console lists what exists, and
	// a disabled budget still shows what it would have counted.
	budgets, err := u.repo.ListByFilter(ctx, "", "", "")
	if err != nil {
		return nil, err
	}
	out := make([]Measurement, 0, len(budgets))
	var errs error
	for _, b := range budgets {
		if b == nil {
			continue
		}
		m := Measurement{BudgetID: b.ID}
		start, end := PeriodStart(b.Period, now)
		if start.IsZero() {
			out = append(out, m)
			continue
		}
		usage, err := u.ledger.ScopeUsage(ctx, b.ScopeType, b.ScopeID, start, end)
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("budget %d (%s %s %s): %w", b.ID, b.ScopeType, b.ScopeID, b.Period, err))
			// Report the window even when the figure is missing, so the row
			// is present and visibly unmeasured rather than absent.
			m.WindowStart, m.WindowEnd = start, end
			out = append(out, m)
			continue
		}
		m.Tokens, m.CostUSD, m.CostKnown = usage.Tokens, usage.CostUSD, usage.CostKnown
		m.WindowStart, m.WindowEnd = start, end
		out = append(out, m)
	}
	return out, errs
}

// BlockExecutor is the approval.Usecase executor for KindBlock. On
// approve it marks the budget's current window as approved-blocked.
//
// The window guard matters: the payload names the window the human was
// asked about, and SetBlockState matches on it. An approval executed
// after that window ended changes nothing and the executor returns
// ErrNotFound — a late "yes" must not cut the NEXT window, which nobody
// was shown.
func (u *Usecase) BlockExecutor() func(ctx context.Context, payloadJSON string) (resultJSON string, err error) {
	return func(ctx context.Context, payloadJSON string) (string, error) {
		var p BlockPayload
		if err := json.Unmarshal([]byte(payloadJSON), &p); err != nil {
			return "", fmt.Errorf("%w: ai_budget_block payload: %v", errs.ErrInvalid, err)
		}
		if err := u.repo.SetBlockState(ctx, p.BudgetID, p.WindowStart, model.BudgetBlockApproved); err != nil {
			return "", err
		}
		b, err := u.repo.Get(ctx, p.BudgetID)
		if err != nil {
			return "", err
		}
		b.Blocked = true
		out, _ := json.Marshal(b)
		return string(out), nil
	}
}
