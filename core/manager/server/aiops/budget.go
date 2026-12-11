// budget.go — the ai_budgets management HTTP surface (ai-observability
// tasks 4.3-4.5).
//
// Routes, mounted by RegisterBudgets on the same protected router as the
// rest of aiops (one line for the integrator; see RegisterBudgets):
//
//	GET    /v1/aiops/budgets        list; optional ?scope_type=&scope_id=&period=
//	POST   /v1/aiops/budgets        create (409 on the same scope/period/action)
//	PUT    /v1/aiops/budgets/{id}   replace the editable fields
//	DELETE /v1/aiops/budgets/{id}   delete
//
// Same file-level conventions as price.go, which documents them: the
// aiops server package rather than a new one, ADMIN-ONLY on every route
// (501 unwired / 401 no caller / 403 non-admin), and an audit row on
// every mutating route, refused and failed attempts included — except a
// 501, where the gate refused before any budget intent existed (see
// budgetAdmin).
//
// PUT is a full replace of the editable fields. The state fields
// (block_state, block_approval_id, block_window_start, alerted_window_start)
// are read-only on the wire: they are the evaluator's and the approval
// executor's, and a client that could write "approved" could cut a scope
// without a human ever seeing a proposal.
package aiops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	auditport "github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagebudget"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	svc "github.com/vincent-wuhan/opskeeper/core/manager/service/aiops"
)

// BudgetService is the narrow budget contract. Declared apart from
// AIOpsService so it can be faked independently, like PriceTableService.
// The production *usagebudget.Usecase satisfies it structurally.
type BudgetService interface {
	Create(ctx context.Context, b *model.AIBudget) (*model.AIBudget, error)
	Update(ctx context.Context, id uint64, patch *model.AIBudget) error
	Delete(ctx context.Context, id uint64) error
	List(ctx context.Context, scopeType, scopeID, period string) ([]*model.AIBudget, error)
}

// BudgetMeasurer is the read-only usage query behind the list's progress
// bars. The production *usagebudget.Usecase satisfies it structurally.
//
// It is a port apart from BudgetService on purpose. Widening BudgetService
// would force every test double that implements it to grow a Measure,
// and — more to the point — usage is an annotation on the list, not
// something a budget does. Unwired, the list answers without `usage`:
// the page then shows budgets with no progress bar, which is a smaller
// failure than a page that will not load.
//
// Measure must take no action (no alert, no proposal): it runs on every
// list request. usagebudget.Measure is written to that contract.
type BudgetMeasurer interface {
	Measure(ctx context.Context, now time.Time) ([]usagebudget.Measurement, error)
}

// budgetUsageDTO is one budget's consumption in its current window, as the
// console's progress bar reads it.
type budgetUsageDTO struct {
	// Tokens is the window's token total; always known (0 = none).
	Tokens int64 `json:"tokens"`
	// CostUSD is meaningful only when CostKnown.
	CostUSD float64 `json:"cost_usd"`
	// CostKnown is false when no ledger row in the window carried a cost.
	// It keeps "nothing priced this" from rendering as "spent USD 0".
	CostKnown bool `json:"cost_known"`
	// WindowStart / WindowEnd bound the figure, RFC3339 in UTC, so the
	// page can label it instead of implying it is all-time.
	WindowStart string `json:"window_start"`
	WindowEnd   string `json:"window_end"`
}

// budgetRowDTO is a budget plus its usage. The budget is embedded so the
// wire keeps the model's own snake_case field names unchanged — the
// console already reads them — and `usage` appears beside them.
type budgetRowDTO struct {
	*model.AIBudget
	// Usage is omitted when the measurer is unwired or returned nothing
	// for this budget; a null here means "not measured", never "zero".
	Usage *budgetUsageDTO `json:"usage,omitempty"`
}

// budgetListResp is the list envelope.
type budgetListResp struct {
	Items []budgetRowDTO `json:"items"`
	Total int            `json:"total"`
}

// budgetBodyLimit caps the request body. A budget row is well under 1KB.
const budgetBodyLimit = 64 << 10

// budgetInput is the editable subset of model.AIBudget accepted on create
// and update. An absent limit is "no limit on that axis". It is a
// distinct type from the model so id / created_by / the state fields
// cannot be set by a client.
type budgetInput struct {
	ScopeType    string   `json:"scope_type"`
	ScopeID      string   `json:"scope_id"`
	Period       string   `json:"period"`
	TokenLimit   *int64   `json:"token_limit"`
	CostLimitUSD *float64 `json:"cost_limit_usd"`
	Action       string   `json:"action"`
	Name         string   `json:"name"`
	Enabled      *bool    `json:"enabled"`
}

