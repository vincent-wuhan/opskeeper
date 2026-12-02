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
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tenantctx"
	svc "github.com/vincent-wuhan/opskeeper/core/manager/service/aiops"
)

// fakeTrace implements TraceService.
type fakeTrace struct {
	trace    *svc.Trace
	traceErr error
	dump     *svc.DumpView
	dumpErr  error

	lastTraceCaller svc.Caller
	lastDumpCaller  svc.Caller
	lastSessionID   string
	lastMessageID   string
}

func (f *fakeTrace) SessionTrace(_ context.Context, c svc.Caller, sessionID string) (*svc.Trace, error) {
	f.lastTraceCaller = c
	f.lastSessionID = sessionID
	return f.trace, f.traceErr
}

func (f *fakeTrace) ReadCallDump(_ context.Context, c svc.Caller, sessionID, messageID string) (*svc.DumpView, error) {
	f.lastDumpCaller = c
	f.lastSessionID = sessionID
	f.lastMessageID = messageID
	return f.dump, f.dumpErr
}

// buildTraceRouter mounts the handler with a tenant injected into ctx
// and (when wanted) the audit slot installed, mirroring the production
// middleware order (AuditMiddleware installs the slot before auth).
func buildTraceRouter(h *Handler, tenant tenantctx.Tenant, withAuditSlot bool) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := req.Context()
			if withAuditSlot {
				ctx = auditport.WithSlot(ctx)
			}
			ctx = tenantctx.With(ctx, tenant)
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	h.Register(r)
	return r
}

func sampleTrace() *svc.Trace {
	started := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	ratio := 0.6101694915254237
	wall := int64(3200)
	cost := 0.75
	in := int64(180)
	return &svc.Trace{
		SessionID: "s1",
		Turns: []svc.TraceTurn{
			{
				Seq:       1,
				MessageID: "a1",
				Role:      "assistant",
				Model:     strPtr("gpt-4o"),
				Tokens: &svc.TraceTokens{
					Input: &in, Output: i64Ptr(80), CacheRead: i64Ptr(300),
					CacheWrite: i64Ptr(10), ReportedTotal: i64Ptr(360),
				},
				CostUSD:   f64Ptr(0.5),
				DurationMs: i64Ptr(800),
				StartedAt: &started,
				RequestID: strPtr("req_abc"),
				ToolCalls: []svc.TraceTurnToolCall{
					{ID: "tc1", Name: "cloud_bash", Status: "success", DurationMs: i64Ptr(120)},
				},
				Status: "success",
			},
		},
		Aggregates: svc.TraceAggregates{
			Turns:         1,
			LLMCalls:      1,
			ToolCalls:     1,
			TokensTotal:   &svc.TraceTokens{Input: &in, Output: i64Ptr(80), CacheRead: i64Ptr(300), CacheWrite: i64Ptr(10)},
			CacheHitRatio: &ratio,
			CostTotal:     &cost,
			WallMs:        &wall,
		},
		Children: []svc.TraceChild{
			{SessionID: "k1", Agent: strPtr("incident-investigator"), Title: "RCA", Status: "open"},
		},
		Capabilities: svc.TraceCapabilities{DumpEnabled: true, CanReadDump: true},
	}
}

func strPtr(v string) *string                  { return &v }
func i64Ptr(v int64) *int64                    { return &v }
func f64Ptr(v float64) *float64                { return &v }

