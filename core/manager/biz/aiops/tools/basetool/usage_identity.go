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
// Every entry below was verified against the code on 2026-12-11 (change
// ai-usage-identity, group A). Until that change only the chat entry was
// true: the other two described an intent whose call sites had never been
// written, and every investigator and loop row reached the ledger with no
// identity at all.
//
//   - chat: every call has a session. stampToolContext (chatruntime/
//     kernelpath.go) is the choke point both kernels pass through, and it
//     already has sess, req and the persona in hand — see the wiring note
//     in chatruntime/usage_identity.go. SessionID = sess.ID, UserID =
//     req.UserID, AgentRole = the persona name. TaskID / IncidentID are
//     empty: a chat turn is not a runtimemgmt task and is not bound to one
//     incident (the user may be looking at several, or none).
//
//     Stamped, yes — and not yet in the ledger. The chat kernel calls the
//     model provider directly and does not go through the ledger decorator,
//     so no chat row is written today. Closing that is group B of the
//     ai-usage-identity change; until it lands, the entry describes where
//     the identity would be read from, not a row that exists.
//
//   - investigator: has an incident, has NO session. InvestigateAsync
//     runs off the alert pipeline with an incident and nothing else, so
//     SessionID stays empty and the ledger buckets it as `unattributed`
//     — by design (spec: "无法确定 session 归属时 MUST 归入 unattributed").
//     It is still attributable by incident_id, which is the join the
//     incident-centric views use. AgentRole = "investigator". Stamped in
//     Investigator.runOne; the id is the alert domain's decimal spelling.
//
//     The alert domain has a second investigator (biz/alert/investigator,
//     the RCA one that spawns a worker). Its two model calls stamp
//     investigator_hypothesis_verifier and investigator_report_extractor
//     — their own roles, not the persona the worker runs as, which would
//     bill the worker for work done around it. Both begin with
//     "investigator" so one prefix files them under one source.
//
//   - loop: has an incident on the alert-entry path, no session. The
//     orchestrator stamps IncidentID once in walkPhases, before any phase
//     is dispatched, and LLMCaller.Call stamps AgentRole = the phase name,
//     so a per-phase cost breakdown is one GROUP BY.
//
//     The incident is stamped only when the run says it came from an alert
//     AND its id is a positive integer. RunOptions.IncidentID is the run's
//     identifier: a chat-promoted run carries the conversation id in that
//     same field, and harness and MCP runs carry their own. Writing a
//     conversation id into incident_id would file a conversation's spend
//     under an incident that does not exist, so those runs stamp none.
//     See usageIncidentID in loop/orchestrator_walk.go.
//
//   - flow: no incident, no session. GenerateGraph is design-time work; an
//     llm node runs inside a RunContext whose Trigger is a free-form map
//     whose shape depends on what fired the flow. Which key of it is "the
//     incident" would be a guess from content, so flow stamps only its two
//     roles (flow_generate, flow_llm_node). Attributing a flow run to an
//     incident needs the trigger to say so in a typed field.
//
// # What the stamps must not do
//
// Stamp narrowly. WithUsageIdentity replaces the whole identity and
// erases whatever an outer scope stated; WithUsageIncident and
// WithUsageAgentRole each set one field and keep the rest. Every call
// site that sits inside a context it did not create uses the narrow form —
// one of them wrote the wide form first and a test caught it erasing a
// user id. The wide form is for a scope that owns the context outright.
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
