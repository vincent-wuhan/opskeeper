// Shared ctx propagation for the AI usage ledger's identity chain
// (ai-observability D3 / task 1.4). Same shape and same leaf package as
// llm_choice.go, for the same reason: the paths that know the identity
// (chatruntime, investigator, loop workers) and the one place that reads
// it (the otelgenai ledger decorator under the model port) must not
// import each other. The value type AND the ctx key therefore live in
// core/domain.UsageIdentity; this file re-exports them so a caller in
// aiops keeps the With*/FromContext vocabulary every other per-turn ctx
// value in this package uses.
//
// # Where each path gets its identity
//
//   - chat: every call has a session. stampToolContext (chatruntime/
//     kernelpath.go) is the choke point both kernels pass through, and it
//     already has sess, req and the persona in hand — see the wiring note
//     in chatruntime/usage_identity.go. SessionID = sess.ID, UserID =
//     req.UserID, AgentRole = the persona name. TaskID / IncidentID are
//     empty: a chat turn is not a runtimemgmt task and is not bound to one
//     incident (the user may be looking at several, or none).
//
//   - investigator: has an incident, has NO session. InvestigateAsync
//     runs off the alert pipeline with an incident and nothing else, so
//     SessionID stays empty and the ledger buckets it as `unattributed`
//     — by design (spec: "无法确定 session 归属时 MUST 归入 unattributed").
//     It is still attributable by incident_id, which is the join the
//     incident-centric views use. AgentRole = "investigator".
//
//   - loop: has an incident, no session. Same bucketing as investigator;
//     the phase workers call the model with IncidentID set (from the
//     CallInput they were handed) and AgentRole = the phase name, so a
//     per-phase cost breakdown is one GROUP BY.
//
// # What is deliberately NOT done here
//
// Nothing in this file looks at the prompt. A request whose ctx carries no
// identity is written as unattributed even when the message text happens
// to contain a session id, because a rule that guesses from content is a
// rule that mis-attributes on the first paraphrase. The coverage of
// identity propagation is itself observable — the unattributed bucket's
// share is the metric for "which caller forgot to stamp".

package basetool

import (
	"context"

	"github.com/vincent-wuhan/opskeeper/core/domain"
)

// WithUsageIdentity stamps the full identity chain. See
// domain.WithUsageIdentity; zero is a no-op that inherits the parent's.
func WithUsageIdentity(ctx context.Context, id domain.UsageIdentity) context.Context {
	return domain.WithUsageIdentity(ctx, id)
}

// UsageIdentityFromContext returns the identity chain on ctx, or zero.
func UsageIdentityFromContext(ctx context.Context) domain.UsageIdentity {
	return domain.UsageIdentityFromContext(ctx)
}

// WithUsageIncident stamps only the incident id, keeping the rest.
func WithUsageIncident(ctx context.Context, incidentID string) context.Context {
	return domain.WithUsageIncident(ctx, incidentID)
}

// WithUsageAgentRole stamps only the agent role, keeping the rest.
func WithUsageAgentRole(ctx context.Context, role string) context.Context {
	return domain.WithUsageAgentRole(ctx, role)
}
