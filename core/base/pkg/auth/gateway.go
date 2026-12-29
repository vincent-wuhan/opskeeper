package auth

import (
	"crypto/subtle"
	"net/http"
	"os"
	"strings"
)

// OPSKEEPER_GATEWAY_USAGE_TOKEN is the static bearer token the AI gateway
// uses to report its usage into the ledger (ai-observability 5.1/5.2).
//
// Why a separate token rather than the paperclip one: the paperclip token
// buys a READ of the incident mirror, this one buys a WRITE of usage rows.
// Sharing them would widen the blast radius of a leak in either direction,
// and the two are rotated for different reasons.
//
// Why a service token at all: the reporter is a machine (the gateway
// process), not a console session. It carries no manager JWT, so the
// JWT-only path would 401 it. The pass is exact-path and constant-time,
// the same shape as the walker and paperclip service passes.
const GatewayUsageTokenEnv = "OPSKEEPER_GATEWAY_USAGE_TOKEN"

// GatewayUsageEmail labels the reported usage in the ledger's identity
// chain so an operator can tell gateway traffic from console traffic.
const GatewayUsageEmail = "ai-gateway@service"

// GatewayUsageReportPath is the only path the gateway usage token opens.
// The "/api" prefix is stripped before matching, because the manager
// mounts its HTTP surface under /api while the token pass sees the raw
// request path.
const GatewayUsageReportPath = "/v1/aiops/usage/report"

// gatewayServiceTokenPass: OPSKEEPER_GATEWAY_USAGE_TOKEN equals the
// bearer AND the path is exactly the usage-report endpoint → pass.
//
// Constant-time compare; env unset → always false (the path stays
// closed, and the caller falls back to the JWT path).
func gatewayServiceTokenPass(r *http.Request) bool {
	token := strings.TrimSpace(os.Getenv(GatewayUsageTokenEnv))
	if token == "" {
		return false
	}
	if r.Method != http.MethodPost {
		return false
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/api")
	if trimmed != GatewayUsageReportPath {
		return false
	}
	const prefix = "Bearer "
	authHeader := r.Header.Get("Authorization")
	if !strings.HasPrefix(authHeader, prefix) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(authHeader, prefix)), []byte(token)) == 1
}
