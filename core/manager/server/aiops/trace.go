// trace.go — the session audit timeline HTTP surface (ai-session-audit
// tasks 3.1 / 3.2).
//
// Two routes, mounted by Handler.Register (same chi.Router the rest of
// the aiops surface uses — no main.go involvement):
//
//	GET /v1/chat/sessions/{id}/trace              → h.sessionTrace
//	GET /v1/chat/sessions/{id}/trace/dumps/{mid}  → h.sessionTraceDump
//
// The paths follow the existing /v1/chat/sessions family (the SPA
// client calls /api/v1/chat/sessions/{id}/trace after nginx's /api
// strip). Ownership semantics match the family: non-owner, non-admin
// callers get 404, never 403.
//
// The dump route carries the three gates of spec "dump 读取需要特权与
// 审计": admin role, capture flag on, audit log per read. The audit row
// is written through the request's audit slot (auditport.SetAuditEvent)
// — the same throat chatdiagnose uses (decision 272's Sink port), so a
// read lands in the HLD-010 chain without this package importing the
// ledger.
package aiops

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	auditport "github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tenantctx"
	svc "github.com/vincent-wuhan/opskeeper/core/manager/service/aiops"
)

// sessionTrace backs GET /v1/chat/sessions/{id}/trace.
//
// Authorization is entirely in the service's GetSession (owner or
// admin, others ErrNotFound → 404) — the handler only funnels the
// caller through.
func (h *Handler) sessionTrace(w http.ResponseWriter, r *http.Request) {
	if h.traceSvc == nil {
		writeErr(w, errs.ErrNotWiredYet)
		return
	}
	caller, ok := callerFromCtx(r.Context())
	if !ok {
		writeErr(w, errs.ErrUnauthorized)
		return
	}
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	trace, err := h.traceSvc.SessionTrace(r.Context(), caller, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, trace)
}

// sessionTraceDump backs GET /v1/chat/sessions/{id}/trace/dumps/{message_id}.
//
// Gates, in order:
//  1. authed caller (401 without one);
//  2. service-side session visibility + admin + flag + seam
//     (ReadCallDump answers 404 for every closed gate — see its comment
//     for why non-admin is 404 and not 403);
//  3. the audit row, written on every outcome: a denied or failed read
//     is exactly the attempt an investigator asks about first, so the
//     "谁在什么时候读过这条 dump" question keeps its answer even when
//     the read itself was refused.
//
// 404 never distinguishes flag-off from row-missing (spec: 不暴露存在性).
func (h *Handler) sessionTraceDump(w http.ResponseWriter, r *http.Request) {
	if h.traceSvc == nil {
		writeErr(w, errs.ErrNotWiredYet)
		return
	}
	caller, ok := callerFromCtx(r.Context())
	if !ok {
		writeErr(w, errs.ErrUnauthorized)
		return
	}
	id, err := parseID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	messageID := chi.URLParam(r, "message_id")
	if messageID == "" {
		writeErr(w, errs.ErrNotFound)
		return
	}

	view, err := h.traceSvc.ReadCallDump(r.Context(), caller, id, messageID)
	if err != nil {
		h.auditDumpRead(r, caller, id, messageID, outcomeOf(err))
		writeErr(w, err)
		return
	}
	h.auditDumpRead(r, caller, id, messageID, dumpAuditOutcome{
		Status: auditport.StatusSuccess,
	})
	writeJSON(w, http.StatusOK, view)
}

// dumpAuditOutcome is what one dump read attempt turned into.
type dumpAuditOutcome struct {
	Status string
	Detail string
}

// outcomeOf buckets a ReadCallDump error into an audit row. 403-shaped
// refusals are StatusDenied (the middleware's own bucket); everything
// else is a failure carrying the error text (truncated downstream by
// the usecase's 512 cap).
func outcomeOf(err error) dumpAuditOutcome {
	if errs.HTTPStatus(err) == http.StatusForbidden {
		return dumpAuditOutcome{Status: auditport.StatusDenied, Detail: err.Error()}
	}
	return dumpAuditOutcome{Status: auditport.StatusFailure, Detail: err.Error()}
}

// auditDumpRead stages one audit row on the request's slot (the
// middleware emits it after the handler returns; no slot = silently
// skipped, the same no-op contract SetAuditEvent documents).
//
// Action "ai_dump_read" is a new action constant, added to
// core/base/pkg/audit's closed vocabulary. The row carries WHO (UserID
// filled by the middleware from tenantctx), WHAT (session + message
// ids in ResourceID), and HOW IT WENT (status + detail) — it never
// carries payload text.
func (h *Handler) auditDumpRead(r *http.Request, caller svc.Caller, sessionID, messageID string, out dumpAuditOutcome) {
	ev := auditport.Event{
		// The middleware would fill identity from the tenant slot, but
		// only for rows that survive to enrichment; stamping the caller
		// here keeps the row self-contained even in a test router with
		// no enrichment pass.
		UserID:       uint64Ptr(caller.UserID),
		Action:       auditport.ActionAICallDumpRead,
		ResourceType: auditport.ResourceAICallDump,
		ResourceID:   sessionID + "/" + messageID,
		Status:       out.Status,
		ErrorCode:    "ai_dump_read",
		ErrorMessage: out.Detail,
		Payload: map[string]any{
			"session_id": sessionID,
			"message_id": messageID,
		},
	}
	auditport.SetAuditEvent(r, ev)
}

func uint64Ptr(v uint64) *uint64 { return &v }

// requireAdminTenant is the local admin gate (mirrors crystallized.go's
// requireAdminRole, kept separate so the two surfaces can drift their
// wording without coupling). Used by the trace capabilities block only
// indirectly — the service computes can_read_dump.
func requireAdminTenant(w http.ResponseWriter, r *http.Request) bool {
	t, ok := tenantctx.From(r.Context())
	if !ok {
		writeErr(w, errs.ErrUnauthorized)
		return false
	}
	if t.Role != tenantctx.RoleAdmin {
		writeErr(w, errs.ErrForbidden)
		return false
	}
	return true
}
