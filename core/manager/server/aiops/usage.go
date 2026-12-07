// usage.go — the AI usage ledger query HTTP surface (ai-observability
// task 1.5).
//
// One route, mounted by Handler.Register (no main.go involvement — the
// integrator wires UsageReader into the service, the handler auto-detects
// it, see NewHandler):
//
//	GET /v1/aiops/usage  →  h.usageLedger
//
// Authorization is ADMIN-ONLY (403 for everyone else, 401 without a
// caller). This departs from the trace endpoint's session-owner
// semantics on purpose: the ledger is every caller's cost data across
// sessions, users and gateway consumers — an operations view, not a
// "my session" view. There is no per-session ownership to check, so
// the 404-no-existence-leak rule does not apply; a 403 is the honest
// answer and matches how the rest of the admin surface refuses.
//
// Filters (all query params, all optional; zero = any):
//
//	from, to            RFC3339 time window (required pair; default last 24h)
//	session_id, task_id, incident_id, user_id, agent_role, consumer_key
//	provider, model, route_id, source, status
//	exclude_incomplete  boolean; drops attempts that produced no settled reply
//	                    (coverage.incomplete_count still reports how many were hidden)
//	limit               row cap (default 10000, max 100000)
//
// The aggregates are computed at query time in the service (design D3:
// no projection table). This file only parses, gates and serialises.
package aiops

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	svc "github.com/vincent-wuhan/opskeeper/core/manager/service/aiops"
)

// UsageService is the narrow ledger query contract. Declared apart from
// AIOpsService so the handler can be faked independently, same pattern
// as TraceService. *svc.Service satisfies it structurally.
type UsageService interface {
	// Usage aggregates the ledger rows matching q over the window.
	Usage(ctx context.Context, q svc.UsageQuery) (*svc.UsageReport, error)
}

// usageDefaults: the window when from/to are absent, and the row cap
// (the aggregate is exact over the rows read; the response's truncated
// flag says when the cap bound — see svc.UsageReport).
const (
	usageDefaultWindow = 24 * time.Hour
	usageDefaultLimit  = 10000
	usageMaxLimit      = 100000
)

// usageQuery parses the filter set. The window defaults to the last 24h
// when neither bound is given; a half-given window, an unparseable time,
// from >= to, or an unknown key is ErrInvalid.
func usageQuery(r *http.Request, now time.Time) (svc.UsageQuery, error) {
	vals := r.URL.Query()
	known := map[string]bool{
		"from": true, "to": true, "limit": true,
		"session_id": true, "task_id": true, "incident_id": true, "user_id": true,
		"agent_role": true, "consumer_key": true, "provider": true, "model": true,
		"route_id": true, "source": true, "status": true, "exclude_incomplete": true,
	}
	for k := range vals {
		if !known[k] {
			return svc.UsageQuery{}, errors.Join(errs.ErrInvalid, fmt.Errorf("unknown filter %q", k))
		}
	}
	q := svc.UsageQuery{Limit: usageDefaultLimit}
	fromRaw, toRaw := vals.Get("from"), vals.Get("to")
	switch {
	case fromRaw == "" && toRaw == "":
		q.From, q.To = now.Add(-usageDefaultWindow), now
	case fromRaw == "" || toRaw == "":
		return svc.UsageQuery{}, errors.Join(errs.ErrInvalid, errors.New("from and to must be given together"))
	default:
		from, err := time.Parse(time.RFC3339, fromRaw)
		if err != nil {
			return svc.UsageQuery{}, errors.Join(errs.ErrInvalid, errors.New("from must be RFC3339"))
		}
		to, err := time.Parse(time.RFC3339, toRaw)
		if err != nil {
			return svc.UsageQuery{}, errors.Join(errs.ErrInvalid, errors.New("to must be RFC3339"))
		}
		if !from.Before(to) {
			return svc.UsageQuery{}, errors.Join(errs.ErrInvalid, errors.New("from must be before to"))
		}
		q.From, q.To = from, to
	}
	if raw := vals.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return svc.UsageQuery{}, errors.Join(errs.ErrInvalid, errors.New("limit must be a positive integer"))
		}
		if n > usageMaxLimit {
			n = usageMaxLimit
		}
		q.Limit = n
	}
	q.SessionID = vals.Get("session_id")
	q.TaskID = vals.Get("task_id")
	q.IncidentID = vals.Get("incident_id")
	// user_id is matched as the stored string (the column is varchar,
	// not a numeric FK) — no parsing, the store compares.
	q.UserID = vals.Get("user_id")
	q.AgentRole = vals.Get("agent_role")
	q.ConsumerKey = vals.Get("consumer_key")
	q.ProviderID = vals.Get("provider")
	q.Model = vals.Get("model")
	q.RouteID = vals.Get("route_id")
	q.Source = vals.Get("source")
	q.Status = vals.Get("status")
	// exclude_incomplete is a boolean flag: "1"/"true" (case-insensitive)
	// turns it on, anything else (including absence) leaves it off.
	switch raw := vals.Get("exclude_incomplete"); raw {
	case "", "0", "false", "FALSE", "False":
	default:
		if b, err := strconv.ParseBool(raw); err == nil && b {
			q.ExcludeIncomplete = true
		} else {
			return svc.UsageQuery{}, errors.Join(errs.ErrInvalid, errors.New("exclude_incomplete must be a boolean"))
		}
	}
	return q, nil
}

// usageLedger backs GET /v1/aiops/usage.
//
// Gates, in order:
//  1. ledger port wired (501 — the trace routes' nil → 501 precedent);
//  2. authed caller (401);
//  3. admin role (403 — see the file comment for why not 404);
//  4. query well-formed (400).
func (h *Handler) usageLedger(w http.ResponseWriter, r *http.Request) {
	if h.usageSvc == nil {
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
	q, err := usageQuery(r, time.Now())
	if err != nil {
		writeErr(w, err)
		return
	}
	report, err := h.usageSvc.Usage(r.Context(), q)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}
