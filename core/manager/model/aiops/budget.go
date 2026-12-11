package aiops

import (
	"time"

	"gorm.io/gorm"
)

// budget.go — the ai_budgets table (ai-observability D6, tasks 4.3-4.5).
//
// One row is one spending ceiling for one (scope, period): "user 3 may
// spend at most 1M tokens a day", "consumer X may not exceed 50 USD a
// month". When the ledger's usage inside the current window crosses a
// limit, the row's action decides what happens — and neither action
// enforces anything by itself (D6):
//
//	alert  a warning incident through the normal alert lifecycle
//	block  a proposal in the approval inbox; a human decides whether to
//	       cut the flow. Only an APPROVED proposal sets Blocked.
//
// It lives in model/aiops next to UsageRecord / PriceTable: the one home
// for ai_* tables.
//
// # Windows are UTC (the part that goes wrong)
//
// daily = the UTC calendar day, weekly = Monday 00:00 UTC, monthly = the
// first of the UTC month. The ledger's ts is UTC, so a UTC window makes a
// row's membership a property of the row. A local-time window would make
// it a property of whoever is looking: the same attempt would belong to
// Tuesday for one operator and Wednesday for another, and the budget
// total would differ by observer. The arithmetic is
// biz/aiops/usagebudget.PeriodStart and nowhere else.
//
// # Duplicates: (scope_type, scope_id, period, action) is unique
//
// Two budgets for one scope and period are allowed only when they carry
// different actions — an alert row as the soft warning and a block row as
// the hard stop is the intended shape. Two rows with the SAME action would
// be two incidents for one fact (alert) or two proposals and two opinions
// about one flow (block), so the unique index refuses them.
//
// # State columns are the evaluator's, not the admin's
//
// BlockState / BlockApprovalID / BlockWindowStart / AlertedWindowStart
// are written by the evaluator and the approval executor only. The
// management API never sets them directly; see usagebudget.Usecase for
// the lifecycle.

// Budget scopes. Each names a column of ai_usage_records except team —
// see BudgetScopeTeam.
const (
	BudgetScopeUser     = "user"
	BudgetScopeTeam     = "team"
	BudgetScopeTask     = "task"
	BudgetScopeIncident = "incident"
	BudgetScopeConsumer = "consumer"
)

// "team" is accepted because D6 names it, but the ledger has no team
// attribution today (UsageRecord carries user_id, task_id, incident_id,
// consumer_key — no team). A team budget therefore always aggregates zero
// usage and never fires. It is kept rather than refused so the vocabulary
// is complete the day a producer writes team identity; until then it is a
// row that does nothing.

// Budget periods.
const (
	BudgetPeriodDaily   = "daily"
	BudgetPeriodWeekly  = "weekly"
	BudgetPeriodMonthly = "monthly"
)

// Budget actions (D6).
const (
	BudgetActionAlert = "alert"
	BudgetActionBlock = "block"
)

// Block states of a block-action budget for the current window.
const (
	BudgetBlockNone     = ""
	BudgetBlockPending  = "pending"
	BudgetBlockApproved = "approved"
	BudgetBlockRejected = "rejected"
)

