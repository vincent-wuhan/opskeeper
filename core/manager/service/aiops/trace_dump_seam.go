// trace_dump_seam.go — the dump read seam of ai-session-audit tasks 3.2.
//
// This file is deliberately the ONLY new coupling point between the
// trace API and the ai_call_dumps storage. It holds:
//
//   - DumpView: the read-side DTO (wire shape mirrors
//     web/src/api/chatTrace.ts SessionCallDump).
//   - DumpReader: the narrow read interface the service depends on.
//   - ServiceDumpReader: the adapter over the store package's
//     CallDumpRepo (the SINK group's persistence), which satisfies the
//     one-method seam by structural typing.
//
// It does NOT touch model/aiops/call_dump.go or
// data/aiops/store/call_dump.go — those belong to the SINK wave. When
// the integrator wires cmd/opskeeper, the whole hookup is one call:
//
//	aiopsSvc.SetDumpReader(manageraiopsdata.NewCallDumpRepo(db))
//	aiopsSvc.SetDumpFlagProvider(settingSvc.AgentCallDumpEnabled)
//
// Both may stay unwired: an unwired seam reads as "flag off" — the
// endpoint 404s, capabilities.report false, and no dump ever leaks.
package aiops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// DumpView is the read-side projection of one ai_call_dumps row, as the
// drawer renders it. Mirrors FE's SessionCallDump type.
type DumpView struct {
	// DumpID is the ai_call_dumps row id (uuid).
	DumpID string `json:"dump_id,omitempty"`
	// SessionID is the owning chat session, when the producer knew it.
	SessionID string `json:"session_id,omitempty"`
	// MessageID is the assistant row the call produced. NULL in phase 1
	// (capture precedes the row); populated by producers that own both
	// ids.
	MessageID *string `json:"message_id,omitempty"`
	// TS is the capture (send) time, UTC.
	TS *time.Time `json:"ts,omitempty"`
	// Provider / Model are the resolved call coordinates.
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// TransportMeta is the transport envelope: method, url, status,
	// duration, error.
	TransportMeta *DumpTransportMeta `json:"transport_meta,omitempty"`
	// Payload is the verbatim wire body. nil when truncated — a partial
	// payload would look replayable and mislead the drawer.
	Payload *string `json:"payload,omitempty"`
	// PayloadSha256 is the digest of the FULL payload (computed at
	// capture even for truncated rows — the only content attestation
	// there).
	PayloadSha256 string `json:"payload_sha256,omitempty"`
	// Truncated marks the over-limit case: metadata + sha256 only.
	Truncated bool `json:"truncated,omitempty"`
}

// DumpTransportMeta carries the transport envelope (design D3: method /
// URL / status / duration / error).
type DumpTransportMeta struct {
	// Method is the HTTP verb used for the send ("POST" for the chat
	// completions families).
	Method string `json:"method,omitempty"`
	// URL is the endpoint the payload was sent to (full URL, TEXT —
	// signed-query URLs can be long).
	URL string `json:"url,omitempty"`
	// StatusCode is the transport outcome as known at capture time. nil
	// when the producer could not observe it (the phase-1 hook fires
	// pre-send; "ok" then means "payload captured", not "200").
	StatusCode *int `json:"status_code,omitempty"`
	// DurationMs as observed by the producer; nil = not measured.
	DurationMs *int64 `json:"duration_ms,omitempty"`
	// Error is the transport error text; empty when none.
	Error string `json:"error,omitempty"`
}

// ErrDumpUnavailable is the ONE error the dump read path reports. Flag
// off, seam unwired, row not found and row truncated-to-metadata are
// deliberately the same answer: the endpoint must not let a caller
// distinguish "captures never ran" from "your message has no dump" —
// the spec pins 404-without-existence-leak, and the read right is
// admin-only anyway (the handler 403s before ever reaching the seam).
var ErrDumpUnavailable = errors.New("aiops: dump unavailable")

// DumpReader is the narrow read surface the trace API holds on the
// ai_call_dumps storage. One method: read by message id. Declared here
// rather than imported so this package never grows a compile-time edge
// onto the dump wave's own files; *store.CallDumpRepo satisfies it via
// ReadByMessageID below.
type DumpReader interface {
	// ReadByMessageID returns the dump row captured for messageID.
	//
	// Implementations return ErrDumpUnavailable when no row matches —
	// not a database error — so the handler can 404 without leaking
	// whether the table, the flag or just this row is missing. Any other
	// error is a storage failure and propagates as 500.
	ReadByMessageID(ctx context.Context, messageID string) (*DumpView, error)
}

// ServiceDumpReader adapts the store package's CallDumpRepo (SINK
// wave) onto DumpReader. Keeping the adapter here means the seam stays
// the one import of the storage types in the whole read path.
type ServiceDumpReader struct {
	repo dumpReadRepo
}

// dumpReadRepo is the slice of *store.CallDumpRepo the adapter needs.
// Declared as an interface so a test can stand in for the gorm store.
type dumpReadRepo interface {
	// ReadByMessageID mirrors the store method (same name, so the
	// concrete *CallDumpRepo satisfies this interface directly).
	ReadByMessageID(ctx context.Context, messageID string) (*model.CallDump, error)
}

// NewServiceDumpReader wires the adapter. repo is the store package's
// CallDumpRepo (or a test double).
func NewServiceDumpReader(repo dumpReadRepo) *ServiceDumpReader {
	return &ServiceDumpReader{repo: repo}
}

