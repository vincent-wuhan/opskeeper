package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/tenantctx"
)

func TestMiddlewareVerifiesAgentTeamsServiceToken(t *testing.T) {
	signer := NewSigner("test-secret", time.Minute, time.Hour)
	token, err := signer.SignAgentTeamsService(AgentTeamsServiceClaims{
		TenantID: "tenant-a", Service: "agentteams", Worker: "opskeeper-investigator", Role: "investigator",
		AllowedTools: []string{"loop.investigate"},
	}, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}

	var got tenantctx.Tenant
	handler := Middleware(signer)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		caller, ok := tenantctx.From(r.Context())
		if !ok {
			t.Fatal("authenticated caller missing")
		}
		got = caller
	}))
	request := httptest.NewRequest(http.MethodPost, "/v1/mcp", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	handler.ServeHTTP(httptest.NewRecorder(), request)

	if got.AgentTeams == nil {
		t.Fatal("AgentTeams identity missing from request context")
	}
	if got.UserID != 0 || got.Role != "" || got.IsSuperuser {
		t.Fatalf("service token leaked human identity: %+v", got)
	}
	if got.AgentTeams.TenantID != "tenant-a" || got.AgentTeams.Service != "agentteams" || got.AgentTeams.Worker != "opskeeper-investigator" || got.AgentTeams.Role != "investigator" {
		t.Fatalf("AgentTeams identity = %+v", *got.AgentTeams)
	}
}

func TestMiddlewareRejectsAgentTeamsServiceTokenOutsideMCP(t *testing.T) {
	signer := NewSigner("test-secret", time.Minute, time.Hour)
	token, err := signer.SignAgentTeamsService(AgentTeamsServiceClaims{
		TenantID: "tenant-a", Service: "agentteams", Worker: "opskeeper-investigator", Role: "investigator",
		AllowedTools: []string{"loop.investigate"},
	}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/companies", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	Middleware(signer)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
}

func TestMiddlewareAllowsAgentTeamsServiceTokenOnMountedMCPath(t *testing.T) {
	signer := NewSigner("test-secret", time.Minute, time.Hour)
	token, err := signer.SignAgentTeamsService(AgentTeamsServiceClaims{
		TenantID: "tenant-a", Service: "agentteams", Worker: "opskeeper-investigator", Role: "investigator",
		AllowedTools: []string{"loop.investigate"},
	}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	Middleware(signer)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
}

func TestSignAccessRejectsAgentTeamsServiceClaims(t *testing.T) {
	signer := NewSigner("test-secret", time.Minute, time.Hour)
	_, err := signer.SignAccess(Claims{AgentTeams: &AgentTeamsServiceClaims{
		TenantID: "tenant-a", Service: "agentteams", Worker: "investigator-1", Role: "investigator",
		AllowedTools: []string{"loop.investigate"},
	}})
	if err == nil {
		t.Fatal("SignAccess accepted service claims")
	}
}

func TestMiddlewareRejectsWrongServiceTokenSignature(t *testing.T) {
	signer := NewSigner("trusted-secret", time.Minute, time.Hour)
	forgingSigner := NewSigner("attacker-secret", time.Minute, time.Hour)
	token, err := forgingSigner.SignAccess(Claims{UserID: 77, Role: "user"})
	if err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/mcp", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	Middleware(signer)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want 401", recorder.Code)
	}
}

// ---- OPSKEEPER_PAPERCLIP_TOKEN（只读镜像通路）-----------------------------
//
// 这组测试守的是 middleware 层的三条性质；handler 层的二次校验与"注入身份不能写"
// 在 core/manager/server/alert/paperclip 里用真实 middleware 再证一遍。

func paperclipRequest(method, path, bearer string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	return r
}

// TestMiddlewarePaperclipTokenInjectsReadOnlyViewer：token 等值 + 路径精确 → 放行，
// 且注入的是只读 viewer（无 user、非 superuser、无 AgentTeams 身份）。
func TestMiddlewarePaperclipTokenInjectsReadOnlyViewer(t *testing.T) {
	t.Setenv(paperclipTokenEnv, "mirror-token-not-a-credential")
	signer := NewSigner("test-secret", time.Minute, time.Hour)
	for _, path := range []string{"/api/v1/paperclip/incidents", "/v1/paperclip/incidents", "/api/v1/paperclip/incidents/42"} {
		var got tenantctx.Tenant
		var ok bool
		handler := Middleware(signer)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got, ok = tenantctx.From(r.Context())
		}))
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, paperclipRequest(http.MethodGet, path, "mirror-token-not-a-credential"))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", path, recorder.Code)
		}
		if !ok {
			t.Fatalf("%s: no tenant on context", path)
		}
		if got.Role != tenantctx.RoleViewer || got.UserID != 0 || got.IsSuperuser || got.AgentTeams != nil {
			t.Fatalf("%s: injected identity = %+v, want read-only viewer", path, got)
		}
		if got.Email != paperclipServiceEmail {
			t.Fatalf("%s: email = %q, want service marker %q", path, got.Email, paperclipServiceEmail)
		}
	}
}

