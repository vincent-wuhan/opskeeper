package aiops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	auditport "github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tenantctx"
	svc "github.com/vincent-wuhan/opskeeper/core/manager/service/aiops"
)

// fakeSessionStats is the SessionStatsService stand-in.
type fakeSessionStats struct {
	report      *svc.SessionReport
	health      *svc.ProviderHealthReport
	stats       *svc.ProviderStats
	err         error
	sessQuery   svc.SessionQuery
	healthQuery svc.ProviderHealthQuery
	statsID     string
	emitCalls   []svc.HealthTransitionEvent
}

func (f *fakeSessionStats) UsageSessions(_ context.Context, q svc.SessionQuery) (*svc.SessionReport, error) {
	f.sessQuery = q
	return f.report, f.err
}

func (f *fakeSessionStats) ProviderHealth(_ context.Context, q svc.ProviderHealthQuery, emit svc.EmitHealthTransition) (*svc.ProviderHealthReport, error) {
	f.healthQuery = q
	// Mimic the service: one transition per call when the report says so.
	if f.health != nil {
		for _, p := range f.health.Providers {
			if p.Transitioned && emit != nil {
				emit(context.Background(), svc.HealthTransitionEvent{
					ProviderID: p.ProviderID, From: svc.HealthHealthy, To: p.State,
				})
			}
		}
	}
	return f.health, f.err
}

func (f *fakeSessionStats) ProviderStats(_ context.Context, id string, _, _ time.Time) (*svc.ProviderStats, error) {
	f.statsID = id
	return f.stats, f.err
}

func sampleSessionReport() *svc.SessionReport {
	ratio := 0.5
	return &svc.SessionReport{
		From: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC),
		To:   time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC),
		Sessions: []svc.SessionBucket{{
			SessionID: "s1", Turns: 3, Requests: 4,
			Models: []string{"gpt-a"},
		}},
		Unattributed: &svc.UnattributedSummary{Rows: 2, SessionsSeen: 1, Ratio: &ratio},
	}
}

func sampleHealthReport() *svc.ProviderHealthReport {
	since := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	return &svc.ProviderHealthReport{
		From: since, To: since.Add(time.Hour), Window: "1h",
		Providers: []svc.ProviderHealth{
			{ProviderID: "p1", State: svc.HealthDegraded, Requests: 10, Errors: 2,
				ErrorRate: 0.2, P95TotalMs: 4000, Transitioned: true, StateSince: since.Add(time.Hour)},
		},
	}
}

func newStatsHandler(t *testing.T) (*Handler, *fakeSessionStats) {
	t.Helper()
	h := NewHandler(&fakeService{})
	f := &fakeSessionStats{}
	h.SetSessionStatsService(f)
	return h, f
}

func get(t *testing.T, r http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestSessionRoutes_AdminOnly walks the authorization matrix across all
// three routes — the usage.go gate: 401 no caller, 403 non-admin, 200
// admin, and a refused request must not reach the service.
func TestSessionRoutes_AdminOnly(t *testing.T) {
	paths := []string{
		"/v1/aiops/usage/sessions",
		"/v1/aiops/providers/health",
		"/v1/aiops/providers/p1/stats",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			for _, tc := range []struct {
				name   string
				tenant *tenantctx.Tenant
				want   int
			}{
				{"no caller", nil, http.StatusUnauthorized},
				{"plain user", &tenantctx.Tenant{UserID: 7, Role: "user"}, http.StatusForbidden},
				{"viewer", &tenantctx.Tenant{UserID: 8, Role: tenantctx.RoleViewer}, http.StatusForbidden},
				{"admin", &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin}, http.StatusOK},
			} {
				t.Run(tc.name, func(t *testing.T) {
					h, f := newStatsHandler(t)
					f.report, f.health, f.stats = sampleSessionReport(), sampleHealthReport(), &svc.ProviderStats{}
					r := usageRouter(h, tc.tenant)
					w := get(t, r, path)
					if w.Code != tc.want {
						t.Fatalf("code = %d, want %d, body = %s", w.Code, tc.want, w.Body.String())
					}
					if tc.want != http.StatusOK && f.sessQuery.From != (time.Time{}) {
						t.Errorf("refused request reached the service")
					}
				})
			}
		})
	}
}

// TestSessionRoutes_NilSafe501: no SessionStatsService → all three routes
// answer 501 not-wired-yet, even for admins.
func TestSessionRoutes_NilSafe501(t *testing.T) {
	h := NewHandler(&fakeService{})
	r := usageRouter(h, &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin})
	for _, path := range []string{
		"/v1/aiops/usage/sessions",
		"/v1/aiops/providers/health",
		"/v1/aiops/providers/p1/stats",
	} {
		if w := get(t, r, path); w.Code != http.StatusNotImplemented {
			t.Errorf("%s: code = %d, want 501", path, w.Code)
		}
	}
}

