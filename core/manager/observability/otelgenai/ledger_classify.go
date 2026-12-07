// ledger_classify.go — the pure helpers behind the ledger double-write:
// error classification, key fingerprinting, attempt timing. They are
// separate from client.go so the decorator body stays about the call.

package otelgenai

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/pig/pigmodel"
)

// Ledger status values. They mirror the ledger row's CHECK constraint;
// the adapter that maps LedgerRecord onto the row is what keeps the two
// in step, and these names are the single spelling this package uses.
const (
	ledgerStatusOK    = "ok"
	ledgerStatusError = "error"
)

// LedgerSessionUnattributed is the session_id written when ctx carried no
// explicit one (D3). Rows are bucketed on purpose so the identity-
// propagation coverage is measurable; they are never guessed from content.
const LedgerSessionUnattributed = "unattributed"

// ledgerKeyFingerprintLen is how many hex chars of the SHA-256 are kept.
// 16 hex = 64 bits: enough to tell two keys apart, and a prefix of a
// high-entropy secret that cannot be walked back to the secret.
const ledgerKeyFingerprintLen = 16

// keyFingerprint returns the stored form of a provider API key: hex
// SHA-256, first 16 chars. Empty in, empty out. The raw key is never
// retained past this call.
func keyFingerprint(rawKey string) string {
	if rawKey == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(rawKey))
	return hex.EncodeToString(sum[:])[:ledgerKeyFingerprintLen]
}

// classifyError maps a provider failure to one of the five closed
// error classes (pigmodel.ErrorClass*: model_not_found |
// authentication_failed | rate_limited | server_failed | upstream_error).
//
// The class set is the open-webui-adopted closed five (see
// pigmodel.ClassifyUpstreamError); the local heuristics that remain are
// the sentinel errors and the StatusCode extraction, which feed the
// pure classifier rather than picking a class themselves. A deadline or
// cancellation is our own giving-up, not an upstream verdict, so it
// lands on the closed set's floor (upstream_error) — the previous
// timeout/canceled labels were an open set, and the ledger's CHECK-free
// error_class column now only ever carries the five.
func classifyError(err error) string {
	if err == nil {
		return ""
	}
	status := 0
	if n, ok := providerStatus(err); ok {
		status = n
	}
	return pigmodel.ClassifyUpstreamError(status, err.Error())
}

// providerStatus pulls the HTTP status out of an error chain. It tries
// the standard library's interface first (any error with a
// StatusCode() int — http.ResponseError wrappers, *url.Error causes),
// then falls back to the "(<digits>)" PiG writes into its formatted
// provider error text.
func providerStatus(err error) (int, bool) {
	var coded interface{ StatusCode() int }
	if errors.As(err, &coded) {
		return coded.StatusCode(), true
	}
	// PiG formats provider errors as "<prefix> (<status>): <message>"
	// (see ai.FormatProviderError). The status is the first 3-digit
	// group in parentheses.
	s := err.Error()
	for i := 0; i+2 < len(s); i++ {
		if s[i] != '(' {
			continue
		}
		j := strings.IndexByte(s[i:], ')')
		if j < 4 {
			continue
		}
		if n, perr := strconv.Atoi(s[i+1 : i+j]); perr == nil && n >= 100 && n <= 599 {
			return n, true
		}
	}
	return 0, false
}

// ms returns the elapsed milliseconds as the pointer the ledger uses,
// so "measured" and "not measured" stay distinct (NULL vs 0).
func ms(d time.Duration) *int64 {
	v := d.Milliseconds()
	return &v
}
