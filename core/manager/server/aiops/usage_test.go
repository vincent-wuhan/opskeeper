package aiops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tenantctx"
	svc "github.com/vincent-wuhan/opskeeper/core/manager/service/aiops"
)

// fakeUsage implements UsageService and records the query it was asked.
type fakeUsage struct {
	report *svc.UsageReport
	err    error

	lastQuery svc.UsageQuery
	calls     int
}

func (f *fakeUsage) Usage(_ context.Context, q svc.UsageQuery) (*svc.UsageReport, error) {
	f.lastQuery = q
	f.calls++
	return f.report, f.err
}

func usageRouter(h *Handler, tenant *tenantctx.Tenant) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := req.Context()
			if tenant != nil {
				ctx = tenantctx.With(ctx, *tenant)
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	h.Register(r)
	return r
}

func sampleUsageReport() *svc.UsageReport {
	ratio := 0.25
	cost := 1.5
	return &svc.UsageReport{
		From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		To:   time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		Totals: svc.UsageTotals{
			Requests: 4, Errors: 1, ErrorRate: 0.25,
			Tokens:  &svc.UsageTokens{Input: i64Ptr(100), Output: i64Ptr(40)},
			CostUSD: &cost,
		},
		Coverage: svc.UsageCoverage{Attributed: 3, Unattributed: 1, UnattributedRatio: &ratio},
	}
}

// TestUsageRoute_AdminOnly walks the authorization matrix. Every
// non-admin shape is refused BEFORE the service is touched (the ledger
// is operator-scope cost data; see usage.go's file comment).
func TestUsageRoute_AdminOnly(t *testing.T) {
	cases := []struct {
		name   string
		tenant *tenantctx.Tenant
		want   int
	}{
		{"no caller", nil, http.StatusUnauthorized},
		{"plain user", &tenantctx.Tenant{UserID: 7, Role: "user"}, http.StatusForbidden},
		{"viewer", &tenantctx.Tenant{UserID: 8, Role: tenantctx.RoleViewer}, http.StatusForbidden},
		{"agent role string, not admin", &tenantctx.Tenant{UserID: 9, Role: "agent"}, http.StatusForbidden},
		{"admin", &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin}, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeUsage{report: sampleUsageReport()}
			h := NewHandler(&fakeService{})
			h.SetUsageService(f)
			r := usageRouter(h, tc.tenant)

			req := httptest.NewRequest(http.MethodGet, "/v1/aiops/usage", nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != tc.want {
				t.Fatalf("code = %d, want %d, body = %s", w.Code, tc.want, w.Body.String())
			}
			if tc.want != http.StatusOK && f.calls != 0 {
				t.Errorf("refused request still reached the service (%d calls)", f.calls)
			}
		})
	}
}

// TestUsageRoute_NilSafe501 locks the unwired contract: no UsageService
// → 501 not-wired-yet, for admins too. Mirrors the trace routes.
func TestUsageRoute_NilSafe501(t *testing.T) {
	h := NewHandler(&fakeService{}) // does not implement UsageService
	r := usageRouter(h, &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin})

	req := httptest.NewRequest(http.MethodGet, "/v1/aiops/usage", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusNotImplemented {
		t.Fatalf("code = %d, want 501", w.Code)
	}
	var body errorBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Code != "not-wired-yet" {
		t.Errorf("code = %q, want not-wired-yet", body.Code)
	}
}