// TestSessionsRoute_FiltersAndDefaults pins the query parsing: default
// 24h window, session/source/provider/model passthrough, unknown key 400,
// half window 400.
func TestSessionsRoute_FiltersAndDefaults(t *testing.T) {
	h, f := newStatsHandler(t)
	f.report = sampleSessionReport()
	r := usageRouter(h, &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin})

	w := get(t, r, "/v1/aiops/usage/sessions")
	if w.Code != http.StatusOK {
		t.Fatalf("default query: %d %s", w.Code, w.Body.String())
	}
	if f.sessQuery.Limit != 200 {
		t.Errorf("default limit = %d, want 200", f.sessQuery.Limit)
	}
	if f.sessQuery.From.IsZero() || !f.sessQuery.To.After(f.sessQuery.From) {
		t.Errorf("default window missing")
	}

	from := "2026-12-07T00:00:00Z"
	to := "2026-12-07T01:00:00Z"
	w = get(t, r, "/v1/aiops/usage/sessions?from="+from+"&to="+to+"&session=s1&source=chat&provider=openai&model=gpt-a&limit=5")
	if w.Code != http.StatusOK {
		t.Fatalf("filtered query: %d %s", w.Code, w.Body.String())
	}
	q := f.sessQuery
	if q.Session != "s1" || q.Source != "chat" ||
		q.Provider != "openai" || q.Model != "gpt-a" || q.Limit != 5 {
		t.Errorf("filters = %+v", q)
	}

	for _, bad := range []string{
		"/v1/aiops/usage/sessions?from=" + from,
		"/v1/aiops/usage/sessions?to=" + to,
		"/v1/aiops/usage/sessions?from=bad&to=" + to,
		"/v1/aiops/usage/sessions?from=" + to + "&to=" + from,
		"/v1/aiops/usage/sessions?wat=1",
	} {
		if w := get(t, r, bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s: code = %d, want 400", bad, w.Code)
		}
	}

	// The response body round-trips the DTO field names FE binds.
	w = get(t, r, "/v1/aiops/usage/sessions")
	var body struct {
		Sessions []struct {
			SessionID string   `json:"session_id"`
			Turns     int      `json:"turns"`
			Models    []string `json:"models"`
		} `json:"sessions"`
		Unattributed *struct {
			Rows  int64   `json:"rows"`
			Ratio float64 `json:"ratio"`
		} `json:"unattributed"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Sessions) != 1 || body.Sessions[0].SessionID != "s1" || body.Sessions[0].Turns != 3 {
		t.Errorf("sessions wire = %+v", body.Sessions)
	}
	if body.Unattributed == nil || body.Unattributed.Rows != 2 {
		t.Errorf("unattributed wire = %+v", body.Unattributed)
	}
}

// TestHealthRoute_WindowAndTransitionAudit pins the window parsing and
// the transition audit staging (one row per change, action
// ai_provider_health_transition, resource ai_provider).
func TestHealthRoute_WindowAndTransitionAudit(t *testing.T) {
	h, f := newStatsHandler(t)
	f.health = sampleHealthReport()

	var staged auditport.Event
	base := func(next http.Handler) http.Handler {
		inner := next
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := tenantctx.With(req.Context(), tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin})
			// Slot injection: what the audit middleware does. The staged
			// row is read off the INNER context (the slot lives in the
			// context the handler sees), so the capture runs around the
			// real handler with that context's request.
			ctx = auditport.WithSlot(ctx)
			inner.ServeHTTP(w, req.WithContext(ctx))
			if ev, ok := auditport.GetAuditEvent(req.WithContext(ctx).Context()); ok {
				staged = ev
			}
		})
	}
	r := chi.NewRouter()
	r.Use(base)
	h.Register(r)

	w := get(t, r, "/v1/aiops/providers/health")
	if w.Code != http.StatusOK {
		t.Fatalf("health: %d %s", w.Code, w.Body.String())
	}
	if f.healthQuery.Window != "24h" {
		t.Errorf("default window = %q, want 24h", f.healthQuery.Window)
	}

	// Transition flagged → the staged audit row must exist with the
	// canonical action/resource and the provider id as the resource.
	if staged.Action != auditport.ActionAIProviderHealthTransition {
		t.Errorf("action = %q", staged.Action)
	}
	if staged.ResourceType != auditport.ResourceAIProvider || staged.ResourceID != "p1" {
		t.Errorf("resource = %s/%s", staged.ResourceType, staged.ResourceID)
	}
	if staged.Status != auditport.StatusSuccess {
		t.Errorf("status = %q", staged.Status)
	}
	payload, ok := staged.Payload.(map[string]any)
	if !ok || payload["from_state"] != svc.HealthHealthy || payload["to_state"] != svc.HealthDegraded {
		t.Errorf("payload = %+v", staged.Payload)
	}

	for _, bad := range []string{
		"/v1/aiops/providers/health?window=0s",
		"/v1/aiops/providers/health?window=bogus",
		"/v1/aiops/providers/health?window=9999h",
		"/v1/aiops/providers/health?wat=1",
	} {
		if w := get(t, r, bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s: code = %d, want 400", bad, w.Code)
		}
	}
}

// TestProviderStatsRoute pins the {id} path param and from/to parsing.
func TestProviderStatsRoute(t *testing.T) {
	h, f := newStatsHandler(t)
	f.stats = &svc.ProviderStats{ProviderID: "p1"}
	r := usageRouter(h, &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin})

	w := get(t, r, "/v1/aiops/providers/p1/stats")
	if w.Code != http.StatusOK || f.statsID != "p1" {
		t.Fatalf("code = %d id = %q body = %s", w.Code, f.statsID, w.Body.String())
	}
	w = get(t, r, "/v1/aiops/providers/p1/stats?from=2026-12-07T00:00:00Z&to=2026-12-07T01:00:00Z")
	if w.Code != http.StatusOK {
		t.Errorf("windowed stats: %d %s", w.Code, w.Body.String())
	}
	if w := get(t, r, "/v1/aiops/providers/p1/stats?wat=1"); w.Code != http.StatusBadRequest {
		t.Errorf("unknown param: %d, want 400", w.Code)
	}
}
