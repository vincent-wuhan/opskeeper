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
	approvalmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/approval"
)

// budget.go — gorm persistence for ai_budgets (ai-observability D6 /
// tasks 4.3-4.5). Dumb storage: validation lives in
// biz/aiops/usagebudget, never here. Satisfies both usagebudget.Repo and
// the server's BudgetService.

// BudgetRepo is the gorm-backed budget store. Concurrency-safe.
type BudgetRepo struct{ db *gorm.DB }

// NewBudgetRepo builds the repo around an opened *gorm.DB.
func NewBudgetRepo(db *gorm.DB) *BudgetRepo { return &BudgetRepo{db: db} }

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

// budgetApprovalOutcome maps an approval row's status onto the budget
// package's outcome vocabulary. The two spellings are identical today;
// the mapping exists so that stays a checked fact instead of an
// assumption — see TestBudgetApprovalOutcomesMatchTheApprovalModel.
func budgetApprovalOutcome(status string) string {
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

// DecidedBlockApprovals reads the approvals table for decided
// ai_budget_block rows. The join lives here and not in the usecase: the
// evaluator must learn that a human REJECTED a cut (so it stops asking
// and reports the state honestly), and approval.Usecase.Reject runs no
// executor — there is no hook to hang that on.
func (r *BudgetRepo) DecidedBlockApprovals(ctx context.Context) (map[string]string, error) {
	var rows []struct {
		ID     string
		Status string
	}
	err := r.db.WithContext(ctx).Table("approvals").
		Select("id, status").Where("kind = ? AND status <> ?", usagebudget.KindBlock, approvalmodel.StatusPending).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		// The row's status is translated into the budget package's own
		// outcome vocabulary here. This is the one layer allowed to name
		// model/approval on this path: data -> approval is a declared
		// domain edge, and aiops -> approval is not (decision 284). An
		// unrecognized status is kept as-is rather than dropped or
		// coerced — the evaluator then matches none of its cases and the
		// block stays pending, which is the honest report for an outcome
		// this build does not understand.
		out[row.ID] = budgetApprovalOutcome(row.Status)
	}
	return out, nil
}

// NewBudgetService is the wire-ready constructor for the composition
// root: the evaluator, its repo and the ledger read around one *gorm.DB,
// so main.go binds the whole budget slice with
//
//	budgetSvc, budgetAllow := store.NewBudgetService(db, log)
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
// The alert side takes the usecase directly: *alert.Usecase satisfies
// AlertRecorder structurally, and aiops -> alert is a declared domain
// edge. The approval side must not do the same — aiops -> approval was
// removed on purpose (decision 284) — so it goes through the adapter at
// the composition root (cmd/opskeeper/budget_proposer.go), which is where
// the Kind / Source / RiskClass a block declares are applied.
//
// The second return is the narrow gate the integrator calls before an AI
// call: usagebudget.AllowFunc (usagebudget.Usecase.Allow).
func NewBudgetService(db *gorm.DB, log *slog.Logger) (*usagebudget.Usecase, usagebudget.AllowFunc) {
	u := usagebudget.NewUsecase(NewBudgetRepo(db), NewUsageRecordRepo(db), log)
	return u, u.AllowFunc()
}
