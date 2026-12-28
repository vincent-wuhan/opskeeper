// usage_report.go — the gateway usage write endpoint (ai-observability
// 5.2): POST /v1/aiops/usage/report.
//
// The protocol is push, not poll: 5.1 established there is no gateway
// data plane in this deployment to read usage from (the repo's
// `higress-console` is a consumer-resolver control plane, not a usage
// data plane, and no Higress gateway is deployed), so the gateway
// reports each settled call here instead.
//
// Authorization is the service token the auth middleware injects
// (OPSKEEPER_GATEWAY_USAGE_TOKEN → a viewer identity with the
// gateway's service email). The handler does NOT accept a console
// session: writing gateway usage rows is a machine's job, and a
// session-holder must not be able to file rows under the higress
// source.
//
// The endpoint is deliberately narrow: the source is fixed by the
// endpoint (higress), the row shape is the ledger's own, and a report
// that does not say who spent or how much is rejected with 400 rather
// than stored as a zero-cost row.
package aiops

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/auth"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tenantctx"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagereport"
)

// usageReport backs POST /v1/aiops/usage/report.
//
// The auth middleware has already admitted the caller: either the
// gateway service token (the intended path) or, when the token env is
// unset, a normal console session — which this handler refuses, because
// only the gateway may file rows under the higress source.
func (h *Handler) usageReport(w http.ResponseWriter, r *http.Request) {
	if h.usageReportSvc == nil {
		writeErr(w, errs.ErrNotWiredYet)
		return
	}
	// The service identity is what distinguishes the gateway from a
	// console session. Without it, refuse: the endpoint is a machine
	// intake, not a user-facing one. The email is read off the tenant
	// slot the auth middleware stamps for the service token.
	t, ok := tenantctx.From(r.Context())
	if !ok {
		writeErr(w, errs.ErrUnauthorized)
		return
	}
	if t.Email != auth.GatewayUsageEmail {
		writeErr(w, errs.ErrForbidden)
		return
	}
	var in usagereport.Report
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeErr(w, errors.Join(errs.ErrInvalid, err))
		return
	}
	n, err := h.usageReportSvc.Report(r.Context(), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"written": n})
}
