// provider_query.go — the ai-observability session/provider query HTTP
// surface (tasks 2.1 / 3.1 / 3.3 / 3.4).
//
// Three routes, mounted by Handler.Register:
//
//	GET /v1/aiops/usage/sessions          → h.usageSessions
//	GET /v1/aiops/providers/health        → h.providerHealth
//	GET /v1/aiops/providers/{id}/stats    → h.providerStats
//
// All three are ADMIN-ONLY with the usage.go gate order (501 unwired →
// 401 no caller → 403 non-admin → 400 malformed). Authorization reasoning
// is the ledger's: operator-scope cost/health data across every caller's
// sessions, no per-session ownership to check, 403 is the honest answer.
//
// The service contract is the narrow SessionStatsService interface —
// declared apart from UsageService so each surface fakes independently;
// *svc.Service satisfies it structurally once its ports are wired.
package aiops

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	auditport "github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	svc "github.com/vincent-wuhan/opskeeper/core/manager/service/aiops"
)

// SessionStatsService is the session/provider query contract
// (task 2.1 / 3.1 / 3.3 / 3.4). *svc.Service satisfies it structurally.
type SessionStatsService interface {
	// UsageSessions aggregates the ledger into the session projection.
	UsageSessions(ctx context.Context, q svc.SessionQuery) (*svc.SessionReport, error)
	// ProviderHealth aggregates + classifies provider health; emit is
	// the request-scoped audit sink (nil = no transition rows).
	ProviderHealth(ctx context.Context, q svc.ProviderHealthQuery, emit svc.EmitHealthTransition) (*svc.ProviderHealthReport, error)
	// ProviderStats is one provider's latency/error decomposition.
	ProviderStats(ctx context.Context, providerID string, from, to time.Time) (*svc.ProviderStats, error)
}

// SetSessionStatsService overrides the session/provider surface. Used by
// tests to inject an independent fake; nil clears the wiring (the routes
// then answer 501).
func (h *Handler) SetSessionStatsService(s SessionStatsService) { h.sessionStatsSvc = s }

// sessionDefaultWindow is the window when from/to are absent (same 24h
// the ledger route defaults to).
const sessionDefaultWindow = 24 * time.Hour

// sessionsQuery parses GET /v1/aiops/usage/sessions filters. Same shape
// rules as usageQuery: paired RFC3339 window (default last 24h), unknown
// key = ErrInvalid.
func sessionsQuery(r *http.Request, now time.Time) (svc.SessionQuery, error) {
	vals := r.URL.Query()
	known := map[string]bool{
		"from": true, "to": true, "limit": true,
		"session": true, "source": true, "provider": true, "model": true,
	}
	for k := range vals {
		if !known[k] {
			return svc.SessionQuery{}, errors.Join(errs.ErrInvalid, fmt.Errorf("unknown filter %q", k))
		}
	}
	q := svc.SessionQuery{Limit: 200}
	fromRaw, toRaw := vals.Get("from"), vals.Get("to")
	switch {
	case fromRaw == "" && toRaw == "":
		q.From, q.To = now.Add(-sessionDefaultWindow), now
	case fromRaw == "" || toRaw == "":
		return svc.SessionQuery{}, errors.Join(errs.ErrInvalid, errors.New("from and to must be given together"))
	default:
		from, err := time.Parse(time.RFC3339, fromRaw)
		if err != nil {
			return svc.SessionQuery{}, errors.Join(errs.ErrInvalid, errors.New("from must be RFC3339"))
		}
		to, err := time.Parse(time.RFC3339, toRaw)
		if err != nil {
			return svc.SessionQuery{}, errors.Join(errs.ErrInvalid, errors.New("to must be RFC3339"))
		}
		if !from.Before(to) {
			return svc.SessionQuery{}, errors.Join(errs.ErrInvalid, errors.New("from must be before to"))
		}
		q.From, q.To = from, to
	}
	if raw := vals.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return svc.SessionQuery{}, errors.Join(errs.ErrInvalid, errors.New("limit must be a positive integer"))
		}
		if n > 2000 {
			n = 2000
		}
		q.Limit = n
	}
	q.Session = vals.Get("session")
	q.Source = vals.Get("source")
	q.Provider = vals.Get("provider")
	q.Model = vals.Get("model")
	return q, nil
}

