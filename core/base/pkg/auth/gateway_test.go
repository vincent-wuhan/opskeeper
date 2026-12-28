package auth

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// TestGatewayUsageTokenPassOpensOnlyTheReportPath — the service token is
// path-exact and POST-only: the read surfaces stay closed to it.
func TestGatewayUsageTokenPassOpensOnlyTheReportPath(t *testing.T) {
	t.Setenv(GatewayUsageTokenEnv, "gw-secret")
	const path = "/api" + GatewayUsageReportPath

	cases := []struct {
		name   string
		method string
		path   string
		token  string
		want   bool
	}{
		{"exact path with token", http.MethodPost, path, "gw-secret", true},
		{"wrong token", http.MethodPost, path, "nope", false},
		{"no token", http.MethodPost, path, "", false},
		{"GET is not the report", http.MethodGet, path, "gw-secret", false},
		{"other path", http.MethodPost, "/api/v1/aiops/usage", "gw-secret", false},
		{"deeper path", http.MethodPost, path + "/extra", "gw-secret", false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.token != "" {
				r.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if got := gatewayServiceTokenPass(r); got != tc.want {
				t.Errorf("gatewayServiceTokenPass = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestGatewayUsageTokenUnsetClosesThePath — an unset env means the
// report path is never opened by this token.
func TestGatewayUsageTokenUnsetClosesThePath(t *testing.T) {
	os.Unsetenv(GatewayUsageTokenEnv)
	r := httptest.NewRequest(http.MethodPost, "/api"+GatewayUsageReportPath, nil)
	r.Header.Set("Authorization", "Bearer anything")
	if gatewayServiceTokenPass(r) {
		t.Error("an unset token env must close the path")
	}
}