// TestTraceRoute_OwnerGetsTimeline walks the happy path and locks the
// wire field names (the FE renders from chatTrace.ts's contract).
func TestTraceRoute_OwnerGetsTimeline(t *testing.T) {
	f := &fakeTrace{trace: sampleTrace()}
	h := NewHandler(&fakeService{})
	h.SetTraceService(f)
	r := buildTraceRouter(h, tenantctx.Tenant{UserID: 7, Role: "user"}, false)

	req := httptest.NewRequest(http.MethodGet, "/v1/chat/sessions/s1/trace", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body = %s", w.Code, w.Body.String())
	}
	if f.lastTraceCaller.UserID != 7 || f.lastSessionID != "s1" {
		t.Errorf("caller/session = %+v/%q", f.lastTraceCaller, f.lastSessionID)
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{"session_id", "turns", "aggregates", "children", "capabilities"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("response missing key %q", key)
		}
	}
	turns, _ := raw["turns"].([]any)
	if len(turns) != 1 {
		t.Fatalf("turns = %d, want 1", len(turns))
	}
	turn, _ := turns[0].(map[string]any)
	for _, key := range []string{"seq", "message_id", "role", "model", "tokens", "cost_usd", "duration_ms", "started_at", "request_id", "tool_calls", "status"} {
		if _, ok := turn[key]; !ok {
			t.Errorf("turn missing key %q", key)
		}
	}
	tokens, _ := turn["tokens"].(map[string]any)
	for _, key := range []string{"input", "output", "cache_read", "cache_write", "reported_total"} {
		if _, ok := tokens[key]; !ok {
			t.Errorf("tokens missing key %q", key)
		}
	}
	agg, _ := raw["aggregates"].(map[string]any)
	for _, key := range []string{"turns", "llm_calls", "tool_calls", "tokens_total", "cache_hit_ratio", "cost_total", "wall_ms"} {
		if _, ok := agg[key]; !ok {
			t.Errorf("aggregates missing key %q", key)
		}
	}
	caps, _ := raw["capabilities"].(map[string]any)
	if caps["dump_enabled"] != true || caps["can_read_dump"] != true {
		t.Errorf("capabilities = %+v", caps)
	}
}

// TestTraceRoute_NotFoundFromService: ownership miss surfaces as 404
// (the family's no-leak semantics).
func TestTraceRoute_NotFoundFromService(t *testing.T) {
	f := &fakeTrace{traceErr: errs.ErrNotFound}
	h := NewHandler(&fakeService{})
	h.SetTraceService(f)
	r := buildTraceRouter(h, tenantctx.Tenant{UserID: 99, Role: "user"}, false)

	req := httptest.NewRequest(http.MethodGet, "/v1/chat/sessions/s1/trace", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404", w.Code)
	}
}

// TestTraceRoute_Unauthenticated: no tenant in ctx → 401.
func TestTraceRoute_Unauthenticated(t *testing.T) {
	f := &fakeTrace{trace: sampleTrace()}
	h := NewHandler(&fakeService{})
	h.SetTraceService(f)
	router := chi.NewRouter()
	h.Register(router)

	req := httptest.NewRequest(http.MethodGet, "/v1/chat/sessions/s1/trace", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d, want 401", w.Code)
	}
}

// TestTraceRoute_NilTraceService501: a handler built against a service
// that predates the audit wave answers 501, not a panic.
func TestTraceRoute_NilTraceService501(t *testing.T) {
	h := NewHandler(&fakeService{})
	// Simulate an old service: clear the auto-wired trace surface.
	h.SetTraceService(nil)
	r := buildTraceRouter(h, tenantctx.Tenant{UserID: 7, Role: "user"}, false)

	req := httptest.NewRequest(http.MethodGet, "/v1/chat/sessions/s1/trace", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("code = %d, want 501", w.Code)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/v1/chat/sessions/s1/trace/dumps/m1", nil)
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusNotImplemented {
		t.Fatalf("dump code = %d, want 501", w2.Code)
	}
}

// TestDumpRoute_AdminReadsAndAudits: admin + flag on → 200 + audit row
// staged on the request slot.
func TestDumpRoute_AdminReadsAndAudits(t *testing.T) {
	f := &fakeTrace{dump: &svc.DumpView{
		DumpID: "d1", SessionID: "s1", Provider: "openai", Model: "gpt-4o",
		Payload: strPtr(`{"model":"gpt-4o"}`), PayloadSha256: "abc",
		// dumpViewOf (the real projector) always sets transport_meta; the
		// fake mirrors that so the wire assertion below sees the key.
		TransportMeta: &svc.DumpTransportMeta{Method: "POST", URL: "https://api.example.com/v1/chat/completions"},
	}}
	h := NewHandler(&fakeService{})
	h.SetTraceService(f)

	w, req := serveKeepingRequest(h, "/v1/chat/sessions/s1/trace/dumps/a1",
		tenantctx.Tenant{UserID: 1, Role: "admin"})

	if w.Code != http.StatusOK {
		t.Fatalf("code = %d, body = %s", w.Code, w.Body.String())
	}
	if f.lastDumpCaller.UserID != 1 || f.lastMessageID != "a1" {
		t.Errorf("caller/message = %+v/%q", f.lastDumpCaller, f.lastMessageID)
	}
	var view map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{"dump_id", "session_id", "provider", "model", "transport_meta", "payload", "payload_sha256"} {
		if _, ok := view[key]; !ok {
			t.Errorf("dump view missing key %q", key)
		}
	}
	if _, ok := auditport.GetAuditEvent(req.Context()); !ok {
		t.Error("successful admin read staged no audit row")
	}
}

// serveKeepingRequest drives one request through h.Register while
// keeping the *http.Request the handler saw — the audit slot lives on
// that request's context, and httptest.NewRecorder's request is
// consumed by ServeHTTP, so the round trip is rebuilt here to expose
// it for slot inspection.
func serveKeepingRequest(h *Handler, target string, tenant tenantctx.Tenant) (*httptest.ResponseRecorder, *http.Request) {
	r := chi.NewRouter()
	var seen *http.Request
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := auditport.WithSlot(req.Context())
			ctx = tenantctx.With(ctx, tenant)
			seen = req.WithContext(ctx)
			next.ServeHTTP(w, seen)
		})
	})
	h.Register(r)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	return w, seen
}

