package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"gorm.io/gorm"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagebudget"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// budget.go — gorm persistence for ai_budgets (ai-observability D6 /
// tasks 4.3-4.5). Dumb storage: validation lives in
// biz/aiops/usagebudget, never here. Satisfies both usagebudget.Repo and
// the server's BudgetService.

// ApprovalStatusVocabulary is how this store names the approval row's
// status values without importing model/approval.
//
// It is the read half of the composition-root adapter, next to
// cmd/opskeeper/budget_proposer.go (the write half). This file lives under
// data/aiops, and the domain gate names a file's domain by the segment
// after its layer directory — so THIS FILE IS IN THE aiops DOMAIN, and
// importing model/approval here is an aiops -> approval edge. That edge was
// removed on purpose (decision 284). An earlier version of this slice
// argued "data -> approval is a declared edge"; the gate's own -seams
// output showed the file filed under aiops, not data.
//
// So the store states what it needs — "is this row still pending" and
// "what is this status in the budget's vocabulary" — and the composition
// root answers with model/approval's values.
type ApprovalStatusVocabulary interface {
	// IsPending reports whether a row's status means "awaiting a human".
	IsPending(status string) bool
	// BudgetOutcomeOf translates a decided row's status into the budget
	// package's outcome vocabulary. An unrecognized status is returned
	// unchanged.
	BudgetOutcomeOf(status string) string
}

// BudgetRepo is the gorm-backed budget store. Concurrency-safe.
type BudgetRepo struct {
	db *gorm.DB
	// approvals is how the store reads the approvals table's status
	// column. Optional: nil, DecidedBlockApprovals reports no decided
	// approvals, which leaves every pending block pending — the evaluator
	// then logs it as still awaiting an answer, and the alert-action
	// budgets on the same pass still run.
	approvals ApprovalStatusVocabulary
}

// NewBudgetRepo builds the repo around an opened *gorm.DB.
func NewBudgetRepo(db *gorm.DB) *BudgetRepo { return &BudgetRepo{db: db} }

// SetApprovalStatusVocabulary wires how the store reads approval statuses.
// The composition root calls it with the model/approval-backed
// implementation; tests may leave it nil.
func (r *BudgetRepo) SetApprovalStatusVocabulary(v ApprovalStatusVocabulary) { r.approvals = v }

var (
	_ usagebudget.Repo = (*BudgetRepo)(nil)
)

// editableBudgetColumns are the fields the management API may write. The
// state columns (blocked, block_approval_id, block_window_start,
// alerted_window_start) are deliberately absent: they belong to the
// evaluator and the approval executor.
var editableBudgetColumns = []string{
	"scope_type", "scope_id", "period", "token_limit", "cost_limit_usd",
	"action", "name", "enabled",
}

// Create inserts a new budget row. A row with the same
// (scope, period, action) surfaces as ErrConflict from the unique index
// (see isDupKey for why the translation is done by hand).
func (r *BudgetRepo) Create(ctx context.Context, b *model.AIBudget) error {
	if b == nil {
		return fmt.Errorf("%w: nil budget", errs.ErrInvalid)
	}
	if err := r.db.WithContext(ctx).Create(b).Error; err != nil {
		if isDupKey(err) {
			return fmt.Errorf("%w: a budget with this scope/period/action already exists", errs.ErrConflict)
		}
		return err
	}
	return nil
}

// Get returns one row by id.
func (r *BudgetRepo) Get(ctx context.Context, id uint64) (*model.AIBudget, error) {
	var b model.AIBudget
	if err := r.db.WithContext(ctx).First(&b, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.ErrNotFound
		}
		return nil, err
	}
	return &b, nil
}

// ListByFilter returns rows narrowed to one scope type and/or id and/or
// period (empty = any), oldest first.
func (r *BudgetRepo) ListByFilter(ctx context.Context, scopeType, scopeID, period string) ([]*model.AIBudget, error) {
	var out []*model.AIBudget
	q := r.db.WithContext(ctx)
	if scopeType != "" {
		q = q.Where("scope_type = ?", scopeType)
	}
	if scopeID != "" {
		q = q.Where("scope_id = ?", scopeID)
	}
	if period != "" {
		q = q.Where("period = ?", period)
	}
	err := q.Order("id ASC").Find(&out).Error
	return out, err
}

// ListEnabled is the evaluator's read.
func (r *BudgetRepo) ListEnabled(ctx context.Context) ([]*model.AIBudget, error) {
	var out []*model.AIBudget
	err := r.db.WithContext(ctx).Where("enabled = ?", true).Order("id ASC").Find(&out).Error
	return out, err
}

// ListAffecting returns every enabled row with block state recorded that
// governs one scope: Allow's read. A scope is refused when any of its
// budgets is approved-blocked, so this must see every period.
func (r *BudgetRepo) ListAffecting(ctx context.Context, scopeType, scopeID string) ([]*model.AIBudget, error) {
	var out []*model.AIBudget
	err := r.db.WithContext(ctx).
		Where("scope_type = ? AND scope_id = ? AND enabled = ? AND block_state <> ''", scopeType, scopeID, true).
		Order("id ASC").Find(&out).Error
	return out, err
}