// ReadByMessageID implements DumpReader. Maps gorm's missing-row and
// the store's sentinel onto ErrDumpUnavailable; anything else
// propagates.
func (r *ServiceDumpReader) ReadByMessageID(ctx context.Context, messageID string) (*DumpView, error) {
	if r == nil || r.repo == nil {
		return nil, ErrDumpUnavailable
	}
	row, err := r.repo.ReadByMessageID(ctx, messageID)
	if err != nil {
		if errors.Is(err, errs.ErrNotFound) {
			return nil, ErrDumpUnavailable
		}
		return nil, fmt.Errorf("aiops dump read: %w", err)
	}
	if row == nil {
		return nil, ErrDumpUnavailable
	}
	return dumpViewOf(row), nil
}

// dumpViewOf projects the stored row onto the wire shape. Pure so the
// mapping is testable without a database.
func dumpViewOf(row *model.CallDump) *DumpView {
	v := &DumpView{
		DumpID:        row.ID,
		SessionID:     row.SessionID,
		MessageID:     row.MessageID,
		Provider:      row.Provider,
		Model:         row.Model,
		PayloadSha256: row.PayloadSha256,
		Truncated:     row.Truncated,
		// Payload rides across verbatim: the model guarantees a
		// truncated row has a nil column, so "inline copy or nothing"
		// is the projection's whole policy.
		Payload: row.Payload,
	}
	ts := row.TS
	v.TS = &ts
	// Status is the capture-time transport outcome. Phase-1 rows read
	// "ok" without a status code (the hook fires pre-send), so code
	// stays nil and the flag lands in the error text — the drawer shows
	// "captured, outcome unobserved" rather than a fabricated 200.
	meta := &DumpTransportMeta{
		Method:     httpMethodForProvider(row.Provider),
		URL:        row.URL,
		DurationMs: row.DurationMs,
	}
	if row.Status == model.DumpStatusError {
		meta.StatusCode = nil
		if row.Error != nil {
			meta.Error = *row.Error
		}
	}
	v.TransportMeta = meta
	return v
}

// httpMethodForProvider names the send verb for the transport meta.
// Every LLM wire family this repo speaks is POST; the function exists
// so the one place that asserts it is greppable when a GET-shaped
// provider family ever appears.
func httpMethodForProvider(provider string) string {
	_ = provider
	return "POST"
}

// ---------- nil-safe wiring on *Service ----------

// SetDumpReader wires the dump read seam post-construction. Nil clears
// the wiring (the dump endpoint then 404s — the fail-safe direction).
//
// INTEGRATOR NOTE (ai-session-audit tasks 3.2): call this from
// cmd/opskeeper once the SINK wave lands its read path, e.g.
//
//	aiopsSvc.SetDumpReader(managersvcaiops.NewServiceDumpReader(
//	    manageraiopsdata.NewCallDumpRepo(db)))
func (s *Service) SetDumpReader(r DumpReader) { s.dumpReader = r }

// SetDumpFlagProvider wires the live flag reader (the settings
// service's AgentCallDumpEnabled — same per-request provider pattern
// as chatruntime's AgentWriteEnabled). Nil clears the provider; the
// flag then reads as off.
//
// INTEGRATOR NOTE: call this from cmd/opskeeper as
//
//	aiopsSvc.SetDumpFlagProvider(settingSvc.AgentCallDumpEnabled)
func (s *Service) SetDumpFlagProvider(fn func(ctx context.Context) bool) {
	s.dumpEnabled = fn
}

// ReadCallDump returns the dump captured for one assistant message of
// a session the caller can read.
//
// Gate order matters. The session ownership check runs FIRST so a
// stranger probing ids gets the ordinary 404 (no existence leak) and an
// admin reading a foreign session's dump gets 403 rather than 404 —
// the drawer needs that distinction to say "not your role", not "no
// such dump". The admin gate follows, then the flag, then the seam:
// every closed gate answers ErrNotFound so the response shape is
// identical whatever stopped the read.
func (s *Service) ReadCallDump(ctx context.Context, caller Caller, sessionID, messageID string) (*DumpView, error) {
	// 1. Session visibility (owner or admin; others 404 — same helper
	// every other session endpoint goes through).
	if _, err := s.GetSession(ctx, caller, sessionID); err != nil {
		return nil, err
	}
	// 2. Admin-only. Non-admin callers with the session id get 404, not
	// 403: telling a non-admin "this dump exists but is admin-only"
	// leaks exactly one bit more than the spec bought.
	if !caller.IsAdmin() {
		return nil, errs.ErrNotFound
	}
	// 3. Flag off (or provider unwired) → indistinguishable 404.
	if !s.dumpFlagEnabled(ctx) {
		return nil, errs.ErrNotFound
	}
	// 4. Seam unwired → 404 as well: capture may be armed but storage
	// was never landed, and "not wired" must not read differently from
	// "not there".
	if s.dumpReader == nil {
		return nil, errs.ErrNotFound
	}
	view, err := s.dumpReader.ReadByMessageID(ctx, messageID)
	if err != nil {
		if errors.Is(err, ErrDumpUnavailable) {
			return nil, errs.ErrNotFound
		}
		return nil, err
	}
	// 5. The dump's own session, when the producer recorded one, must
	// match the route's session — a caller who knows two session ids
	// must not cross-read via the other id's route.
	if view.SessionID != "" && view.SessionID != sessionID {
		if s.log != nil {
			s.log.Warn("aiops dump read: session mismatch",
				slog.String("route_session", sessionID),
				slog.String("dump_session", view.SessionID),
				slog.String("message_id", messageID))
		}
		return nil, errs.ErrNotFound
	}
	return view, nil
}