// decodeBudget reads one budgetInput into a model row. Defaults and
// validation belong to usagebudget.Validate; this only translates wire
// types.
func decodeBudget(r *http.Request) (*model.AIBudget, error) {
	var in budgetInput
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, budgetBodyLimit)).Decode(&in); err != nil {
		return nil, errors.Join(errs.ErrInvalid, fmt.Errorf("body must be a JSON budget object: %v", err))
	}
	b := &model.AIBudget{
		ScopeType:    strings.TrimSpace(in.ScopeType),
		ScopeID:      in.ScopeID,
		Period:       strings.TrimSpace(in.Period),
		Action:       strings.TrimSpace(in.Action),
		TokenLimit:   in.TokenLimit,
		CostLimitUSD: in.CostLimitUSD,
		Name:         in.Name,
	}
	// An omitted enabled flag defaults to true (the price table's rule).
	b.Enabled = true
	if in.Enabled != nil {
		b.Enabled = *in.Enabled
	}
	return b, nil
}

// RegisterBudgets attaches the four routes. nil-safe like RegisterPrices.
func (h *Handler) RegisterBudgets(r chi.Router) {
	r.Get("/v1/aiops/budgets", h.budgetList)
	r.Post("/v1/aiops/budgets", h.budgetCreate)
	r.Put("/v1/aiops/budgets/{id}", h.budgetUpdate)
	r.Delete("/v1/aiops/budgets/{id}", h.budgetDelete)
}

// SetBudgetService wires the budget surface. nil (the default) makes
// every budget route answer 501.
func (h *Handler) SetBudgetService(s BudgetService) { h.budgetSvc = s }

// SetBudgetMeasurer wires the read-only usage query behind the list's
// `usage` annotation. Optional and nil-safe: unwired, GET lists budgets
// with no usage, which the console renders as an absent progress bar.
func (h *Handler) SetBudgetMeasurer(m BudgetMeasurer) { h.budgetMeasurer = m }

// budgetAdmin is the gate, in the price.go order: 501 unwired, 401 no
// caller, 403 non-admin. It returns the caller for created_by and for the
// audit row; on refusal that is whatever the context held, which is what
// the audit row should record.
//
// The second return is "an audit row is owed". It is false for the
// unwired case only: a 501 means the deployment has no budget subsystem,
// so there was no intent to record and no caller who could have had
// one — the gate refused before any budget existed to change. 401 and
// 403 DO owe a row, for the reason ai_dump_read documents: who tried.
func (h *Handler) budgetAdmin(w http.ResponseWriter, r *http.Request) (svc.Caller, bool, bool) {
	if h == nil || h.budgetSvc == nil {
		writeErr(w, errs.ErrNotWiredYet)
		return svc.Caller{}, false, false
	}
	c, ok := callerFromCtx(r.Context())
	if !ok {
		writeErr(w, errs.ErrUnauthorized)
		return svc.Caller{}, false, true
	}
	if !c.IsAdmin() {
		writeErr(w, errs.ErrForbidden)
		return c, false, true
	}
	return c, true, true
}

// budgetRefused audits a refused mutation when the gate says one is
// owed. kept separate so the three handlers read the same.
func budgetRefused(r *http.Request, caller svc.Caller, owed bool, verb string) {
	if owed {
		auditBudget(r, caller, verb, 0, nil, gateReason(r))
	}
}

func (h *Handler) budgetList(w http.ResponseWriter, r *http.Request) {
	if _, ok, _ := h.budgetAdmin(w, r); !ok {
		return
	}
	q := r.URL.Query()
	for k := range q {
		if k != "scope_type" && k != "scope_id" && k != "period" {
			writeErr(w, errors.Join(errs.ErrInvalid, fmt.Errorf("unknown filter %q", k)))
			return
		}
	}
	items, err := h.budgetSvc.List(r.Context(), q.Get("scope_type"), q.Get("scope_id"), q.Get("period"))
	if err != nil {
		writeErr(w, err)
		return
	}
	// Usage is an annotation, so a failure to measure it degrades the
	// list instead of failing it: an operator can still see and edit
	// budgets when the ledger read is having a bad moment. Rows whose
	// figure could not be read simply carry no `usage`.
	byID := h.budgetUsageByID(r, len(items))
	rows := make([]budgetRowDTO, 0, len(items))
	for _, b := range items {
		row := budgetRowDTO{AIBudget: b}
		if u, ok := byID[b.ID]; ok {
			row.Usage = u
		}
		rows = append(rows, row)
	}
	writeJSON(w, http.StatusOK, budgetListResp{Items: rows, Total: len(rows)})
}

