package chatruntime

import (
	"context"
	"errors"
	"log/slog"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/errs"
	aiopsmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// compact_apply.go orchestrates the compaction stage around the replay:
// trigger check, checkpoint read, split, summary, persist, and the
// post-checkpoint assembly the kernel turn actually receives.
//
// Everything here is append-only: the only write is the nullable
// context_summary column on one user row. A failed write is logged and
// swallowed — losing a checkpoint degrades to "no compaction applied",
// never to a broken turn.

// compactionDecision is what one compaction pass concluded, for the caller
// (runKernelTurn path) to carry into assembly.
type compactionDecision struct {
	// Summary is the checkpoint summary in force this turn ("": none).
	Summary string
	// Rows is the persisted rows the turn replays — the full history when
	// no checkpoint applies, checkpoint-onward rows when it does.
	Rows []*aiopsmodel.Message
}

// applyCompaction runs the compaction stage over the loaded history.
//
// Order of operations (each step can opt out and the outcome is always a
// replayable result):
//
//  1. threshold <= 0 → compaction disabled, rows pass through untouched
//     (the pre-change behaviour, byte-for-byte).
//  2. Load the newest persisted checkpoint; when one exists, the turn
//     replays only rows from the checkpoint row onward (the summary of
//     everything before it rides in front — see assembleHistory).
//  3. Estimate tokens on the (checkpoint-onward) rows. Under threshold →
//     nothing to do.
//  4. Plan, split, summarize, persist a new checkpoint on the boundary's
//     user row (must be a persisted user row — whole-turn boundaries only,
//     the open-webui rule). Failure to persist logs and returns the
//     un-compacted plan: a turn is never failed because its checkpoint
//     could not be written.
//
// HistoryLimit has already applied upstream (runtime.go ListMessages):
// this stage only ever narrows further — see compaction.go's header.
func (rt *Runtime) applyCompaction(ctx context.Context, sess *aiopsmodel.Session, rows []*aiopsmodel.Message) compactionDecision {
	out := compactionDecision{Rows: rows}
	threshold := rt.cfg.CompactionThreshold
	if threshold <= 0 {
		// Disabled: keep the exact pre-change behaviour. Not even the
		// checkpoint read runs, so a deployment that never asked for
		// compaction pays no extra query.
		return out
	}
	if sess == nil || len(rows) == 0 {
		return out
	}

	// Existing checkpoint: replay starts at it. The checkpoint row itself
	// is INCLUDED in the replayed rows — its summary is injected ahead of
	// it by assembleHistory, and its own content (the user turn that opened
	// the kept window) stays part of the transcript.
	if _, summary, err := rt.cfg.Sessions.LatestContextSummary(ctx, sess.ID); err == nil && summary != "" {
		out.Summary = summary
		// Walk from the END: two checkpoints can carry byte-identical
		// summary text (the deterministic summarizer is content-keyed), and
		// the newest one is the boundary — matching an older duplicate would
		// replay rows the newer checkpoint already covers.
		for i := len(rows) - 1; i >= 0; i-- {
			m := rows[i]
			if m.ContextSummary != nil && *m.ContextSummary == summary && m.Role == aiopsmodel.RoleUser {
				out.Rows = rows[i:]
				break
			}
		}
	} else if err != nil && !errors.Is(err, errs.ErrNotFound) {
		if rt.log != nil {
			rt.log.Warn("chatruntime: load compaction checkpoint failed",
				slog.String("session_id", sess.ID), slog.String("err", err.Error()))
		}
	}

	// Trigger: token estimate over what this turn would replay. The
	// estimate uses the persisted rows (real usage口径 where present) —
	// close enough at the 80k granularity to decide "compact or not".
	if estimateHistoryTokens(out.Rows) <= int(threshold) {
		return out
	}

	plan := planHistory(out.Rows)
	if len(plan) == 0 {
		return out
	}
	tail, head := compactCandidates(plan, defaultRetentionPercentage)
	if len(tail) == 0 || len(head) == 0 {
		// Nothing compactable this turn (e.g. the whole plan is one turn);
		// skip — next turn's history will be longer.
		return out
	}
	summary, err := summarizeCompacted(rt.cfg.Summarizer, out.Summary, head)
	if err != nil {
		// Summarizer failure = keep the previous summary and skip
		// compaction this turn (documented on the interface).
		if rt.log != nil {
			rt.log.Warn("chatruntime: compaction summary failed",
				slog.String("session_id", sess.ID), slog.String("err", err.Error()))
		}
		return out
	}

	// Persist: the boundary is only a persisted checkpoint when it is a
	// whole-turn user boundary. Find which persisted row the tail's first
	// entry came from — with the user-boundary algorithm the tail opens on
	// a plan entry whose (Role=user, Content) pair equals exactly one
	// persisted user row in out.Rows.
	checkpoint := findUserRow(out.Rows, tail[0])
	if checkpoint == nil || checkpoint.Role != aiopsmodel.RoleUser {
		if rt.log != nil {
			rt.log.Info("chatruntime: compaction boundary is not a persisted user row; skipping checkpoint write",
				slog.String("session_id", sess.ID))
		}
		return out
	}
	if err := rt.cfg.Sessions.SetContextSummary(ctx, checkpoint.ID, summary); err != nil {
		// Best-effort, same policy as kernelFailure's apology persist.
		if rt.log != nil {
			rt.log.Warn("chatruntime: persist compaction checkpoint failed",
				slog.String("session_id", sess.ID),
				slog.String("message_id", checkpoint.ID), slog.String("err", err.Error()))
		}
		return out
	}
	// Apply the just-written checkpoint to THIS turn too: the replayed rows
	// shrink from the boundary immediately rather than a turn later.
	out.Summary = summary
	out.Rows = rows[len(rows)-countFromCheckpoint(rows, checkpoint):]
	return out
}

// findUserRow matches a plan entry back to its persisted user row. Plan
// user entries carry the row's content verbatim (planHistory does not
// rewrite user content), so an exact (role, content) match identifies the
// row; the LAST matching row wins because repeated text across turns
// resolves to the checkpoint the boundary actually points at (the newest).
func findUserRow(rows []*aiopsmodel.Message, entry historyEntry) *aiopsmodel.Message {
	var found *aiopsmodel.Message
	for _, m := range rows {
		if m.Role != entry.Role {
			continue
		}
		if m.Content != nil && *m.Content == entry.Content {
			found = m
		}
	}
	return found
}

// countFromCheckpoint reports how many rows from the end of rows end at
// checkpoint inclusive — the replayed window after this turn's checkpoint
// write.
func countFromCheckpoint(rows []*aiopsmodel.Message, checkpoint *aiopsmodel.Message) int {
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i] == checkpoint || rows[i].ID == checkpoint.ID {
			return len(rows) - i
		}
	}
	return len(rows)
}

