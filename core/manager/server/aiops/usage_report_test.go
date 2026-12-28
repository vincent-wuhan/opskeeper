package aiops

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/auth"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tenantctx"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/usagereport"
)

type fakeReporter struct {
	rows int
	err  error
	last usagereport.Report
}

func (f *fakeReporter) Report(_ context.Context, in usagereport.Report) (int, error) {
	f.last = in
	if f.err != nil {
		return 0, f.err
	}
	f.rows++
	return 1, nil
}

// TestUsageReportRoute_GatewayIdentityOnly — the report endpoint is a
// machine intake: the gateway's service identity is accepted, a console
// session is refused.
func TestUsageReportRoute_GatewayIdentityOnly(t *testing.T) {
	cases := []struct {
		name   string
		tenant *tenantctx.Tenant
		want   int
	}{
		{"gateway service", &tenantctx.Tenant{Role: tenantctx.RoleViewer, Email: auth.GatewayUsageEmail}, http.StatusOK},
		{"console admin", &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin}, http.StatusForbidden},
		{"no caller", nil, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeReporter{}
			h := NewHandler(&fakeService{})
			h.SetUsageReportService(f)
			r := usageRouter(h, tc.tenant)

			body, _ := json.Marshal(usagereport.Report{
				ConsumerKey: "acme", InputTokens: 10, OutputTokens: 5,
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/aiops/usage/report", bytes.NewReader(body))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != tc.want {
				t.Fatalf("code = %d, want %d, body = %s", w.Code, tc.want, w.Body.String())
			}
			if tc.want != http.StatusOK && f.rows != 0 {
				t.Errorf("refused request still wrote a row (%d)", f.rows)
			}
		})
	}
}

// TestUsageReportRoute_NilSafe501 — unwired → 501.
func TestUsageReportRoute_NilSafe501(t *testing.T) {
	h := NewHandler(&fakeService{}) // does not implement UsageReportService
	r := usageRouter(h, &tenantctx.Tenant{Role: tenantctx.RoleViewer, Email: auth.GatewayUsageEmail})

	req := httptest.NewRequest(http.MethodPost, "/v1/aiops/usage/report", bytes.NewReader([]byte(`{}`)))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNotImplemented {
		t.Fatalf("code = %d, want 501", w.Code)
	}
}

// TestUsageReportRoute_RejectsUnknownFields — a report with a field the
// ledger does not know is a caller bug, not a row to guess about.
func TestUsageReportRoute_RejectsUnknownFields(t *testing.T) {
	f := &fakeReporter{}
	h := NewHandler(&fakeService{})
	h.SetUsageReportService(f)
	r := usageRouter(h, &tenantctx.Tenant{Role: tenantctx.RoleViewer, Email: auth.GatewayUsageEmail})

	req := httptest.NewRequest(http.MethodPost, "/v1/aiops/usage/report",
		bytes.NewReader([]byte(`{"consumer_key":"acme","input_tokens":1,"bogus_field":true}`)))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400, body = %s", w.Code, w.Body.String())
	}
	if f.rows != 0 {
		t.Errorf("a rejected report wrote %d rows", f.rows)
	}
}