// Update replaces every editable column from patch by id, including
// clearing a limit back to NULL: the statement names the columns and uses
// the patch's pointer values, so a NULL in the patch is a NULL in the
// table. created_by and the state columns are not touched; the usecase
// resets those itself when an edit moves the row onto another scope.
func (r *BudgetRepo) Update(ctx context.Context, id uint64, patch *model.AIBudget) error {
	if patch == nil {
		return fmt.Errorf("%w: nil patch", errs.ErrInvalid)
	}
	res := r.db.WithContext(ctx).Model(&model.AIBudget{}).Where("id = ?", id).
		Select(editableBudgetColumns).Updates(patch)
	if res.Error != nil {
		if isDupKey(res.Error) {
			return fmt.Errorf("%w: a budget with this scope/period/action already exists", errs.ErrConflict)
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.ErrNotFound
	}
	return nil
}

// Delete removes one row.
func (r *BudgetRepo) Delete(ctx context.Context, id uint64) error {
	res := r.db.WithContext(ctx).Where("id = ?", id).Delete(&model.AIBudget{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.ErrNotFound
	}
	return nil
}

// OpenProposal claims the window for a block proposal: it records that
// windowStart is under proposal and reports whether THIS call won. A
// second claim on the same window is a no-op that reports false, which is
// what makes concurrent evaluations propose once, not once each.
func (r *BudgetRepo) OpenProposal(ctx context.Context, id uint64, windowStart time.Time) (bool, error) {
	res := r.db.WithContext(ctx).Model(&model.AIBudget{}).
		Where("id = ? AND (block_window_start IS NULL OR block_window_start <> ?)", id, windowStart).
		Updates(map[string]any{"block_window_start": windowStart, "block_state": model.BudgetBlockPending, "block_approval_id": ""})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// SetProposalID records which approval row carries the open proposal.
func (r *BudgetRepo) SetProposalID(ctx context.Context, id uint64, windowStart time.Time, approvalID string) error {
	return r.updateInWindow(ctx, id, windowStart, map[string]any{"block_approval_id": approvalID})
}

// SetBlockState writes the decision for one window. Guarded on the
// window, so an approval that is executed after its window has ended
// changes nothing and reports ErrNotFound — a late "yes" must not cut
// the NEXT window, which nobody was asked about.
func (r *BudgetRepo) SetBlockState(ctx context.Context, id uint64, windowStart time.Time, state string) error {
	return r.updateInWindow(ctx, id, windowStart, map[string]any{"block_state": state})
}

// MarkAlerted records the window an alert fired in. Keyed on the row
// only, NOT on block_window_start: an alert-action budget never opens a
// block proposal, so it has no block window to match against.
func (r *BudgetRepo) MarkAlerted(ctx context.Context, id uint64, windowStart time.Time) error {
	res := r.db.WithContext(ctx).Model(&model.AIBudget{}).Where("id = ?", id).
		Update("alerted_window_start", windowStart)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.ErrNotFound
	}
	return nil
}

// ResetState clears every state column: the evaluator does it when a new
// window begins, the usecase when an edit moves a row onto another scope.
func (r *BudgetRepo) ResetState(ctx context.Context, id uint64) error {
	res := r.db.WithContext(ctx).Model(&model.AIBudget{}).Where("id = ?", id).Updates(map[string]any{
		"block_window_start": nil, "block_state": "", "block_approval_id": "", "alerted_window_start": nil,
	})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.ErrNotFound
	}
	return nil
}

func (r *BudgetRepo) updateInWindow(ctx context.Context, id uint64, windowStart time.Time, fields map[string]any) error {
	res := r.db.WithContext(ctx).Model(&model.AIBudget{}).
		Where("id = ? AND block_window_start = ?", id, windowStart).Updates(fields)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.ErrNotFound
	}
	return nil
}

// DecidedBlockApprovals reads the approvals table for decided
// ai_budget_block rows. The join lives here and not in the usecase: the
// evaluator must learn that a human REJECTED a cut (so it stops asking
// and reports the state honestly), and approval.Usecase.Reject runs no
// executor — there is no hook to hang that on.
func (r *BudgetRepo) DecidedBlockApprovals(ctx context.Context) (map[string]string, error) {
	if r == nil || r.approvals == nil {
		// Unwired: the store cannot tell which statuses are decided, so it
		// claims none rather than guessing from a vocabulary it must not
		// name. Every pending block stays pending — see the field comment.
		return map[string]string{}, nil
	}
	// The status column is filtered and translated through the wired
	// vocabulary: this store does not know the approval model's spellings.
	var rows []struct {
		ID     string
		Status string
	}
	err := r.db.WithContext(ctx).Table("approvals").
		Select("id, status").Where("kind = ?", usagebudget.KindBlock).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		if r.approvals.IsPending(row.Status) {
			// Not an outcome: the human has not answered yet.
			continue
		}
		// An unrecognized status is kept as-is rather than dropped or
		// coerced — the evaluator then matches none of its cases and the
		// block stays pending, which is the honest report for an outcome
		// this build does not understand.
		out[row.ID] = r.approvals.BudgetOutcomeOf(row.Status)
	}
	return out, nil
}