// TestUsageRoute_FiltersParsed pins every accepted query key onto the
// UsageQuery the service receives.
func TestUsageRoute_FiltersParsed(t *testing.T) {
	f := &fakeUsage{report: sampleUsageReport()}
	h := NewHandler(&fakeService{})
	h.SetUsageService(f)
	r := usageRouter(h, &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin})

	from := "2026-12-01T00:00:00Z"
	to := "2026-12-02T00:00:00Z"
	url := "/v1/aiops/usage?from=" + from + "&to=" + to +
		"&session_id=s1&task_id=t1&incident_id=i1&user_id=42&agent_role=coordinator" +
		"&consumer_key=ck-9&provider=openai&model=gpt-4o&route_id=rt-1&source=pig&status=error&limit=500"
	req := httptest.NewRequest(http.MethodGet, url, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body = %s", w.Code, w.Body.String())
	}
	q := f.lastQuery
	if !q.From.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || !q.To.Equal(time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("window = %s..%s", q.From, q.To)
	}
	if q.SessionID != "s1" || q.TaskID != "t1" || q.IncidentID != "i1" || q.AgentRole != "coordinator" ||
		q.ConsumerKey != "ck-9" || q.ProviderID != "openai" || q.Model != "gpt-4o" ||
		q.RouteID != "rt-1" || q.Source != "pig" || q.Status != "error" {
		t.Errorf("filters = %+v", q)
	}
	if q.UserID != "42" {
		t.Errorf("user_id = %q, want 42", q.UserID)
	}
	if q.Limit != 500 {
		t.Errorf("limit = %d, want 500", q.Limit)
	}

	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{"from", "to", "filters", "totals", "coverage", "by_provider", "by_model", "by_source", "truncated"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("response missing key %q", key)
		}
	}
	if _, ok := raw["coverage"].(map[string]any)["unattributed_ratio"]; !ok {
		t.Error("coverage missing unattributed_ratio")
	}
}

// TestUsageRoute_WindowDefaultsAndValidation covers the default window
// and the 400 matrix (the service must not be reached on a bad query).
func TestUsageRoute_ExcludeIncompleteFilter(t *testing.T) {
	f := &fakeUsage{report: sampleUsageReport()}
	h := NewHandler(&fakeService{})
	h.SetUsageService(f)
	r := usageRouter(h, &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin})
	from := "2026-12-01T00:00:00Z"
	to := "2026-12-02T00:00:00Z"

	get := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	w := get("/v1/aiops/usage?from=" + from + "&to=" + to + "&exclude_incomplete=true")
	if w.Code != http.StatusOK {
		t.Fatalf("exclude_incomplete=true: code %d, body %s", w.Code, w.Body.String())
	}
	if !f.lastQuery.ExcludeIncomplete {
		t.Error("exclude_incomplete=true did not reach the query")
	}

	f.lastQuery = svc.UsageQuery{}
	get("/v1/aiops/usage?from=" + from + "&to=" + to)
	if f.lastQuery.ExcludeIncomplete {
		t.Error("absent exclude_incomplete must stay false")
	}

	if got := get("/v1/aiops/usage?from=" + from + "&to=" + to + "&exclude_incomplete=banana"); got.Code != http.StatusBadRequest {
		t.Errorf("junk exclude_incomplete: code %d, want 400", got.Code)
	}
}

func TestUsageRoute_WindowDefaultsAndValidation(t *testing.T) {
	before := time.Now()
	f := &fakeUsage{report: sampleUsageReport()}
	h := NewHandler(&fakeService{})
	h.SetUsageService(f)
	r := usageRouter(h, &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin})

	// No window → last 24h.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/aiops/usage", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("default window: code = %d", w.Code)
	}
	if d := f.lastQuery.To.Sub(f.lastQuery.From); d != usageDefaultWindow {
		t.Errorf("default window = %s, want %s", d, usageDefaultWindow)
	}
	if f.lastQuery.From.Before(before.Add(-usageDefaultWindow)) {
		t.Errorf("default from = %s, before request-time minus 24h (%s)", f.lastQuery.From, before)
	}
	if f.lastQuery.Limit != usageDefaultLimit {
		t.Errorf("default limit = %d", f.lastQuery.Limit)
	}

	// Limit clamps to the max.
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/aiops/usage?limit=9999999", nil))
	if f.lastQuery.Limit != usageMaxLimit {
		t.Errorf("clamped limit = %d, want %d", f.lastQuery.Limit, usageMaxLimit)
	}

	bad := []string{
		"from=2026-12-01T00:00:00Z",                         // half window
		"to=2026-12-01T00:00:00Z",                           // half window
		"from=x&to=2026-12-01T00:00:00Z",                    // unparseable
		"from=2026-12-02T00:00:00Z&to=2026-12-01T00:00:00Z", // from >= to
		"limit=0",  // bad limit
		"limit=-3", // bad limit
		"bogus=1",  // unknown filter
	}
	for _, qs := range bad {
		calls := f.calls
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/aiops/usage?"+qs, nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: code = %d, want 400", qs, w.Code)
		}
		if f.calls != calls {
			t.Errorf("%s: invalid query reached the service", qs)
		}
	}
}
