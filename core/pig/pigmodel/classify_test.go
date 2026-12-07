package pigmodel

import "testing"

// TestClassifyUpstreamError pins the closed five-way mapping, including
// the boundaries the open-webui semantics turn on: a bare 404 is NOT a
// model_not_found (the word list is required), and a 404 that carries
// "model not found" in prose IS one.
func TestClassifyUpstreamError(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		codeOrMsg string
		want      string
	}{
		{"404 with snake_case code", 404, "model_not_found", ErrorClassModelNotFound},
		{"404 with prose", 404, "The model 'gpt-9' does not exist", ErrorClassModelNotFound},
		{"404 camelCase code", 404, "ModelNotFound", ErrorClassModelNotFound},
		{"404 bare — no model word", 404, "resource not found", ErrorClassUpstreamError},
		{"404 empty body", 404, "", ErrorClassUpstreamError},
		{"401", 401, "invalid api key", ErrorClassAuthenticationFailed},
		{"403", 403, "insufficient_quota", ErrorClassAuthenticationFailed},
		{"429", 429, "rate limit exceeded", ErrorClassRateLimited},
		{"500", 500, "internal error", ErrorClassServerFailed},
		{"599 upper bound", 599, "boom", ErrorClassServerFailed},
		{"600 out of range", 600, "boom", ErrorClassUpstreamError},
		{"400", 400, "bad request", ErrorClassUpstreamError},
		{"no status", 0, "model_not_found", ErrorClassUpstreamError},
		{"no status no message", 0, "", ErrorClassUpstreamError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyUpstreamError(tc.status, tc.codeOrMsg); got != tc.want {
				t.Fatalf("ClassifyUpstreamError(%d, %q) = %q, want %q", tc.status, tc.codeOrMsg, got, tc.want)
			}
		})
	}
}

// The set is closed: every constant is one of the five literals, and no
// caller may invent a sixth (a string anyone forms at a call site would
// rot the operator's bucketing).
func TestErrorClassValuesAreClosed(t *testing.T) {
	allowed := map[string]bool{
		ErrorClassModelNotFound:        true,
		ErrorClassAuthenticationFailed: true,
		ErrorClassRateLimited:          true,
		ErrorClassServerFailed:         true,
		ErrorClassUpstreamError:        true,
	}
	if len(allowed) != 5 {
		t.Fatalf("five distinct classes expected, got %d", len(allowed))
	}
}
