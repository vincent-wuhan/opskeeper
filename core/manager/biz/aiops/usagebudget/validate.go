package usagebudget

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/alert"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// KindBlock is the approval Kind a block-action budget proposes under.
// The composition root registers the block executor against it.
const KindBlock = "ai_budget_block"

// Repo is the persistence contract (data/aiops/store).
type Repo interface {
	Create(ctx context.Context, b *model.AIBudget) error
	Get(ctx context.Context, id uint64) (*model.AIBudget, error)
	// ListByFilter returns rows matching the list filters (empty = any).
	ListByFilter(ctx context.Context, scopeType, scopeID, period string) ([]*model.AIBudget, error)
	ListEnabled(ctx context.Context) ([]*model.AIBudget, error)
	// ListAffecting returns a scope's enabled rows that have a block
	// state for the current window. Allow's read.
	ListAffecting(ctx context.Context, scopeType, scopeID string) ([]*model.AIBudget, error)
	Update(ctx context.Context, id uint64, patch *model.AIBudget) error
	Delete(ctx context.Context, id uint64) error

	// OpenProposal claims the window for a block proposal. true = this
	// call won and must propose; false = the window is already claimed.
	OpenProposal(ctx context.Context, id uint64, windowStart time.Time) (bool, error)
	SetProposalID(ctx context.Context, id uint64, windowStart time.Time, approvalID string) error
	// SetBlockState writes the decision for one window; ErrNotFound when
	// the row is no longer in that window.
	SetBlockState(ctx context.Context, id uint64, windowStart time.Time, state string) error
	MarkAlerted(ctx context.Context, id uint64, windowStart time.Time) error
	ResetState(ctx context.Context, id uint64) error
	// DecidedBlockApprovals returns the id and status of every approval of
	// Kind ai_budget_block that has left pending. The evaluator reconciles
	// REJECTED rows with it; approved ones are handled by the executor.
	DecidedBlockApprovals(ctx context.Context) (map[string]string, error)
}

// ScopeUsage is one scope's consumption over one window, as the ledger
// folds it. The store owns the SQL; this is the contract.
//
// Tokens sums every segment the provider served (input, output, cache
// read, cache write, reasoning). CostUSD is reported-first,
// computed-fallback, summed per row — the D4 fold, the same one
// service/aiops/usage_sessions.go performs in Go. CostKnown is false
// when no row in the window carried any cost: a cost budget over such a
// window has "no evidence of overspend", not "0 USD spent", and is not
// reported as over.
type ScopeUsage struct {
	Tokens    int64
	CostUSD   float64
	CostKnown bool
}

// Ledger is the read-only ledger query the evaluator needs.
type Ledger interface {
	ScopeUsage(ctx context.Context, scopeType, scopeID string, from, to time.Time) (ScopeUsage, error)
}

// AlertRecorder is the existing alert loop's entry point, satisfied by
// *alert.Usecase. Its one method IS alert.Usecase.RecordFiring — the
// real input type and both return values, not a lookalike. A caller
// that does not care whether the incident was new reads only the error.
type AlertRecorder interface {
	RecordFiring(ctx context.Context, in alert.FiringInput) (*alert.FiringResult, error)
}

// ProposalRequest is what a budget asks the approval inbox to queue: one
// block, for one scope, for one window. It is this package's own value
// type rather than approval.ProposeInput on purpose — see the note on
// Proposer.
type ProposalRequest struct {
	// Title and Summary are what the operator reads on the card.
	Title   string
	Summary string
	// Payload is serialized into the approval row and handed back to
	// BlockExecutor on approve. It names the window the human was asked
	// about, which is what makes a late approval harmless.
	Payload BlockPayload
	// ScopeID is the target the escalation looks a sensitivity label up
	// by, so it has to travel as its own field and not inside Payload.
	ScopeID string
}

// ErrProposerNotWired is what a Proposer answers when the approval inbox
// behind it is absent. The evaluator treats it like an unwired Proposer:
// the block budget is reported as skipped, the evaluation does not fail,
// and the alert-action budgets on the same pass still run.
var ErrProposerNotWired = errors.New("ai budget: approval inbox is not wired")