// TestDumpRoute_AuditRowOnSuccess verifies the row's action, resource
// and status for a successful admin read.
func TestDumpRoute_AuditRowOnSuccess(t *testing.T) {
	f := &fakeTrace{dump: &svc.DumpView{DumpID: "d1", SessionID: "s1", PayloadSha256: "abc"}}
	h := NewHandler(&fakeService{})
	h.SetTraceService(f)

	w, req := serveKeepingRequest(h, "/v1/chat/sessions/s1/trace/dumps/a1",
		tenantctx.Tenant{UserID: 1, Role: "admin"})
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d", w.Code)
	}
	ev, ok := auditport.GetAuditEvent(req.Context())
	if !ok {
		t.Fatal("no audit event staged on the request slot")
	}
	if ev.Action != auditport.ActionAICallDumpRead {
		t.Errorf("action = %q, want %q", ev.Action, auditport.ActionAICallDumpRead)
	}
	if ev.ResourceType != auditport.ResourceAICallDump {
		t.Errorf("resource_type = %q", ev.ResourceType)
	}
	if ev.ResourceID != "s1/a1" {
		t.Errorf("resource_id = %q, want s1/a1", ev.ResourceID)
	}
	if ev.Status != auditport.StatusSuccess {
		t.Errorf("status = %q, want success", ev.Status)
	}
	if ev.UserID == nil || *ev.UserID != 1 {
		t.Errorf("user_id = %v, want 1", ev.UserID)
	}
}

// TestDumpRoute_AuditRowOnDenied: a refused read still leaves a row
// (denied status) — the attempt is the thing an investigator asks
// about.
func TestDumpRoute_AuditRowOnDenied(t *testing.T) {
	f := &fakeTrace{dumpErr: errs.ErrForbidden}
	h := NewHandler(&fakeService{})
	h.SetTraceService(f)

	w, req := serveKeepingRequest(h, "/v1/chat/sessions/s1/trace/dumps/a1",
		tenantctx.Tenant{UserID: 7, Role: "user"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("code = %d, want 403", w.Code)
	}
	ev, ok := auditport.GetAuditEvent(req.Context())
	if !ok {
		t.Fatal("denied read produced no audit row")
	}
	if ev.Status != auditport.StatusDenied {
		t.Errorf("status = %q, want denied", ev.Status)
	}
}

// TestDumpRoute_AuditRowOnNotFound: flag-off 404 also stages a failure
// row (without leaking which gate closed — the payload carries only
// ids).
func TestDumpRoute_AuditRowOnNotFound(t *testing.T) {
	f := &fakeTrace{dumpErr: errs.ErrNotFound}
	h := NewHandler(&fakeService{})
	h.SetTraceService(f)

	w, req := serveKeepingRequest(h, "/v1/chat/sessions/s1/trace/dumps/a1",
		tenantctx.Tenant{UserID: 1, Role: "admin"})
	if w.Code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404", w.Code)
	}
	ev, ok := auditport.GetAuditEvent(req.Context())
	if !ok {
		t.Fatal("not-found read produced no audit row")
	}
	if ev.Status != auditport.StatusFailure {
		t.Errorf("status = %q, want failure", ev.Status)
	}
}
