// price.go — the ai_price_tables management HTTP surface (ai-observability
// task 4.1).
//
// Routes, mounted by RegisterPrices on the same protected router as the
// rest of aiops (one line for the integrator; see RegisterPrices):
//
//	GET    /v1/aiops/prices        list; optional ?provider=&model=
//	POST   /v1/aiops/prices        create (409 on an overlapping interval)
//	PUT    /v1/aiops/prices/{id}   replace the editable fields
//	DELETE /v1/aiops/prices/{id}   delete
//
// Placement: in the existing aiops server package rather than a new
// server/aiopsprice, because the routes live under /v1/aiops/ next to
// /v1/aiops/usage, that family's handler is already mounted by main.go,
// and the ledger these prices feed is served from here. A new package
// would need its own registration line and split one URL family over two
// handlers.
//
// Authorization is ADMIN-ONLY on every route (401 without a caller, 403
// for any non-admin) — the usage.go gate: prices set cost_computed_usd
// for every caller's cost data, an operations surface with no per-session
// ownership to check.
//
// Every mutating route stages an audit row (ActionAIPriceChange),
// denied and failed attempts included, following the ai_dump_read
// pattern: an attempt to change a price that was refused is exactly what
// a bill reconciliation asks about first.
//
// PUT is a full replace of the editable fields, not a patch: the four unit
// prices are nullable, and a merge could not tell "leave it" from "clear
// it". The FE sends the whole form; an omitted unit price is cleared.
package aiops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	auditport "github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
	svc "github.com/vincent-wuhan/opskeeper/core/manager/service/aiops"
)

// PriceTableService is the narrow price-table contract. Declared apart
// from AIOpsService so it can be faked independently, like UsageService.
// The production *usagepricingadmin.Usecase satisfies it structurally, so
// the composition root hands it over with no adapter.
type PriceTableService interface {
	Create(ctx context.Context, p *model.PriceTable) (*model.PriceTable, error)
	Update(ctx context.Context, id uint64, patch *model.PriceTable) error
	Delete(ctx context.Context, id uint64) error
	List(ctx context.Context, providerID, model string) ([]*model.PriceTable, error)
}

// priceBodyLimit caps the request body. A price row is well under 1KB.
const priceBodyLimit = 64 << 10

// priceInput is the editable subset of model.PriceTable accepted on create
// and update. Times are RFC3339. An absent unit price is "not priced".
//
// It is a distinct type from the model so id / created_by / created_at
// cannot be set by a client, and so the model can grow server-owned
// columns without widening what a client may write.
type priceInput struct {
	ProviderID string `json:"provider_id"`
	Model      string `json:"model"`
	WindowKey  string `json:"window_key"`

	InputPrice      *float64 `json:"input_price"`
	OutputPrice     *float64 `json:"output_price"`
	CacheReadPrice  *float64 `json:"cache_read_price"`
	CacheWritePrice *float64 `json:"cache_write_price"`
	Currency        string   `json:"currency"`

	DiscountMultiplier *float64 `json:"discount_multiplier"`
	WindowDays         *int     `json:"window_days"`
	WindowStartHour    *int     `json:"window_start_hour"`
	WindowEndHour      *int     `json:"window_end_hour"`
	WindowTZ           string   `json:"window_tz"`

	EffectiveFrom string  `json:"effective_from"`
	EffectiveTo   *string `json:"effective_to"`
	Enabled       *bool   `json:"enabled"`
}

