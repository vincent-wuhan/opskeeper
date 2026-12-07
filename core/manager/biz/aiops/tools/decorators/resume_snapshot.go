// resume_snapshot.go assembles the approval-resume context snapshot
// (open-webui-adopt-governance, modelled after open-webui's
// build_tool_approval_resume_payload). While MutatingProposalEvent's
// ArgsJSON answers "what to do", the snapshot answers "in what
// context to do it": the session-level state a post-approval executor
// needs to re-run the tool. Every field is best-effort and read off
// the call ctx — fields no path stamps stay empty rather than being
// fabricated (open-webui raises 409 on a missing model; we record an
// incomplete snapshot instead, per the change's "采集不到留空" rule).
//
// The builder lives in decorators (not the model package) because its
// inputs are exactly this package's ctx vocabulary
// (basetool.SessionIDFromContext et al); the model package stays free
// of ctx coupling.
package decorators

import (
	"context"

	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/basetool"
	"github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// BuildResumeSnapshot reads the per-call context off ctx and produces
// the serialized resume_payload (plus the truncated flag) for a
// mutating proposal row. Serial size is capped by
// aiops.BuildResumeSnapshot (MaxResumePayloadBytes, digest fields
// progressively halved, Truncated set) — the ai_call_dumps truncated
// precedent.
func BuildResumeSnapshot(ctx context.Context, opts []basetool.InvokeOption) (payload string, truncated bool) {
	snap := aiops.ResumeSnapshot{
		SessionID: basetool.SessionIDFromContext(ctx),
		Provider:  basetool.LLMProviderFromContext(ctx),
		Model:     basetool.LLMModelFromContext(ctx),
	}

	// Persona name via the usage-identity chain (chatruntime stamps
	// AgentRole = "default" for the coordinator, the persona `name` for
	// workers; other paths stamp their role or nothing).
	if id := basetool.UsageIdentityFromContext(ctx); id.AgentRole != "" {
		snap.AgentRole = id.AgentRole
	}

	// Triggering user turn — the invoke options are the canonical
	// carrier (WithUserText at worker.go / invoke_opts.go); the ctx
	// stamp is the fallback some paths use.
	resolved := basetool.ResolveOptions(opts)
	if resolved.UserText != "" {
		snap.UserMessage = resolved.UserText
	} else if t, ok := basetool.TurnUserTextFromContext(ctx); ok {
		snap.UserMessage = t
	}

	// System prompt digest — stamped by the coordinator turn and worker
	// turn paths; not available elsewhere (left empty).
	if p, ok := basetool.SystemPromptFromContext(ctx); ok {
		snap.SystemPromptDigest = p
	}

	// Message id + prior tool results: not derivable from ctx today.
	// The agent loop's transcript ids and earlier tool results live in
	// the kernel turn, not the tool call ctx — left empty rather than
	// guessed. A follow-up slice can stamp them at the same choke point
	// as the system prompt (see integration notes in the change).

	return aiops.BuildResumeSnapshot(snap)
}

// ResumeSnapshotEvent is the event-level projection of the snapshot:
// the JSON text plus the truncated flag, ready for the sink. A nil /
// empty snapshot still yields a valid (small) JSON object, so the
// sink always receives a consistent pair.
func ResumeSnapshotEvent(ctx context.Context, opts []basetool.InvokeOption) (payload *string, truncated bool) {
	p, tr := BuildResumeSnapshot(ctx, opts)
	return &p, tr
}
