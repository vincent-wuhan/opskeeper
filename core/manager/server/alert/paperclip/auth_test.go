package paperclip

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/auth"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tenantctx"
	alertmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/alert"
	serveralert "github.com/vincent-wuhan/opskeeper/core/manager/server/alert"
	svc "github.com/vincent-wuhan/opskeeper/core/manager/service/alert"
)

// authMiddlewareForTest 返回真实的 core/base/pkg/auth.Middleware，与生产链同一份代码。
// 这样"镜像 token 不能做写操作"的断言测的是真 middleware，不是测试里的复述。
func authMiddlewareForTest(t *testing.T) func(http.Handler) http.Handler {
	t.Helper()
	signer := auth.NewSigner("test-secret-not-a-credential", time.Minute, time.Hour)
	return auth.Middleware(signer)
}

// TestReadOnlyRoutes：本包只注册 GET，没有任何 POST/PUT/PATCH/DELETE 路由。
// 这是契约（只读镜像），不是巧合——用 chi 的 Walk 守着。
func TestReadOnlyRoutes(t *testing.T) {
	h := NewHandler(&fakeLister{}, &fakeReader{}, nil, Config{ConsoleOrigin: testOrigin, Token: testToken})
	r := chi.NewRouter()
	h.Register(r)
	methods := map[string]bool{}
	err := chi.Walk(r, func(method string, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		methods[method+" "+route] = true
		if method != http.MethodGet {
			t.Errorf("non-GET route registered: %s %s (mirror must be read-only)", method, route)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"GET " + routeList, "GET " + routeDetail} {
		if !methods[want] {
			t.Errorf("expected route %q missing", want)
		}
	}
	// 写方法打过去必须是 405（chi 找不到路由）而不是被处理
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, p := range []string{routeList, "/v1/paperclip/incidents/1"} {
			rr := do(t, r, m, p, testToken, nil)
			if rr.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s → %d, want 405", m, p, rr.Code)
			}
		}
	}
}

// TestAuth_Handler：handler 内二次校验。
//
//   - 没配 token → NewHandler 返回 nil（通路关闭，没有路由可打）
//   - 配了、带对的 → 200
//   - 带错的 → 401
//   - 不带 → 401
//   - 带 viewer/user JWT（非 admin）→ 403（镜像不是又一个事件列表页）
//   - 带 admin JWT → 200（既有控制台身份，本来就能读事件）
func TestAuth_Handler(t *testing.T) {
	// 没配 token → handler 不存在
	if NewHandler(&fakeLister{}, &fakeReader{}, nil, Config{ConsoleOrigin: testOrigin}) != nil {
		t.Fatal("NewHandler must return nil when token is empty (path closed)")
	}
	if NewHandler(&fakeLister{}, &fakeReader{}, nil, Config{Token: testToken}) != nil {
		t.Fatal("NewHandler must return nil when console origin is empty (deep links impossible)")
	}
	if NewHandler(&fakeLister{}, &fakeReader{}, nil, Config{ConsoleOrigin: "opskeeper.example.test", Token: testToken}) != nil {
		t.Fatal("NewHandler must return nil when console origin lacks a scheme")
	}

	h := newTestServer(t, &fakeLister{}, &fakeReader{incident: incident(1, "open", firedAt)}, nil, testToken)

	if rr := do(t, h, http.MethodGet, routeList, testToken, nil); rr.Code != http.StatusOK {
		t.Errorf("correct token → %d, want 200", rr.Code)
	}
	if rr := do(t, h, http.MethodGet, routeList, "wrong-token", nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("wrong token → %d, want 401", rr.Code)
	}
	if rr := do(t, h, http.MethodGet, routeList, "", nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("no token → %d, want 401", rr.Code)
	}
	viewer := &tenantctx.Tenant{UserID: 9, Role: tenantctx.RoleViewer}
	if rr := do(t, h, http.MethodGet, routeList, "", viewer); rr.Code != http.StatusForbidden {
		t.Errorf("viewer JWT without mirror token → %d, want 403", rr.Code)
	}
	user := &tenantctx.Tenant{UserID: 9, Role: tenantctx.RoleUser}
	if rr := do(t, h, http.MethodGet, routeList, "", user); rr.Code != http.StatusForbidden {
		t.Errorf("user JWT without mirror token → %d, want 403", rr.Code)
	}
	admin := &tenantctx.Tenant{UserID: 1, Role: tenantctx.RoleAdmin, IsSuperuser: true}
	if rr := do(t, h, http.MethodGet, routeList, "", admin); rr.Code != http.StatusOK {
		t.Errorf("admin JWT → %d, want 200", rr.Code)
	}
	// 详情同样（请求路径要用具体 id，不能传 chi 模板 {id}）
	if rr := do(t, h, http.MethodGet, "/v1/paperclip/incidents/1", testToken, nil); rr.Code != http.StatusOK {
		t.Errorf("correct token on detail → %d, want 200", rr.Code)
	}
}