// budgetUsageByID measures every budget's current window and indexes the
// result by budget id. It answers an empty map when no measurer is wired
// and when measuring fails, after logging: the list must not depend on
// the ledger being readable.
func (h *Handler) budgetUsageByID(r *http.Request, want int) map[uint64]*budgetUsageDTO {
	if h.budgetMeasurer == nil || want == 0 {
		return nil
	}
	measured, err := h.budgetMeasurer.Measure(r.Context(), time.Now())
	if err != nil {
		slog.Warn("ai budgets: usage measurement failed; listing without usage",
			slog.Int("rows", want), slog.Any("err", err))
		// A partial result is still used: Measure reports the budgets it
		// could read alongside the error for the ones it could not.
	}
	out := make(map[uint64]*budgetUsageDTO, len(measured))
	for _, m := range measured {
		u := &budgetUsageDTO{
			Tokens:      m.Tokens,
			CostUSD:     m.CostUSD,
			CostKnown:   m.CostKnown,
			WindowStart: m.WindowStart.UTC().Format(time.RFC3339),
			WindowEnd:   m.WindowEnd.UTC().Format(time.RFC3339),
		}
		// A budget with an undeclared period has zero-valued bounds. Its
		// figure is not a measurement of anything, so it is left off
		// rather than presented with "0001-01-01" as its window.
		if m.WindowStart.IsZero() {
			continue
		}
		out[m.BudgetID] = u
	}
	return out
}

func (h *Handler) budgetCreate(w http.ResponseWriter, r *http.Request) {
	caller, ok, owed := h.budgetAdmin(w, r)
	if !ok {
		budgetRefused(r, caller, owed, "create")
		return
	}
	b, err := decodeBudget(r)
	if err != nil {
		auditBudget(r, caller, "create", 0, nil, err)
		writeErr(w, err)
		return
	}
	b.CreatedBy = caller.UserID
	if _, err := h.budgetSvc.Create(r.Context(), b); err != nil {
		auditBudget(r, caller, "create", 0, b, err)
		writeErr(w, err)
		return
	}
	auditBudget(r, caller, "create", b.ID, b, nil)
	writeJSON(w, http.StatusOK, b)
}

func (h *Handler) budgetUpdate(w http.ResponseWriter, r *http.Request) {
	caller, ok, owed := h.budgetAdmin(w, r)
	if !ok {
		budgetRefused(r, caller, owed, "update")
		return
	}
	id, err := budgetID(r)
	if err != nil {
		auditBudget(r, caller, "update", 0, nil, err)
		writeErr(w, err)
		return
	}
	// Decode before anything is written: a bad body must not leave a
	// half-replaced row.
	b, err := decodeBudget(r)
	if err != nil {
		auditBudget(r, caller, "update", id, nil, err)
		writeErr(w, err)
		return
	}
	if err := h.budgetSvc.Update(r.Context(), id, b); err != nil {
		auditBudget(r, caller, "update", id, b, err)
		writeErr(w, err)
		return
	}
	auditBudget(r, caller, "update", id, b, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (h *Handler) budgetDelete(w http.ResponseWriter, r *http.Request) {
	caller, ok, owed := h.budgetAdmin(w, r)
	if !ok {
		budgetRefused(r, caller, owed, "delete")
		return
	}
	id, err := budgetID(r)
	if err != nil {
		auditBudget(r, caller, "delete", 0, nil, err)
		writeErr(w, err)
		return
	}
	if err := h.budgetSvc.Delete(r.Context(), id); err != nil {
		auditBudget(r, caller, "delete", id, nil, err)
		writeErr(w, err)
		return
	}
	auditBudget(r, caller, "delete", id, nil, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

// budgetID parses the {id} path parameter.
func budgetID(r *http.Request) (uint64, error) {
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		return 0, errors.Join(errs.ErrInvalid, errors.New("id must be a positive integer"))
	}
	return id, nil
}

// auditBudget stages one audit row (ActionAIBudgetChange). Same shape as
// auditPrice: WHO from the caller, WHAT from the verb and the row, HOW
// IT WENT from err. The state fields are in the payload because "was
// this scope blocked when the admin edited the row" is the first
// question of an incident about a cut flow. No credential on this table.
func auditBudget(r *http.Request, caller svc.Caller, verb string, id uint64, b *model.AIBudget, err error) {
	ev := auditport.Event{
		UserID:       uint64Ptr(caller.UserID),
		Action:       auditport.ActionAIBudgetChange,
		ResourceType: auditport.ResourceAIBudget,
		ResourceID:   strconv.FormatUint(id, 10),
		Status:       auditport.StatusSuccess,
		ErrorCode:    "ai_budget_change",
	}
	if err != nil {
		ev.Status = auditport.StatusFailure
		if errors.Is(err, errs.ErrUnauthorized) || errors.Is(err, errs.ErrForbidden) {
			ev.Status = auditport.StatusDenied
		}
		ev.ErrorMessage = err.Error()
	}
	payload := map[string]any{"verb": verb}
	if b != nil {
		payload["scope_type"] = b.ScopeType
		payload["scope_id"] = b.ScopeID
		payload["period"] = b.Period
		payload["action"] = b.Action
		payload["token_limit"] = b.TokenLimit
		payload["cost_limit_usd"] = b.CostLimitUSD
		payload["name"] = b.Name
		payload["enabled"] = b.Enabled
		payload["block_state"] = b.BlockState
	}
	ev.Payload = payload
	auditport.SetAuditEvent(r, ev)
}
