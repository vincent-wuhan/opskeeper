package chatruntime

import (
	"strings"

	aiopsmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// compaction.go is the compaction stage that sits between planHistory and
// buildKernelHistory (see history.go for the seam's policy rationale).
//
// Ordering with HistoryLimit — the question the proposal listed as open —
// is settled as: HistoryLimit applies FIRST (count truncation at the
// ListMessages call in runtime.go), token compaction applies SECOND, on
// whatever survived the count cut. Rationale: HistoryLimit protects the
// provider's hard message-count limits and is legacy behaviour we must not
// change; token compaction then only ever *narrows further*. Compaction
// never widens what HistoryLimit kept, so the two compose without either
// re-deriving the other.
//
// Semantics are the open-webui ones (backend/open_webui/utils/
// context_compaction.py), adapted to opskeeper's replay plan:
//
//   - Trigger: estimated tokens over the persisted rows cross the
//     threshold (default 80k, Config.CompactionThreshold; <=0 disables
//     compaction entirely — the pre-change behaviour).
//   - Split: round-boundary algorithm (_find_compaction_boundary) — keep
//     the tail at the retention share, cut at the latest turn boundary
//     at-or-before the target.
//   - Summary: deterministic concatenation (the open-webui FALLBACK shape)
//     in phase 1; the Summarizer seam below is where the phase-2 LLM
//     incremental summarizer plugs in.
//   - Persist: the summary is written onto the checkpoint row's
//     context_summary column; no row is edited beyond that column and none
//     is deleted (append-only).
//   - Assemble: on later requests, when the newest checkpoint carries a
//     summary, history replays only rows from the checkpoint onward, with
//     the summary injected ahead of them.

const (
	// DefaultCompactionThreshold is the token trigger. Matches open-webui's
	// token_threshold default (80k).
	DefaultCompactionThreshold = 80000
	// defaultRetentionPercentage is the tail share kept in context.
	// Matches open-webui's retention_percentage default.
	defaultRetentionPercentage = 40
	// summaryContentSlice is the per-message content cap in the summary
	// (open-webui: content[:500]).
	summaryContentSlice = 500
	// summaryTotalCap is the summary's total character ceiling
	// (open-webui: [:4000]).
	summaryTotalCap = 4000
	// compactionMinKeep is the minimum number of plan entries the tail
	// keeps (open-webui: max(2, ...)).
	compactionMinKeep = 2
)

// clampRetentionPercentage bounds the retention share to 10-50, the
// open-webui clamp. Outside callers pass Config values, which users can
// misconfigure arbitrarily.
func clampRetentionPercentage(p int) int {
	if p < 10 {
		return 10
	}
	if p > 50 {
		return 50
	}
	return p
}

// compactCandidates splits a replay plan into the head to compact away and
// the tail to keep, at the latest round boundary that leaves the tail at
// least the retention share.
//
// Round boundaries (open-webui _find_compaction_boundary):
//   - when the plan contains tool rows, boundaries are assistant entries
//     carrying tool_calls (skipping the first, which is the plan's opening
//     turn, not a cut point) — cutting there keeps each call/result batch
//     together and never orphans a role=tool entry, which strict providers
//     reject;
//   - otherwise boundaries are user entries (again skipping the first);
//     additionally the FIRST later user boundary is always a legal cut even
//     if it lands inside the retained share, so at least one full turn is
//     always compacted when compaction fired at all (otherwise a threshold
//     crossing driven by one huge final turn would compact nothing and
//     loop forever).
//
// If no boundary exists at-or-before the target, nothing is compactable:
// both halves come back empty and the caller skips compaction (the same
// `not messages[:boundary] or not messages[boundary:]` bail-out as
// open-webui).
func compactCandidates(plan []historyEntry, retentionPercentage int) (keepTail, compactHead []historyEntry) {
	if len(plan) < 2*compactionMinKeep {
		return nil, nil
	}
	retention := clampRetentionPercentage(retentionPercentage)
	keepCount := max(compactionMinKeep, len(plan)*retention/100)
	target := max(1, len(plan)-keepCount)

	hasTool := false
	for _, e := range plan {
		if e.Role == aiopsmodel.RoleTool {
			hasTool = true
			break
		}
	}

	boundary := 0
	if hasTool {
		seenAssistantToolCalls := false
		for i, e := range plan {
			if e.Role == aiopsmodel.RoleAssistant && len(e.ToolCalls) > 0 {
				if seenAssistantToolCalls && i <= target {
					boundary = i
				}
				seenAssistantToolCalls = true
			}
		}
	} else {
		firstUser := true
		for i, e := range plan {
			if e.Role != aiopsmodel.RoleUser {
				continue
			}
			if firstUser {
				// The plan's opening user turn is a turn start, not a cut
				// point — open-webui's [1:] on the boundary list.
				firstUser = false
				continue
			}
			if i <= target {
				boundary = i
			}
		}
	}
	if boundary <= 0 {
		return nil, nil
	}
	return plan[boundary:], plan[:boundary]
}

// Summarizer produces the compacted segment's summary. Phase 2 replaces
// the deterministic implementation with an LLM incremental summarizer
// (PREVIOUS_SUMMARY + COMPACTED_MESSAGES prompt, via the existing
// reporter/persona model path, plus the prompt-cache replay optimization
// open-webui applies). The seam stays so the call site — and the tests —
// do not change when that lands.
type Summarizer interface {
	// Summarize folds compacted into a summary, given the previous one.
	// Implementations must be deterministic enough that a checkpoint write
	// racing a read cannot corrupt assembly; error = keep the previous
	// summary and skip compaction this turn.
	Summarize(previous string, compacted []historyEntry) (string, error)
}

// ConcatSummarizer is the phase-1 Summarizer: deterministic concatenation
// in the open-webui fallback shape — the previous summary followed by one
// "- role: content[:500]" line per compacted entry, total capped at
// summaryTotalCap characters. No LLM, no failure mode, session stays
// usable on the day this ships; quality is "lossy digest", not
// "understanding".
type ConcatSummarizer struct{}

// Summarize implements Summarizer. Never returns an error.
func (ConcatSummarizer) Summarize(previous string, compacted []historyEntry) (string, error) {
	var b strings.Builder
	if prev := strings.TrimSpace(previous); prev != "" {
		b.WriteString(prev)
		b.WriteString("\n\n")
	}
	b.WriteString("以下是对话较早部分的内容摘要（已压缩出上下文）：\n")
	for _, e := range compacted {
		line := compactFlat(e.Role, e.Content)
		if b.Len()+len(line) > summaryTotalCap {
			break
		}
		b.WriteString(line)
		b.WriteString("\n")
	}
	return truncateRunes(b.String(), summaryTotalCap), nil
}

// summarizeCompacted is the single call site seam: whatever Summarizer the
// runtime carries (nil = the deterministic one) folds the head.
func summarizeCompacted(s Summarizer, previous string, compacted []historyEntry) (string, error) {
	if s == nil {
		s = ConcatSummarizer{}
	}
	return s.Summarize(previous, compacted)
}