// decodePrice reads one priceInput into a model row. Defaults (currency,
// timezone, window key) and validation belong to the biz Validate; this
// only translates wire types and rejects what has no model equivalent.
func decodePrice(r *http.Request) (*model.PriceTable, error) {
	var in priceInput
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, priceBodyLimit)).Decode(&in); err != nil {
		return nil, errors.Join(errs.ErrInvalid, fmt.Errorf("body must be a JSON price object: %v", err))
	}
	p := &model.PriceTable{
		ProviderID:         in.ProviderID,
		Model:              in.Model,
		WindowKey:          in.WindowKey,
		InputPrice:         in.InputPrice,
		OutputPrice:        in.OutputPrice,
		CacheReadPrice:     in.CacheReadPrice,
		CacheWritePrice:    in.CacheWritePrice,
		Currency:           in.Currency,
		DiscountMultiplier: in.DiscountMultiplier,
		WindowTZ:           in.WindowTZ,
	}
	if in.WindowDays != nil {
		p.WindowDays = *in.WindowDays
	}
	if in.WindowStartHour != nil {
		p.WindowStartHour = *in.WindowStartHour
	}
	if in.WindowEndHour != nil {
		p.WindowEndHour = *in.WindowEndHour
	}
	if in.EffectiveFrom == "" {
		return nil, errors.Join(errs.ErrInvalid, errors.New("effective_from is required (RFC3339)"))
	}
	from, err := time.Parse(time.RFC3339, in.EffectiveFrom)
	if err != nil {
		return nil, errors.Join(errs.ErrInvalid, errors.New("effective_from must be RFC3339"))
	}
	p.EffectiveFrom = from.UTC()
	if in.EffectiveTo != nil && *in.EffectiveTo != "" {
		to, err := time.Parse(time.RFC3339, *in.EffectiveTo)
		if err != nil {
			return nil, errors.Join(errs.ErrInvalid, errors.New("effective_to must be RFC3339"))
		}
		to = to.UTC()
		p.EffectiveTo = &to
	}
	// An omitted enabled flag defaults to true: a field nobody sent must
	// not create a row that prices nothing. On PUT that is the documented
	// full-replace behaviour — send "enabled": false to disable.
	p.Enabled = true
	if in.Enabled != nil {
		p.Enabled = *in.Enabled
	}
	return p, nil
}

// RegisterPrices attaches the four routes. It is separate from Register
// so the integrator decides whether a build ships the price table; the
// routes are nil-safe either way (501 when the service is not wired).
func (h *Handler) RegisterPrices(r chi.Router) {
	r.Get("/v1/aiops/prices", h.priceList)
	r.Post("/v1/aiops/prices", h.priceCreate)
	r.Put("/v1/aiops/prices/{id}", h.priceUpdate)
	r.Delete("/v1/aiops/prices/{id}", h.priceDelete)
}

// SetPriceService wires the price-table surface. nil (the default) makes
// every price route answer 501.
func (h *Handler) SetPriceService(s PriceTableService) { h.priceSvc = s }

// priceAdmin is the gate shared by the four routes, in the usage.go
// order: 501 unwired, 401 no caller, 403 non-admin. It returns the
// caller for created_by and for the audit row; on refusal that is
// whatever the context held, which is what the audit row should record.
func (h *Handler) priceAdmin(w http.ResponseWriter, r *http.Request) (svc.Caller, bool) {
	if h == nil || h.priceSvc == nil {
		writeErr(w, errs.ErrNotWiredYet)
		return svc.Caller{}, false
	}
	c, ok := callerFromCtx(r.Context())
	if !ok {
		writeErr(w, errs.ErrUnauthorized)
		return svc.Caller{}, false
	}
	if !c.IsAdmin() {
		writeErr(w, errs.ErrForbidden)
		return c, false
	}
	return c, true
}

// priceListResp is the list envelope.
type priceListResp struct {
	Items []*model.PriceTable `json:"items"`
	Total int                 `json:"total"`
}