// assembleHistory applies the checkpoint to a replayed plan: when a summary
// is in force, the plan is prefixed with one system entry carrying it.
//
// System role (not a user-prefix) because chatruntime already renders
// system entries through the same historyEntry → AgentMessage path
// (planHistory emits role=system rows today), so every kernel and provider
// accepts it; prefixing the live user turn instead would couple the
// summary to req.UserText, which the transcript write path and the
// @-mention inliner both already own.
func assembleHistory(plan []historyEntry, summary string) []historyEntry {
	if summary == "" || len(plan) == 0 {
		return plan
	}
	out := make([]historyEntry, 0, len(plan)+1)
	out = append(out, historyEntry{
		Role: aiopsmodel.RoleSystem,
		// Same content the console's compact label will expand; identical
		// framing to the summary open-webui injects at its boundary.
		Content: "以下是本会话较早消息的压缩摘要（原始消息已归档，未删除）：\n" + summary,
	})
	return append(out, plan...)
}

// withCompaction is the seam runKernelTurn-side: wrap the loaded history
// with the compaction stage, then re-plan the surviving rows. Returns the
// plan the kernel request carries, summary applied.
// runCompactionStage is the runtime.go call site (step 4b): applies the
// stage to the loaded history and returns both the narrowed rows and the
// summary in force. The rows narrow the replay everywhere downstream; the
// summary rides the kernelTurn so buildKernelHistory can inject it ahead
// of the plan (see assembleHistory).
func (rt *Runtime) runCompactionStage(ctx context.Context, sess *aiopsmodel.Session, rows []*aiopsmodel.Message) ([]*aiopsmodel.Message, string) {
	if rt.cfg.CompactionThreshold <= 0 {
		return rows, ""
	}
	decision := rt.applyCompaction(ctx, sess, rows)
	return decision.Rows, decision.Summary
}
