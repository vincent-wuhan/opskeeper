package domain

import "context"

// UsageIdentity is the identity chain one AI model call is attributed to
// (ai-observability design D3). It travels on the call's context, set by
// whoever knows it and read by the ledger write path; it is never
// persisted on the session and never inferred from content.
//
// Why the ctx key lives here and not next to either end: the two parties
// that must name it sit on opposite sides of a boundary. The writer is
// manager/observability/otelgenai (a shared domain, depended on by
// aiops); the stamping helpers are biz/aiops/tools/basetool (aiops). A
// key declared in either one would make the other import it — aiops into
// a shared leaf, or the shared leaf into aiops — and core/domain is the
// one package both already name (ModelSelection crosses this same seam
// for the same reason). basetool re-exports the two stamps so callers
// keep the With*/FromContext vocabulary every other per-turn ctx value
// in that package uses.
//
// Every field is an opaque id string. Empty means "unknown", and the
// ledger decides what an unknown is worth: an empty SessionID becomes
// `unattributed`, the rest stay empty and are filtered as such.
type UsageIdentity struct {
	// SessionID is the chat session the call belongs to. The only field
	// the ledger buckets on when missing, because a session is the unit
	// the session-operations views aggregate over.
	SessionID string
	// TaskID is the runtimemgmt task, when the call runs inside one. The
	// join key that lets a GPU node fault be mapped to the sessions it
	// affected (design D7).
	TaskID string
	// IncidentID is the incident under investigation or repair. Present
	// on the investigator and loop paths, which have no chat session.
	IncidentID string
	// UserID is the authenticated user who started the turn. An id, never
	// a name or a credential.
	UserID string
	// AgentRole is the persona name (chat) or the phase/duty name (loop)
	// the call was made under. It is what makes "the RCA persona is
	// expensive" a query rather than an anecdote.
	AgentRole string
}

// IsZero reports whether no field is set. The ledger treats a zero identity
// exactly like an absent one.
func (u UsageIdentity) IsZero() bool {
	return u == UsageIdentity{}
}

type usageIdentityCtxKeyT struct{}

var usageIdentityCtxKey = usageIdentityCtxKeyT{}

// WithUsageIdentity stamps ctx with the identity chain the ledger
// attributes this call's usage to. A zero identity is a no-op: it does not
// overwrite an identity an outer scope already stamped, so a nested call
// that knows less than its parent inherits rather than erases.
func WithUsageIdentity(ctx context.Context, id UsageIdentity) context.Context {
	if id.IsZero() {
		return ctx
	}
	return context.WithValue(ctx, usageIdentityCtxKey, id)
}

// UsageIdentityFromContext returns the identity chain stamped on ctx, or
// the zero UsageIdentity when none was. The reader decides what a zero
// means per field (the ledger: empty session → `unattributed`).
func UsageIdentityFromContext(ctx context.Context) UsageIdentity {
	if ctx == nil {
		return UsageIdentity{}
	}
	v, _ := ctx.Value(usageIdentityCtxKey).(UsageIdentity)
	return v
}

// WithUsageIncident stamps only the incident id, keeping whatever else
// the identity on ctx carried. The narrowest stamp: the loop workers
// know their incident and little else, and must not blank out a user id
// the orchestrator put there.
func WithUsageIncident(ctx context.Context, incidentID string) context.Context {
	if incidentID == "" {
		return ctx
	}
	id := UsageIdentityFromContext(ctx)
	id.IncidentID = incidentID
	return context.WithValue(ctx, usageIdentityCtxKey, id)
}

// WithUsageAgentRole stamps only the agent role, keeping the rest. Same
// narrow-stamp rule as WithUsageIncident.
func WithUsageAgentRole(ctx context.Context, role string) context.Context {
	if role == "" {
		return ctx
	}
	id := UsageIdentityFromContext(ctx)
	id.AgentRole = role
	return context.WithValue(ctx, usageIdentityCtxKey, id)
}