// TestMiddlewarePaperclipTokenEnvUnset_IsClosed：env 未配置 → 任何 bearer 都不匹配，
// 走 JWT 校验 → 401。空 token 不能匹配任何请求。
func TestMiddlewarePaperclipTokenEnvUnset_IsClosed(t *testing.T) {
	for _, env := range []string{"", "   "} {
		t.Setenv(paperclipTokenEnv, env)
		signer := NewSigner("test-secret", time.Minute, time.Hour)
		handler := Middleware(signer)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Fatal("handler reached with paperclip token env unset")
		}))
		for _, bearer := range []string{"", "mirror-token-not-a-credential", "   "} {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, paperclipRequest(http.MethodGet, "/api/v1/paperclip/incidents", bearer))
			if recorder.Code != http.StatusUnauthorized {
				t.Errorf("env=%q bearer=%q: status = %d, want 401", env, bearer, recorder.Code)
			}
		}
	}
}

// TestMiddlewarePaperclipTokenPathIsExactNotPrefix：token 对但路径不在白名单 → 不放行（401）。
// 覆盖子路径、前缀兄弟、非数字 id 段、以及 walker 的端点。
func TestMiddlewarePaperclipTokenPathIsExactNotPrefix(t *testing.T) {
	t.Setenv(paperclipTokenEnv, "mirror-token-not-a-credential")
	signer := NewSigner("test-secret", time.Minute, time.Hour)
	handler := Middleware(signer)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler reached on a path the mirror token must not unlock")
	}))
	for _, path := range []string{
		"/api/v1/paperclip/incidents/42/events",
		"/api/v1/paperclip/incidents/42/investigation",
		"/api/v1/paperclip/incidentss",
		"/api/v1/paperclip",
		"/api/v1/paperclip/incidents/4x2",
		"/api/v1/paperclip/incidents/-1",
		"/api/v1/alerts/incidents",
		"/api/v1/hitl/proposals/abc/decision",
		"/api/v1/paperclip/incidents/../secrets",
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, paperclipRequest(http.MethodGet, path, "mirror-token-not-a-credential"))
		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401 (path is not whitelisted)", path, recorder.Code)
		}
	}
}

// TestMiddlewarePaperclipTokenNonGetIsRejected：白名单路径上的非 GET 也不放行。
func TestMiddlewarePaperclipTokenNonGetIsRejected(t *testing.T) {
	t.Setenv(paperclipTokenEnv, "mirror-token-not-a-credential")
	signer := NewSigner("test-secret", time.Minute, time.Hour)
	handler := Middleware(signer)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler reached with non-GET on mirror path")
	}))
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, paperclipRequest(method, "/api/v1/paperclip/incidents", "mirror-token-not-a-credential"))
		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", method, recorder.Code)
		}
	}
}

// TestMiddlewarePaperclipAndWalkerTokensAreIndependent：两个 env 各管各的路径，
// 镜像 token 不能过 walker 端点，walker token 不能过镜像端点，且 walker 仍注入 admin。
func TestMiddlewarePaperclipAndWalkerTokensAreIndependent(t *testing.T) {
	t.Setenv(paperclipTokenEnv, "mirror-token-not-a-credential")
	t.Setenv("OPSKEEPER_WALKER_TOKEN", "walker-token-not-a-credential")
	signer := NewSigner("test-secret", time.Minute, time.Hour)

	var got tenantctx.Tenant
	handler := Middleware(signer)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got, _ = tenantctx.From(r.Context())
	}))
	// walker token → walker 端点：admin/superuser（行为不变）
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, paperclipRequest(http.MethodPost, "/api/v1/hitl/proposals/abc/decision", "walker-token-not-a-credential"))
	if rec.Code != http.StatusOK || got.Role != tenantctx.RoleAdmin || !got.IsSuperuser {
		t.Fatalf("walker token: status=%d tenant=%+v, want 200 admin/superuser", rec.Code, got)
	}
	// walker token → 镜像端点：不放行
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, paperclipRequest(http.MethodGet, "/api/v1/paperclip/incidents", "walker-token-not-a-credential"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("walker token on mirror path: status = %d, want 401", rec.Code)
	}
	// 镜像 token → walker 端点：不放行
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, paperclipRequest(http.MethodPost, "/api/v1/hitl/proposals/abc/decision", "mirror-token-not-a-credential"))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("mirror token on walker path: status = %d, want 401", rec.Code)
	}
}

// TestIsPaperclipMirrorPath：路径判定函数的边界。
func TestIsPaperclipMirrorPath(t *testing.T) {
	for _, c := range []struct {
		path string
		want bool
	}{
		{"/v1/paperclip/incidents", true},
		{"/v1/paperclip/incidents/0", true},
		{"/v1/paperclip/incidents/42", true},
		{"/v1/paperclip/incidents/", false},
		{"/v1/paperclip/incidents/42/events", false},
		{"/v1/paperclip/incidents/42/", false},
		{"/v1/paperclip/incidents/abc", false},
		{"/v1/paperclip/incidents/4x", false},
		{"/v1/paperclip/incidents", true},
		{"/v1/paperclip/incidentss", false},
		{"/v1/paperclip", false},
		{"/v1/alerts/incidents", false},
		{"", false},
	} {
		if got := isPaperclipMirrorPath(c.path); got != c.want {
			t.Errorf("isPaperclipMirrorPath(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}