// AIBudget is one row of ai_budgets.
//
// snake_case json tags, for the reason PriceTable gives: the management
// UI is being built against it in the same change. Nullable limits are
// pointers so "unset" survives the round trip; on PUT an omitted limit is
// cleared (full replace, same contract as the price table).
type AIBudget struct {
	ID uint64 `gorm:"primaryKey;autoIncrement" json:"id"`

	// ScopeType is one of BudgetScope*; ScopeID is that scope's id as the
	// ledger column carries it (user_id, task_id, incident_id,
	// consumer_key). Together with Period and Action it is the unique key.
	ScopeType string `gorm:"size:16;not null;column:scope_type;uniqueIndex:idx_ai_budget_key,priority:1;check:scope_type IN ('user','team','task','incident','consumer')" json:"scope_type"`
	ScopeID   string `gorm:"size:128;not null;default:'';column:scope_id;uniqueIndex:idx_ai_budget_key,priority:2" json:"scope_id"`
	Period    string `gorm:"size:16;not null;column:period;uniqueIndex:idx_ai_budget_key,priority:3;check:period IN ('daily','weekly','monthly')" json:"period"`

	// Limits. NULL = no limit on that axis; at least one is set (Validate).
	// Usage STRICTLY greater than a limit is over it — a limit is the
	// amount that may be spent, so spending exactly the limit is allowed.
	// TokenLimit counts every token segment the provider served:
	// input + output + cache_read + cache_write + reasoning (NULL = 0). A
	// budget measures consumption, not the bill, so it does not follow
	// usagepricing.TokenCountsOf in leaving reasoning out.
	TokenLimit   *int64   `gorm:"column:token_limit" json:"token_limit"`
	CostLimitUSD *float64 `gorm:"column:cost_limit_usd" json:"cost_limit_usd"`

	// Action is what happens when a limit is crossed.
	Action string `gorm:"size:16;not null;column:action;uniqueIndex:idx_ai_budget_key,priority:4;check:action IN ('alert','block')" json:"action"`

	// Name is a human label; defaults to "<scope>/<id> <period> <action>".
	Name string `gorm:"size:128;not null;default:'';column:name" json:"name"`

	// Enabled takes the row out of evaluation and out of Allow without
	// deleting it.
	Enabled bool `gorm:"not null;default:true;column:enabled" json:"enabled"`

	// ---- state, written by the evaluator / executor only ----

	// BlockState is where the block decision for BlockWindowStart stands.
	// Empty = no proposal this window.
	//
	//	pending   over limit, a proposal is in the inbox, no human answer
	//	approved  a human approved the cut: Allow refuses the scope
	//	rejected  a human refused the cut: the scope keeps flowing
	//
	// It is one column rather than a bool plus a pointer because "blocked"
	// and "what happened to the proposal" are the same fact read two ways,
	// and two columns can disagree. Blocked below is this value, derived.
	BlockState string `gorm:"size:16;not null;default:'';column:block_state;check:block_state IN ('','pending','approved','rejected')" json:"block_state"`

	// Blocked is true iff BlockState is approved. Not stored: filled by
	// AfterFind so the API reader gets the obvious word alongside the state.
	Blocked bool `gorm:"-" json:"blocked"`

	// BlockApprovalID is the proposal that governs BlockWindowStart.
	BlockApprovalID string `gorm:"size:36;not null;default:'';column:block_approval_id" json:"block_approval_id"`

	// BlockWindowStart is the window the block decision belongs to. A
	// block ends with its window: at the next window the evaluator resets
	// the state, and an approval that arrives late for an old window
	// cannot block the new one (the executor matches on this column). It
	// also makes the proposal idempotent — one proposal per budget per
	// window, so a rejected proposal is not re-asked every tick. NULL =
	// nothing has been proposed for the current window.
	BlockWindowStart *time.Time `gorm:"column:block_window_start" json:"block_window_start"`

	// AlertedWindowStart is the window an alert action last fired for, for
	// the API reader. It is NOT what dedupes the alert — the incident's
	// dedupe key (budget id + window start) does, inside alert.RecordFiring.
	// NULL = not fired in the current window.
	AlertedWindowStart *time.Time `gorm:"column:alerted_window_start" json:"alerted_window_start"`

	CreatedBy uint64    `gorm:"not null;default:0;column:created_by" json:"created_by"`
	CreatedAt time.Time `gorm:"autoCreateTime;column:created_at" json:"created_at"`
	UpdatedAt time.Time `gorm:"autoUpdateTime;column:updated_at" json:"updated_at"`
}

// TableName pins the schema name.
func (AIBudget) TableName() string { return "ai_budgets" }

// AfterFind derives Blocked from BlockState for rows read from the table.
func (b *AIBudget) AfterFind(*gorm.DB) error {
	b.Blocked = b.BlockState == BudgetBlockApproved
	return nil
}