func (h *Handler) priceList(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.priceAdmin(w, r); !ok {
		return
	}
	q := r.URL.Query()
	for k := range q {
		if k != "provider" && k != "model" {
			writeErr(w, errors.Join(errs.ErrInvalid, fmt.Errorf("unknown filter %q", k)))
			return
		}
	}
	items, err := h.priceSvc.List(r.Context(), q.Get("provider"), q.Get("model"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, priceListResp{Items: items, Total: len(items)})
}

func (h *Handler) priceCreate(w http.ResponseWriter, r *http.Request) {
	caller, ok := h.priceAdmin(w, r)
	if !ok {
		auditPrice(r, caller, "create", 0, nil, gateReason(r))
		return
	}
	p, err := decodePrice(r)
	if err != nil {
		auditPrice(r, caller, "create", 0, nil, err)
		writeErr(w, err)
		return
	}
	p.CreatedBy = caller.UserID
	if _, err := h.priceSvc.Create(r.Context(), p); err != nil {
		auditPrice(r, caller, "create", 0, p, err)
		writeErr(w, err)
		return
	}
	auditPrice(r, caller, "create", p.ID, p, nil)
	writeJSON(w, http.StatusOK, p)
}

func (h *Handler) priceUpdate(w http.ResponseWriter, r *http.Request) {
	caller, ok := h.priceAdmin(w, r)
	if !ok {
		auditPrice(r, caller, "update", 0, nil, gateReason(r))
		return
	}
	id, err := priceID(r)
	if err != nil {
		auditPrice(r, caller, "update", 0, nil, err)
		writeErr(w, err)
		return
	}
	// Decode before anything is written: a bad body must not leave a
	// half-replaced row.
	p, err := decodePrice(r)
	if err != nil {
		auditPrice(r, caller, "update", id, nil, err)
		writeErr(w, err)
		return
	}
	if err := h.priceSvc.Update(r.Context(), id, p); err != nil {
		auditPrice(r, caller, "update", id, p, err)
		writeErr(w, err)
		return
	}
	auditPrice(r, caller, "update", id, p, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (h *Handler) priceDelete(w http.ResponseWriter, r *http.Request) {
	caller, ok := h.priceAdmin(w, r)
	if !ok {
		auditPrice(r, caller, "delete", 0, nil, gateReason(r))
		return
	}
	id, err := priceID(r)
	if err != nil {
		auditPrice(r, caller, "delete", 0, nil, err)
		writeErr(w, err)
		return
	}
	if err := h.priceSvc.Delete(r.Context(), id); err != nil {
		auditPrice(r, caller, "delete", id, nil, err)
		writeErr(w, err)
		return
	}
	auditPrice(r, caller, "delete", id, nil, nil)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

// priceID parses the {id} path parameter.
func priceID(r *http.Request) (uint64, error) {
	id, err := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		return 0, errors.Join(errs.ErrInvalid, errors.New("id must be a positive integer"))
	}
	return id, nil
}

// gateReason names why the gate refused, for the audit row. The gate has
// already written the HTTP response.
func gateReason(r *http.Request) error {
	if _, ok := callerFromCtx(r.Context()); !ok {
		return errs.ErrUnauthorized
	}
	return errs.ErrForbidden
}

// auditPrice stages one audit row on the request's slot; the audit
// middleware emits it after the handler returns (no slot = no-op). WHO
// comes from the caller, WHAT from the verb and the price row, HOW IT
// WENT from err. The payload carries the row's fields so a bill can be
// reconciled against the price that was live without joining back to a
// row that may since have been deleted. There is no credential on this
// table, so none to redact.
func auditPrice(r *http.Request, caller svc.Caller, verb string, id uint64, p *model.PriceTable, err error) {
	ev := auditport.Event{
		UserID:       uint64Ptr(caller.UserID),
		Action:       auditport.ActionAIPriceChange,
		ResourceType: auditport.ResourceAIPriceTable,
		ResourceID:   strconv.FormatUint(id, 10),
		Status:       auditport.StatusSuccess,
		ErrorCode:    "ai_price_change",
	}
	if err != nil {
		ev.Status = auditport.StatusFailure
		if errors.Is(err, errs.ErrUnauthorized) || errors.Is(err, errs.ErrForbidden) {
			ev.Status = auditport.StatusDenied
		}
		ev.ErrorMessage = err.Error()
	}
	payload := map[string]any{"verb": verb}
	if p != nil {
		payload["provider_id"] = p.ProviderID
		payload["model"] = p.Model
		payload["window_key"] = p.WindowKey
		payload["input_price"] = p.InputPrice
		payload["output_price"] = p.OutputPrice
		payload["cache_read_price"] = p.CacheReadPrice
		payload["cache_write_price"] = p.CacheWritePrice
		payload["currency"] = p.Currency
		payload["discount_multiplier"] = p.DiscountMultiplier
		payload["effective_from"] = p.EffectiveFrom.Format(time.RFC3339)
		if p.EffectiveTo != nil {
			payload["effective_to"] = p.EffectiveTo.Format(time.RFC3339)
		}
		payload["enabled"] = p.Enabled
	}
	ev.Payload = payload
	auditport.SetAuditEvent(r, ev)
}