// Proposal is the inbox's acknowledgment of a queued request: enough for
// the evaluator to record which approval governs the window.
type Proposal struct {
	ID string
}

// Proposer is the approval inbox's entry point for a budget block.
//
// It deliberately does NOT reuse approval.ProposeInput, and
// *approval.Usecase does not satisfy it directly. The aiops -> approval
// domain edge was removed on purpose (decision 284, recorded in
// scripts/domaincheck/main.go): the HITL path runs through the kernel's
// own ApprovalInbox port, with the one adapter living at the composition
// root. A direct import here would quietly put that edge back. So this
// package states its need in its own vocabulary — a title, a summary, a
// payload, a target — and cmd/opskeeper adapts it onto the real usecase,
// where the Kind / Source / RiskClass a budget block declares are set
// next to every other producer that does the same.
type Proposer interface {
	Propose(ctx context.Context, in ProposalRequest) (*Proposal, error)
}

// Budget vocabulary for the two downstream loops. These name the real
// constants, so this package never carries a second spelling of them.
const (
	// AlertRule is the incident Rule a budget alert is recorded under.
	AlertRule = "ai_budget_exceeded"
	// AlertRunbook points at the manual section for an over-limit budget.
	AlertRunbook = "docs/operations-manual.md#ai-budget-exceeded"
	// BlastRadiusTenantWide is the blast radius a budget block declares.
	// Not a domain.BlastRadius value on purpose: those (pod, single-ns,
	// namespace, cluster) describe infrastructure reach, and a budget cut
	// reaches none of it — it stops every AI call of one scope. See
	// rationale.go.
	BlastRadiusTenantWide = "tenant_wide"
	// SourceSystem is the approval Source a budget block declares: a
	// system origin, with no agent session and no flow node behind it.
	// Neither "agent" nor "flow" is true, and both have consumers that
	// would read them as true (see rationale.go).
	SourceSystem = "system"
)

// The four outcomes a block proposal can have left the inbox with, in
// this package's own spelling.
//
// These are the approval row's status values, restated here because the
// domain gate reads core/manager/model/approval as the approval domain,
// and aiops -> approval is an edge that was removed on purpose (decision
// 284). The evaluator reconciles a pending block against these, and the
// budget repo — in data/aiops, where data -> approval IS a declared edge —
// is the one place that names model/approval to produce them.
//
// TestApprovalOutcomesMatchTheApprovalModel pins each value to
// model/approval's, in a test file: test-only imports cross the edge
// freely, and that is what keeps two spellings of "rejected" from
// silently becoming three.
const (
	// ApprovalRejected: a human refused the cut. Final for the window.
	ApprovalRejected = "rejected"
	// ApprovalExecuted: approved and the executor ran.
	ApprovalExecuted = "executed"
	// ApprovalApproved: approved while no executor ran for the kind.
	ApprovalApproved = "approved"
	// ApprovalFailed: approved, and the executor errored.
	ApprovalFailed = "failed"
)

// Usecase is the budget facade: management CRUD, the evaluator and Allow.
type Usecase struct {
	repo    Repo
	ledger  Ledger
	log     *slog.Logger
	alerts  AlertRecorder
	approve Proposer
}

// NewUsecase wires the repo and the ledger read.
func NewUsecase(repo Repo, ledger Ledger, log *slog.Logger) *Usecase {
	if log == nil {
		log = slog.Default()
	}
	return &Usecase{repo: repo, ledger: ledger, log: log}
}

// SetAlertRecorder attaches the alert loop (task 4.4). nil-safe to leave
// unset: the alert action then logs and skips instead of failing the
// evaluation, so the block budgets on the same pass still run.
func (u *Usecase) SetAlertRecorder(a AlertRecorder) { u.alerts = a }

// SetProposer attaches the approval inbox (task 4.5). nil-safe in the
// same way.
func (u *Usecase) SetProposer(p Proposer) { u.approve = p }

// ValidScopeType reports whether t is a declared scope.
func ValidScopeType(t string) bool {
	switch t {
	case model.BudgetScopeUser, model.BudgetScopeTeam, model.BudgetScopeTask,
		model.BudgetScopeIncident, model.BudgetScopeConsumer:
		return true
	}
	return false
}

