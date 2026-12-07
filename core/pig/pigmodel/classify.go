// classify.go — the closed five-way error classification the AI usage
// ledger buckets provider failures by (open-webui-adopt-quick; adopted
// from open-webui's events.py:1323-1334 semantics).
//
// It lives in pigmodel, not pigai, on purpose: pigai is aliases only —
// the package's own doc forbids functions there, because every alias is
// a claim that PiG's shape IS OpsKeeper's shape, and "how we classify an
// upstream failure" is an OpsKeeper decision PiG has no opinion on. This
// file is pure: no PiG error type is imported, only the status code and
// the code/message text a caller already extracted, so the manager module
// can call it and stay inside the one-module PiG boundary.
package pigmodel

import "strings"

// The five error classes. The set is CLOSED: an operator buckets a
// provider by these five, and a sixth is a schema migration, not a
// string anyone makes up at a call site.
const (
	// ErrorClassModelNotFound — HTTP 404 whose code/message names a
	// missing model (OpenAI's `model_not_found`); the catalog's alias
	// resolution missed, which is fixable on our side.
	ErrorClassModelNotFound = "model_not_found"
	// ErrorClassAuthenticationFailed — 401/403: the credential was
	// rejected or lacks the scope.
	ErrorClassAuthenticationFailed = "authentication_failed"
	// ErrorClassRateLimited — 429.
	ErrorClassRateLimited = "rate_limited"
	// ErrorClassServerFailed — 5xx: the provider fell over.
	ErrorClassServerFailed = "server_failed"
	// ErrorClassUpstreamError — the closed set's floor: any other
	// upstream failure (4xx that is none of the above, unparseable
	// bodies, transport errors we cannot attribute more finely).
	ErrorClassUpstreamError = "upstream_error"
)

// modelNotFoundWords is the word list a 404 body must name before the
// row reads model_not_found. A bare 404 is a URL problem until the
// provider says which model it did not find — open-webui applies the
// same rule, and without it a wrong endpoint and a wrong alias would be
// indistinguishable in the ledger.
var modelNotFoundWords = []string{
	"model_not_found",
	"model not found",
	"modelnotfound", // camelCase, matched after lower-casing the input
	"does not exist",
	"no such model",
	"unknown model",
	"invalid model",
}

// ClassifyUpstreamError maps one upstream failure to exactly one of the
// five ErrorClass* values.
//
// Precedence (open-webui events.py:1323-1334): model_not_found wins over
// authentication even though 404 sorts after 401 — the word list is the
// more specific signal and only fires on 404; then 401/403
// (authentication_failed), 429 (rate_limited), >=500 (server_failed),
// and everything else — including a 404 without a model word and a
// status we do not recognise — falls to upstream_error. The function is
// total: there is no "unknown" return, the floor IS upstream_error.
//
// statusCode 0 (or any non-HTTP value) means "no status was extracted";
// the message is then still inspected, but only the 404 word list needs
// it, and that is gated on the status, so a status-less error classifies
// as upstream_error. That is the honest answer: without a status the
// failure is not attributable to any of the four specific classes.
func ClassifyUpstreamError(statusCode int, errorCodeOrMessage string) string {
	s := strings.ToLower(errorCodeOrMessage)
	switch {
	case statusCode == 404 && containsAny(s, modelNotFoundWords):
		return ErrorClassModelNotFound
	case statusCode == 401 || statusCode == 403:
		return ErrorClassAuthenticationFailed
	case statusCode == 429:
		return ErrorClassRateLimited
	case statusCode >= 500 && statusCode <= 599:
		return ErrorClassServerFailed
	default:
		return ErrorClassUpstreamError
	}
}

// containsAny reports whether s carries any of the words. Both sides are
// already lower-cased by the caller's normalization of s and the table
// above.
func containsAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}