// NewBudgetService is the wire-ready constructor for the composition
// root: the evaluator, its repo and the ledger read around one *gorm.DB,
// so main.go binds the whole budget slice with
//
//	budgetSvc, budgetAllow := store.NewBudgetService(db, approvalStatusVocabulary{}, log)
//	aiopsHandler.SetBudgetService(budgetSvc)
//	aiopsHandler.RegisterBudgets(protected)
//	approvalUC.RegisterExecutor(usagebudget.KindBlock, budgetSvc.BlockExecutor())
//
// and then the two collaborators D6 names are attached (setter
// injections because the composition root owns the wiring, the same
// reason approval.Usecase.OnPayloadChanged is a setter):
//
//	budgetSvc.SetAlertRecorder(alertUC)     // alert action -> alert loop
//	budgetSvc.SetProposer(newBudgetProposer(approvalUC)) // block action -> approval inbox
//
// approvals is how the budget store reads the approvals table's status
// column. It is a required parameter and not a setter: the repo is built
// in here, so a setter on it would be one the composition root could
// forget to call — and a forgotten vocabulary does not fail loudly, it
// makes the store report no decided approvals, which turns "a human
// refused the cut, restore the scope" into a no-op that looks healthy.
// A nil vocabulary yields a nil usecase, so the omission is a nil
// pointer at the first use rather than a block that never lifts.
// approvalStatusVocabulary (cmd/opskeeper/budget_proposer.go) is the
// production implementation; see ApprovalStatusVocabulary for why the store
// cannot name model/approval itself.
//
// The alert side takes the usecase directly: *alert.Usecase satisfies
// AlertRecorder structurally, and aiops -> alert is a declared domain
// edge. The approval side must not do the same — aiops -> approval was
// removed on purpose (decision 284) — so it goes through the adapter at
// the composition root, which is where the Kind / Source / RiskClass a
// block declares are applied.
//
// The second return is the narrow gate the integrator calls before an AI
// call: usagebudget.AllowFunc (usagebudget.Usecase.Allow).
func NewBudgetService(db *gorm.DB, approvals ApprovalStatusVocabulary, log *slog.Logger) (*usagebudget.Usecase, usagebudget.AllowFunc) {
	if approvals == nil {
		return nil, nil
	}
	repo := NewBudgetRepo(db)
	repo.SetApprovalStatusVocabulary(approvals)
	u := usagebudget.NewUsecase(repo, NewUsageRecordRepo(db), log)
	return u, u.AllowFunc()
}

// BudgetLoop drives EvaluateAll on an interval until ctx is cancelled.
//
// usagebudget deliberately owns no goroutine (evaluate.go: "no goroutine,
// no ticker, no state between calls"), so the loop lives here beside the
// wire-ready constructor, in the shape of the alert evaluator and metric
// retention loops the composition root already starts. One pass per
// interval, each pass logging its own error and continuing: a failed
// evaluation is a missed window, not a reason to stop watching the
// windows after it.
//
// A nil *BudgetLoop (nil usecase) is inert: Run returns immediately, and
// EvaluateOnce returns no results. "The budget system is not wired" and
// "the budget system has nothing to do" are the same state to a caller.
type BudgetLoop struct {
	svc *usagebudget.Usecase
}

// Service returns the usecase the loop drives, for the integrator that
// mounts the budget management routes next to starting the loop. nil-safe:
// a nil loop has no service.
func (l *BudgetLoop) Service() *usagebudget.Usecase {
	if l == nil {
		return nil
	}
	return l.svc
}

// NewBudgetLoop wraps the usecase the service constructor returned.
func NewBudgetLoop(svc *usagebudget.Usecase) *BudgetLoop {
	if svc == nil {
		return nil
	}
	return &BudgetLoop{svc: svc}
}

// EvaluateOnce runs one pass at now and returns the results, for a test
// or a manual trigger. The loop is the same call on a clock.
func (l *BudgetLoop) EvaluateOnce(ctx context.Context, now time.Time) ([]usagebudget.Result, error) {
	if l == nil || l.svc == nil {
		return nil, nil
	}
	return l.svc.EvaluateAll(ctx, now)
}

// Run evaluates every interval until ctx is cancelled. The first pass
// runs immediately: a restart should not wait a whole interval to notice
// a budget that went over while the process was down.
func (l *BudgetLoop) Run(ctx context.Context, interval time.Duration, log *slog.Logger) {
	if l == nil || l.svc == nil {
		<-ctx.Done()
		return
	}
	if interval <= 0 {
		interval = time.Minute
	}
	if log == nil {
		log = slog.Default()
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if _, err := l.EvaluateOnce(ctx, time.Now().UTC()); err != nil {
			log.Warn("ai budget evaluation failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