// Validate normalises and checks one row. It mutates b: ScopeID and Name
// are trimmed, and an empty Name gets a default.
func Validate(b *model.AIBudget) error {
	if b == nil {
		return fmt.Errorf("%w: nil budget", errs.ErrInvalid)
	}
	b.ScopeID = strings.TrimSpace(b.ScopeID)
	if !ValidScopeType(b.ScopeType) {
		return fmt.Errorf("%w: scope_type must be one of user/team/task/incident/consumer", errs.ErrInvalid)
	}
	if b.ScopeID == "" {
		return fmt.Errorf("%w: scope_id required", errs.ErrInvalid)
	}
	if !ValidPeriod(b.Period) {
		return fmt.Errorf("%w: period must be one of daily/weekly/monthly", errs.ErrInvalid)
	}
	if b.Action != model.BudgetActionAlert && b.Action != model.BudgetActionBlock {
		return fmt.Errorf("%w: action must be alert or block", errs.ErrInvalid)
	}
	if b.CostLimitUSD != nil && (math.IsNaN(*b.CostLimitUSD) || math.IsInf(*b.CostLimitUSD, 0)) {
		return fmt.Errorf("%w: cost_limit_usd must be a finite number", errs.ErrInvalid)
	}
	if (b.TokenLimit != nil && *b.TokenLimit < 0) || (b.CostLimitUSD != nil && *b.CostLimitUSD < 0) {
		return fmt.Errorf("%w: limits must not be negative", errs.ErrInvalid)
	}
	if (b.TokenLimit == nil || *b.TokenLimit == 0) && (b.CostLimitUSD == nil || *b.CostLimitUSD == 0) {
		return fmt.Errorf("%w: at least one of token_limit / cost_limit_usd must be greater than 0", errs.ErrInvalid)
	}
	b.Name = strings.TrimSpace(b.Name)
	if len(b.Name) > 128 {
		return fmt.Errorf("%w: name must be at most 128 characters", errs.ErrInvalid)
	}
	if b.Name == "" {
		b.Name = DefaultName(b)
	}
	return nil
}

// DefaultName is the label a row gets when the admin gave none.
func DefaultName(b *model.AIBudget) string {
	return fmt.Sprintf("%s/%s %s %s", b.ScopeType, b.ScopeID, b.Period, b.Action)
}

// ---------- management (task 4.3) ----------

// Create validates and stores a new budget row.
func (u *Usecase) Create(ctx context.Context, b *model.AIBudget) (*model.AIBudget, error) {
	if err := Validate(b); err != nil {
		return nil, err
	}
	b.Blocked = false
	if err := u.repo.Create(ctx, b); err != nil {
		return nil, err
	}
	return b, nil
}

// Update replaces the editable fields of one row (full replace, the price
// table's contract). The state columns are kept: a limit edit does not
// un-block a scope an admin approved cutting, and does not un-ask a
// pending proposal.
func (u *Usecase) Update(ctx context.Context, id uint64, patch *model.AIBudget) error {
	if patch == nil {
		return fmt.Errorf("%w: nil patch", errs.ErrInvalid)
	}
	if err := Validate(patch); err != nil {
		return err
	}
	return u.repo.Update(ctx, id, patch)
}

func (u *Usecase) Delete(ctx context.Context, id uint64) error { return u.repo.Delete(ctx, id) }

func (u *Usecase) Get(ctx context.Context, id uint64) (*model.AIBudget, error) {
	return u.repo.Get(ctx, id)
}

// List returns rows, optionally narrowed.
func (u *Usecase) List(ctx context.Context, scopeType, scopeID, period string) ([]*model.AIBudget, error) {
	if scopeType != "" && !ValidScopeType(scopeType) {
		return nil, fmt.Errorf("%w: scope_type must be one of user/team/task/incident/consumer", errs.ErrInvalid)
	}
	if period != "" && !ValidPeriod(period) {
		return nil, fmt.Errorf("%w: period must be one of daily/weekly/monthly", errs.ErrInvalid)
	}
	return u.repo.ListByFilter(ctx, scopeType, scopeID, period)
}