// usageSessions backs GET /v1/aiops/usage/sessions (task 2.1). Gates in
// the usage.go order.
func (h *Handler) usageSessions(w http.ResponseWriter, r *http.Request) {
	if h.sessionStatsSvc == nil {
		writeErr(w, errs.ErrNotWiredYet)
		return
	}
	caller, ok := callerFromCtx(r.Context())
	if !ok {
		writeErr(w, errs.ErrUnauthorized)
		return
	}
	if !caller.IsAdmin() {
		writeErr(w, errs.ErrForbidden)
		return
	}
	q, err := sessionsQuery(r, time.Now())
	if err != nil {
		writeErr(w, err)
		return
	}
	report, err := h.sessionStatsSvc.UsageSessions(r.Context(), q)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// healthWindowBounds resolves the sliding window for the health route:
// window=24h (default) or an explicit from/to pair (both override the
// window when given).
func healthWindowBounds(r *http.Request, now time.Time) (from, to time.Time, window string, err error) {
	vals := r.URL.Query()
	known := map[string]bool{"from": true, "to": true, "window": true}
	for k := range vals {
		if !known[k] {
			return time.Time{}, time.Time{}, "", errors.Join(errs.ErrInvalid, fmt.Errorf("unknown filter %q", k))
		}
	}
	window = vals.Get("window")
	if window == "" {
		window = "24h"
	}
	dur, perr := time.ParseDuration(window)
	if perr != nil || dur <= 0 {
		return time.Time{}, time.Time{}, "", errors.Join(errs.ErrInvalid, errors.New("window must be a positive duration (e.g. 24h)"))
	}
	if dur > 30*24*time.Hour {
		return time.Time{}, time.Time{}, "", errors.Join(errs.ErrInvalid, errors.New("window must be at most 720h (30d)"))
	}
	from, to = now.Add(-dur), now
	if raw := vals.Get("from"); raw != "" {
		from, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, time.Time{}, "", errors.Join(errs.ErrInvalid, errors.New("from must be RFC3339"))
		}
	}
	if raw := vals.Get("to"); raw != "" {
		to, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, time.Time{}, "", errors.Join(errs.ErrInvalid, errors.New("to must be RFC3339"))
		}
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, "", errors.Join(errs.ErrInvalid, errors.New("from must be before to"))
	}
	return from, to, window, nil
}

// providerHealth backs GET /v1/aiops/providers/health (task 3.1).
// The audit emit is wired through the request's middleware slot
// (auditport.SetAuditEvent) — one row per observed state change, action
// ai_provider_health_transition, provider id as the resource. Rows are
// emitted only when the service observed a transition (the service calls
// emit per change); nil middleware slot = transitions skipped silently,
// the dump-read precedent.
func (h *Handler) providerHealth(w http.ResponseWriter, r *http.Request) {
	if h.sessionStatsSvc == nil {
		writeErr(w, errs.ErrNotWiredYet)
		return
	}
	caller, ok := callerFromCtx(r.Context())
	if !ok {
		writeErr(w, errs.ErrUnauthorized)
		return
	}
	if !caller.IsAdmin() {
		writeErr(w, errs.ErrForbidden)
		return
	}
	from, to, window, err := healthWindowBounds(r, time.Now())
	if err != nil {
		writeErr(w, err)
		return
	}
	report, err := h.sessionStatsSvc.ProviderHealth(r.Context(), svc.ProviderHealthQuery{
		From: from, To: to, Window: window,
	}, emitHealthTransitionAudit(r))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}

// emitHealthTransitionAudit returns the emit function that stages one
// audit row per transition on the request's slot (see trace.go's
// auditDumpRead for the staging pattern). Always non-nil; the staging is
// the no-op when no middleware slot exists.
func emitHealthTransitionAudit(r *http.Request) svc.EmitHealthTransition {
	return func(ctx context.Context, ev svc.HealthTransitionEvent) {
		auditport.SetAuditEvent(r, auditport.Event{
			Action:       auditport.ActionAIProviderHealthTransition,
			ResourceType: auditport.ResourceAIProvider,
			ResourceID:   ev.ProviderID,
			Status:       auditport.StatusSuccess,
			ErrorCode:    "provider_health_transition",
			Payload: map[string]any{
				"provider_id":   ev.ProviderID,
				"from_state":    ev.From,
				"to_state":      ev.To,
				"requests":      ev.Requests,
				"errors":        ev.Errors,
				"p95_total_ms":  ev.P95TotalMs,
				"failover_rate": ev.FailoverRate,
			},
		})
	}
}

// providerStats backs GET /v1/aiops/providers/{id}/stats (task 3.3).
// Same gates; the window defaults to 24h via from/to (both optional,
// same pair rules).
func (h *Handler) providerStats(w http.ResponseWriter, r *http.Request) {
	if h.sessionStatsSvc == nil {
		writeErr(w, errs.ErrNotWiredYet)
		return
	}
	caller, ok := callerFromCtx(r.Context())
	if !ok {
		writeErr(w, errs.ErrUnauthorized)
		return
	}
	if !caller.IsAdmin() {
		writeErr(w, errs.ErrForbidden)
		return
	}
	id := chi.URLParam(r, "id")
	if id == "" {
		writeErr(w, errors.Join(errs.ErrInvalid, errors.New("provider id required")))
		return
	}
	vals := r.URL.Query()
	for k := range vals {
		if k != "from" && k != "to" {
			writeErr(w, errors.Join(errs.ErrInvalid, fmt.Errorf("unknown filter %q", k)))
			return
		}
	}
	now := time.Now()
	from, to := now.Add(-sessionDefaultWindow), now
	if raw := vals.Get("from"); raw != "" {
		f, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeErr(w, errors.Join(errs.ErrInvalid, errors.New("from must be RFC3339")))
			return
		}
		from = f
	}
	if raw := vals.Get("to"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeErr(w, errors.Join(errs.ErrInvalid, errors.New("to must be RFC3339")))
			return
		}
		to = t
	}
	if !from.Before(to) {
		writeErr(w, errors.Join(errs.ErrInvalid, errors.New("from must be before to")))
		return
	}
	stats, err := h.sessionStatsSvc.ProviderStats(r.Context(), id, from, to)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}
