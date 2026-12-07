package chatruntime

import (
	"strings"
	"unicode/utf8"

	aiopsmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// tokens.go estimates how many tokens a persisted history will cost, so the
// compaction stage (compaction.go) can decide whether to trigger.
//
// The estimate is deliberately two-tiered, and the tier order is the whole
// point: opskeeper's chat_messages rows carry the provider's REAL reported
// usage on assistant rows (prompt_tokens / completion_tokens, PR #159) — a
// signal open-webui's context_compaction.py does not have and approximates
// with len/4 everywhere. When a row has usage we use it verbatim (counting
// prompt+completion as the row's footprint, the same口径 open-webui's
// _usage_token_count applies); when it does not (user rows, tool rows, and
// anything persisted before the usage columns existed) we fall back to the
// same chars/4 heuristic. Mixing the two is fine at the trigger-decision
// granularity: a 20% estimation error on the heuristic rows cannot move an
// 80k-threshold decision across itself unless the session is already near
// the line.

// charsPerToken is the fallback heuristic: ~4 characters per token for
// mixed CJK/Latin operations text (open-webui uses the same constant).
const charsPerToken = 4

// estimateTokens estimates the token footprint of one persisted message.
//
//   - assistant rows: prompt_tokens + completion_tokens when both are
//     present (the real provider-reported口径); otherwise len(content)/4.
//   - tool rows: len(ResultJSON-equivalent content)/4 — the tool result is
//     the payload the model reads back.
//   - user / system rows: len(content)/4.
//
// nil content and nil usage are treated as zero, never as a reason to skip
// the row (an empty row still occupies a provider message slot).
func estimateTokens(msg *aiopsmodel.Message) int {
	if msg == nil {
		return 0
	}
	// Real口径: the provider told us what this row cost. Only meaningful on
	// assistant rows, but reading the fields unconditionally is harmless —
	// they stay NULL everywhere else.
	if msg.PromptTokens != nil && msg.CompletionTokens != nil && *msg.PromptTokens+*msg.CompletionTokens > 0 {
		return *msg.PromptTokens + *msg.CompletionTokens
	}
	var content string
	if msg.Content != nil {
		content = *msg.Content
	}
	if msg.Role == aiopsmodel.RoleTool && msg.ToolCallID != nil {
		// Tool results: the content the model replays is the sanitized
		// result payload; its byte length is the best cheap proxy. Chinese
		// text runs ~0.6-0.7 tokens per rune, so counting runes (not bytes)
		// keeps the CJK estimate from doubling itself.
		return utf8.RuneCountInString(content) / charsPerToken
	}
	return utf8.RuneCountInString(content) / charsPerToken
}

// estimateHistoryTokens sums the per-row estimates. It is the trigger input:
// the compaction stage fires when this crosses
// Config.CompactionThreshold (compaction.go).
func estimateHistoryTokens(rows []*aiopsmodel.Message) int {
	total := 0
	for _, m := range rows {
		total += estimateTokens(m)
	}
	return total
}

// estimatePlanTokens sums a replayed plan (historyEntry slice). Used on the
// post-planHistory side, where hoisted tool rows have already replaced their
// raw persisted rows — the number the assembled request will actually cost.
func estimatePlanTokens(plan []historyEntry) int {
	total := 0
	for _, e := range plan {
		total += utf8.RuneCountInString(e.Content) / charsPerToken
	}
	return total
}

// truncateRunes cuts s to at most n runes without splitting one, so a
// summary built from Chinese content never ends in a half character. This
// is the open-webui `content[:500]` slice done UTF-8-safely.
func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// compactFlat is the deterministic summary's per-message line: the shape
// open-webui's fallback emitter produces ("- role: content"), kept identical
// so a later LLM summarizer consumes the same rendering.
func compactFlat(role, content string) string {
	content = strings.TrimSpace(content)
	return "- " + role + ": " + truncateRunes(content, summaryContentSlice)
}
