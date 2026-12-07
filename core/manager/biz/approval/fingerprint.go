// fingerprint.go holds the payload fingerprint the approval decision is
// bound to (open-webui-adopt-governance, 指纹联动).
//
// The gap this closes: the inbox executes the stored PayloadJSON, and
// nothing previously tied the approving decision to those exact bytes.
// open-webui stores an approval_fingerprint on the approval state and
// forces approval_changed → pending when it drifts (tool_permissions.py
// 120-130); the shape here is the same rule expressed on the approvals
// row — a fingerprint stamped at decide time, recomputed at execute time,
// and a mismatch voiding the approval rather than running it.
package approval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
)

// canonicalJSON renders v as JSON with object keys sorted recursively, so
// two payloads that differ only in key order fingerprint identically and
// whitespace-only edits do not void a real approval.
func canonicalJSON(v any) string {
	return string(canonicalValue(v))
}

func canonicalValue(v any) []byte {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf := []byte{'{'}
		for i, k := range keys {
			if i > 0 {
				buf = append(buf, ',')
			}
			kb, _ := json.Marshal(k)
			buf = append(buf, kb...)
			buf = append(buf, ':')
			buf = append(buf, canonicalValue(t[k])...)
		}
		return append(buf, '}')
	case []any:
		buf := []byte{'['}
		for i, e := range t {
			if i > 0 {
				buf = append(buf, ',')
			}
			buf = append(buf, canonicalValue(e)...)
		}
		return append(buf, ']')
	default:
		b, err := json.Marshal(t)
		if err != nil {
			// json.Marshal of a single value failing is rare (channels,
			// funcs). Render a deterministic marker rather than an error:
			// a fingerprint that refuses to exist would block the approve
			// path, and the comparison's purpose is drift detection.
			q, _ := json.Marshal(err.Error())
			return []byte(`{"__fingerprint_marshal_error":` + string(q) + `}`)
		}
		return b
	}
}

// PayloadFingerprint is the SHA-256 hex digest over the canonical form of
// the payload JSON. The payload is parsed and re-rendered with sorted keys
// before hashing so that a re-serialization that changed nothing semantic
// does not void an approval; an unparseable payload hashes over its raw
// bytes, where any change at all is drift.
func PayloadFingerprint(payloadJSON string) string {
	var v any
	if err := json.Unmarshal([]byte(payloadJSON), &v); err == nil {
		payloadJSON = canonicalJSON(v)
	}
	sum := sha256.Sum256([]byte(payloadJSON))
	return hex.EncodeToString(sum[:])
}