// testTokenEnv 是 paperclip 只读镜像 token 的 env 名，与 core/base/pkg/auth 的
// paperclipTokenEnv 一致（那里未导出，这里复述同一字面量；测试用 t.Setenv 设它）。
const testTokenEnv = "OPSKEEPER_PAPERCLIP_TOKEN"

// newAPIServer 按 cmd/opskeeper/main.go 的形状搭最小链：mux.Route("/api") 下一个
// 受 auth.Middleware 保护的 Group。这样路径里的 /api 前缀处理与生产完全一致
// （middleware 里的 TrimPrefix("/api") 就是为此）。
func newAPIServer(t *testing.T, register func(chi.Router)) http.Handler {
	t.Helper()
	mux := chi.NewRouter()
	mux.Route("/api", func(api chi.Router) {
		api.Group(func(protected chi.Router) {
			protected.Use(authMiddlewareForTest(t))
			register(protected)
		})
	})
	return mux
}

func getWithMirrorToken(h http.Handler, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func postWithMirrorToken(h http.Handler, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// TestInjectedIdentityCannotWrite：用镜像 token 拿到的身份去打一个现成的写端点，必须被拒。
//
// 这里挂真实的 auth.Middleware，后面放几个探针 handler：只要被调到就说明写操作被放行。
// 镜像 token 的路径白名单不含这些路径 → middleware 不放行 → 走 JWT 校验 → 401。
func TestInjectedIdentityCannotWrite(t *testing.T) {
	t.Setenv(testTokenEnv, testToken)
	h := newAPIServer(t, func(r chi.Router) {
		r.Post("/v1/alerts/incidents/{id}/ack", probe(t, "ack"))
		r.Post("/v1/alerts/incidents/{id}/resolve", probe(t, "resolve"))
		r.Post("/v1/alerts/incidents/{id}/silence", probe(t, "silence"))
		r.Post("/v1/alerts/incidents/{id}/investigation", probe(t, "investigate"))
		r.Post("/v1/hitl/proposals/{id}/decision", probe(t, "walker decision"))
	})

	for _, path := range []string{
		"/api/v1/alerts/incidents/7/ack",
		"/api/v1/alerts/incidents/7/resolve",
		"/api/v1/alerts/incidents/7/silence",
		"/api/v1/alerts/incidents/7/investigation",
		"/api/v1/hitl/proposals/abc/decision",
	} {
		if rr := postWithMirrorToken(h, path); rr.Code != http.StatusUnauthorized {
			t.Errorf("POST %s with mirror token → %d, want 401", path, rr.Code)
		}
	}
}

// TestInjectedIdentityCannotWriteViaRealAlertHandler：用**真实的** server/alert.Handler
// （它有 ack/resolve/silence 写端点，且这些端点本身不查角色、只查 caller 存在）
// 证明：即使镜像身份能到达 handler，也到不了——middleware 在路径那一层就拦住了。
//
// 这一点值得用真实 handler 再证一次，因为 alert 域的写端点对 caller 只做"存在性"
// 检查；如果 middleware 哪天放宽了白名单，只读 viewer 身份就能 ack 事故。
func TestInjectedIdentityCannotWriteViaRealAlertHandler(t *testing.T) {
	t.Setenv(testTokenEnv, testToken)
	ackCalled := false
	alertH := serveralert.NewHandler(&writeProbeService{onAck: func() { ackCalled = true }}, nil, nil)
	h := newAPIServer(t, alertH.Register)
	for _, path := range []string{
		"/api/v1/alerts/incidents/7/ack",
		"/api/v1/alerts/incidents/7/resolve",
		"/api/v1/alerts/incidents/7/silence",
	} {
		if rr := postWithMirrorToken(h, path); rr.Code != http.StatusUnauthorized {
			t.Errorf("POST %s with mirror token → %d, want 401", path, rr.Code)
		}
	}
	if ackCalled {
		t.Fatal("alert write service was reached with the mirror token")
	}
}

// TestMirrorTokenDoesNotUnlockOtherPaths：带对的镜像 token 访问别的 GET 路径 → 不放行。
func TestMirrorTokenDoesNotUnlockOtherPaths(t *testing.T) {
	t.Setenv(testTokenEnv, testToken)
	h := newAPIServer(t, func(r chi.Router) {
		r.Get("/v1/alerts/incidents", probe(t, "alert list"))
		r.Get("/v1/paperclip/incidents/7/events", probe(t, "sub-path under mirror namespace"))
		r.Get("/v1/paperclip/incidents/7x", probe(t, "non-numeric id segment"))
		r.Get("/v1/paperclip/incidentss", probe(t, "prefix sibling"))
		r.Get("/v1/paperclip", probe(t, "namespace root"))
	})
	for _, path := range []string{
		"/api/v1/alerts/incidents",
		"/api/v1/paperclip/incidents/7/events",
		"/api/v1/paperclip/incidents/7x",
		"/api/v1/paperclip/incidentss",
		"/api/v1/paperclip",
	} {
		if rr := getWithMirrorToken(h, path); rr.Code != http.StatusUnauthorized {
			t.Errorf("GET %s with mirror token → %d, want 401", path, rr.Code)
		}
	}
}

// TestMirrorTokenNonGetRejected：白名单路径上的非 GET 也拒绝（middleware 显式查方法）。
//
// 只能对**已注册**的路由断言 401：chi 在方法不匹配且没有注册该方法的路由时，
// 会在中间件之前直接回 405（中间件挂在被匹配的路由上）。生产包只注册 GET，
// 所以 PUT/PATCH 根本到不了 middleware——那一条由 TestReadOnlyRoutes 守（断言 405）。
func TestMirrorTokenNonGetRejected(t *testing.T) {
	t.Setenv(testTokenEnv, testToken)
	h := newAPIServer(t, func(r chi.Router) {
		r.Post(routeList, probe(t, "list via POST"))
		r.Delete(routeDetail, probe(t, "detail via DELETE"))
		r.Put(routeList, probe(t, "list via PUT"))
		r.Patch(routeDetail, probe(t, "detail via PATCH"))
	})
	for _, c := range []struct{ m, p string }{
		{http.MethodPost, "/api" + routeList},
		{http.MethodDelete, "/api/v1/paperclip/incidents/1"},
		{http.MethodPut, "/api" + routeList},
		{http.MethodPatch, "/api/v1/paperclip/incidents/1"},
	} {
		req := httptest.NewRequest(c.m, c.p, nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s with mirror token → %d, want 401", c.m, c.p, rr.Code)
		}
	}
}

// TestMirrorTokenEnvUnset_PathClosed：token 未配置时，带任意 bearer 都不匹配（通路关闭）。
func TestMirrorTokenEnvUnset_PathClosed(t *testing.T) {
	t.Setenv(testTokenEnv, "")
	h := newAPIServer(t, func(r chi.Router) {
		r.Get(routeList, probe(t, "list"))
		r.Get(routeDetail, probe(t, "detail"))
	})
	for _, bearer := range []string{"", "anything", "   "} {
		for _, p := range []string{"/api" + routeList, "/api/v1/paperclip/incidents/1"} {
			req := httptest.NewRequest(http.MethodGet, p, nil)
			if bearer != "" {
				req.Header.Set("Authorization", "Bearer "+bearer)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != http.StatusUnauthorized {
				t.Errorf("GET %s bearer=%q with env unset → %d, want 401", p, bearer, rr.Code)
			}
		}
	}
}

// TestMirrorTokenWhitespaceOnlyEnv_PathClosed：env 是纯空白 → 视为未配置。
func TestMirrorTokenWhitespaceOnlyEnv_PathClosed(t *testing.T) {
	t.Setenv(testTokenEnv, "   ")
	h := newAPIServer(t, func(r chi.Router) { r.Get(routeList, probe(t, "list")) })
	if rr := getWithMirrorToken(h, "/api"+routeList); rr.Code != http.StatusUnauthorized {
		t.Fatalf("whitespace-only env → %d, want 401", rr.Code)
	}
}

// TestInjectedIdentityIsReadOnlyViewer：通过 middleware 后 ctx 里的身份必须是 viewer、
// 无 user、非 superuser——不是 walker 那条注入的 admin/superuser。
func TestInjectedIdentityIsReadOnlyViewer(t *testing.T) {
	t.Setenv(testTokenEnv, testToken)
	var got *tenantctx.Tenant
	h := newAPIServer(t, func(r chi.Router) {
		r.Get(routeList, func(w http.ResponseWriter, r *http.Request) {
			tt, ok := tenantctx.From(r.Context())
			if !ok {
				t.Error("no tenant on context")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			got = &tt
			w.WriteHeader(http.StatusOK)
		})
	})
	if rr := getWithMirrorToken(h, "/api"+routeList); rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if got.Role != tenantctx.RoleViewer {
		t.Errorf("Role = %q, want viewer", got.Role)
	}
	if got.UserID != 0 {
		t.Errorf("UserID = %d, want 0 (no user)", got.UserID)
	}
	if got.IsSuperuser {
		t.Error("IsSuperuser must be false")
	}
	if got.AgentTeams != nil {
		t.Error("AgentTeams identity must not be set")
	}
}

// TestWalkerTokenStillAdmin：回归——walker 那条没被改动，仍注入 admin/superuser，
// 且镜像 token 不能冒充 walker（不同 env）。
func TestWalkerTokenStillAdmin(t *testing.T) {
	t.Setenv(testTokenEnv, testToken)
	t.Setenv("OPSKEEPER_WALKER_TOKEN", "walker-secret-not-a-credential")
	var got *tenantctx.Tenant
	h := newAPIServer(t, func(r chi.Router) {
		r.Post("/v1/hitl/proposals/{id}/decision", func(w http.ResponseWriter, r *http.Request) {
			tt, _ := tenantctx.From(r.Context())
			got = &tt
			w.WriteHeader(http.StatusOK)
		})
	})
	// walker token → admin/superuser
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hitl/proposals/abc/decision", nil)
	req.Header.Set("Authorization", "Bearer walker-secret-not-a-credential")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || got == nil || got.Role != tenantctx.RoleAdmin || !got.IsSuperuser {
		t.Fatalf("walker token should still pass as admin/superuser; got status=%d tenant=%+v", rr.Code, got)
	}
	// 镜像 token 打 walker 端点 → 401
	if rr := postWithMirrorToken(h, "/api/v1/hitl/proposals/abc/decision"); rr.Code != http.StatusUnauthorized {
		t.Fatalf("mirror token on walker endpoint → %d, want 401", rr.Code)
	}
}

func probe(t *testing.T, name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("probe %q reached with mirror token (path=%s) — the token unlocked a path it must not", name, r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}
}

// writeProbeService 只实现 serveralert.IncidentService 的写方法被触达的探测；
// 其余方法返回 ErrNotWiredYet（NewHandler 只需要一个满足接口的值）。
type writeProbeService struct {
	onAck func()
}

var errNotWired = errs.ErrNotWiredYet

func (s *writeProbeService) ListIncidents(context.Context, svc.Caller, svc.IncidentFilter) ([]*svc.Incident, error) {
	return nil, errNotWired
}
func (s *writeProbeService) CountIncidents(context.Context, svc.Caller, svc.IncidentFilter) (int64, error) {
	return 0, errNotWired
}
func (s *writeProbeService) GetIncident(context.Context, svc.Caller, uint64) (*svc.Incident, error) {
	return nil, errNotWired
}
func (s *writeProbeService) AcknowledgeIncident(context.Context, svc.Caller, uint64, svc.IncidentMutationInput) (*svc.Incident, error) {
	s.onAck()
	return nil, errNotWired
}
func (s *writeProbeService) ResolveIncident(context.Context, svc.Caller, uint64, svc.IncidentMutationInput) (*svc.Incident, error) {
	s.onAck()
	return nil, errNotWired
}
func (s *writeProbeService) SilenceIncident(context.Context, svc.Caller, uint64, svc.IncidentSilenceInput) (*svc.Incident, error) {
	s.onAck()
	return nil, errNotWired
}
func (s *writeProbeService) ListIncidentEvents(context.Context, svc.Caller, uint64, int) ([]*svc.Event, error) {
	return nil, errNotWired
}
func (s *writeProbeService) GetIncidentModel(context.Context, svc.Caller, uint64) (*alertmodel.Incident, error) {
	return nil, errNotWired
}
