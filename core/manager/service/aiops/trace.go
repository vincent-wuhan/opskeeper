// trace.go — the session audit timeline (ai-session-audit D4, tasks
// 3.1 / 3.4).
//
// GET /v1/aiops/chat/sessions/{id}/trace answers in one call:
//
//   - turns — one entry per assistant row of the session (one assistant
//     row = one LLM call, D1), carrying the per-call audit columns
//     (token split, cost, duration, provider request id) plus the tool
//     calls that turn requested.
//   - aggregates — session totals computed HERE, at query time. No
//     projection table (spec: "聚合 MUST 查询时计算，MUST NOT 持久化投影表").
//   - children — the session's direct child-agent sessions
//     (chat_sessions.parent_session_id = id), one level deep. Deeper
//     nesting is the client's job: it re-invokes this endpoint with the
//     child's session id (spec: "服务端 MUST NOT 一次性返回全树").
//   - capabilities — the dump flag and the caller's read right, so the
//     SPA renders the raw-payload drawer only when both hold
//     (spec: "开关关闭时入口隐藏", not greyed out).
//
// Audit numerics vs the console usage bar: this file reports the
// UNFOLDED ledger columns (cache_read / cache_write stay separate),
// while http.go's usageDTOOf folds them into one prompt number for the
// usage bar. Both read the same rows; the difference is declared in
// ai-session-audit D6 and must not be collapsed here.
package aiops

import (
	"context"
	"fmt"
	"time"

	model "github.com/vincent-wuhan/opskeeper/core/manager/model/aiops"
)

// ---------- wire shapes (design D4; mirrored by web/src/api/chatTrace.ts) ----------

// TraceTokens is the five-way token split of D1. Every component is a
// pointer: NULL column = component absent from the JSON (omitempty), so
// the SPA renders "无数据" instead of a fabricated 0.
type TraceTokens struct {
	Input         *int64 `json:"input,omitempty"`
	Output        *int64 `json:"output,omitempty"`
	CacheRead     *int64 `json:"cache_read,omitempty"`
	CacheWrite    *int64 `json:"cache_write,omitempty"`
	ReportedTotal *int64 `json:"reported_total,omitempty"`
}

// TraceTurnToolCall is one chat_tool_calls row folded onto its turn.
type TraceTurnToolCall struct {
	// ID is the chat_tool_calls row's own uuid — the stable key the SPA
	// renders the waterfall row with.
	ID string `json:"id"`
	// Name is the tool's wire name.
	Name string `json:"name"`
	// Status is pending | success | error | timeout (model.Status*).
	Status string `json:"status"`
	// DurationMs is EndedAt-StartedAt in ms; absent while the call is
	// still pending (or the row predates ended_at).
	DurationMs *int64 `json:"duration_ms,omitempty"`
	// Error is the stored error text; absent on success.
	Error *string `json:"error,omitempty"`
}

// TraceTurn is one LLM round: one assistant chat_messages row plus the
// tool calls it requested. D2: a failed call still records duration —
// today the failure lives on the run's error path (no assistant row),
// so Status is always "success" for rows that exist; the field is the
// wave-2 seam for persisted failed turns.
type TraceTurn struct {
	Seq       int64  `json:"seq"`
	MessageID string `json:"message_id"`
	Role      string `json:"role"`
	// Model is the model that produced the turn; absent on rows written
	// before the column existed.
	Model *string `json:"model,omitempty"`
	// Tokens is the five-way split; nil when the row observed none of
	// the five components.
	Tokens *TraceTokens `json:"tokens,omitempty"`
	// CostUSD is the provider-priced cost of this call; absent when the
	// provider reported none (never 0).
	CostUSD *float64 `json:"cost_usd,omitempty"`
	// DurationMs is call start → reply settled (D2's aperture, same as
	// loop's LatencyMs); absent on rows written before the column.
	DurationMs *int64 `json:"duration_ms,omitempty"`
	// StartedAt is the row's persisted timestamp (reply settled). The
	// transcript has no separate call-start column; this is the honest
	// anchor the SPA sorts the waterfall by.
	StartedAt *time.Time `json:"started_at,omitempty"`
	// RequestID is the provider's own correlation id; absent when the
	// provider gave none (D1: never guessed).
	RequestID *string `json:"request_id,omitempty"`
	// ToolCalls are the chat_tool_calls rows keyed to this turn.
	ToolCalls []TraceTurnToolCall `json:"tool_calls,omitempty"`
	// Status is the turn outcome ("success" today; see the type comment).
	Status string `json:"status,omitempty"`
	// Error carries the stored failure text of a failed turn. Always
	// absent today (failed turns persist no assistant row yet).
	Error *string `json:"error,omitempty"`
}

// TraceAggregates is the header strip. cache_hit_ratio is ABSENT (not
// 0) when any participating component was never observed — the spec
// locks "无缓存数据不造假".
type TraceAggregates struct {
	Turns     int64 `json:"turns"`
	LLMCalls  int64 `json:"llm_calls"`
	ToolCalls int64 `json:"tool_calls"`
	// TokensTotal sums each component independently: a component with at
	// least one observed value is present (summed over the rows that
	// have it); all-NULL components are omitted. Mixed old/new rows
	// therefore sum what exists instead of pretending the NULLs were 0.
	TokensTotal *TraceTokens `json:"tokens_total,omitempty"`
	// CacheHitRatio = cache_read / (input + cache_read + cache_write),
	// over the sums. Present only when all three components have at
	// least one observed value and the denominator is positive.
	CacheHitRatio *float64 `json:"cache_hit_ratio,omitempty"`
	// CostTotal sums observed cost_usd values; absent when none.
	CostTotal *float64 `json:"cost_total,omitempty"`
	// WallMs is first turn start → last turn end (end = row timestamp +
	// its duration when observed). Absent for a single turn with no
	// observed duration — there is no honest wall clock to report.
	WallMs *int64 `json:"wall_ms,omitempty"`
}

// TraceChild is one direct child-agent session. status is "open" or
// "closed" (closed_at presence) — the sessions table has no other
// lifecycle state for a finished worker run.
type TraceChild struct {
	SessionID string  `json:"session_id"`
	Agent     *string `json:"agent,omitempty"`
	Title     string  `json:"title,omitempty"`
	Status    string  `json:"status"`
}

// TraceCapabilities tells the SPA what it may render without guessing:
// the dump drawer entry renders only when CanReadDump is true.
type TraceCapabilities struct {
	DumpEnabled bool `json:"dump_enabled"`
	CanReadDump bool `json:"can_read_dump"`
}

// Trace is the GET .../trace response body.
type Trace struct {
	SessionID    string            `json:"session_id"`
	Turns        []TraceTurn       `json:"turns"`
	Aggregates   TraceAggregates   `json:"aggregates"`
	Children     []TraceChild      `json:"children"`
	Capabilities TraceCapabilities `json:"capabilities"`
}

// ---------- service methods ----------

// SessionTrace returns the audit timeline of one session.
//
// Authorization is the existing session-ownership story: the owner or
// an admin gets the timeline, everyone else gets ErrNotFound (404) —
// the same no-existence-leak semantics as ListMessages, via the same
// GetSession helper.
func (s *Service) SessionTrace(ctx context.Context, caller Caller, sessionID string) (*Trace, error) {
	if _, err := s.GetSession(ctx, caller, sessionID); err != nil {
		return nil, err
	}
	msgs, err := s.sessions.ListMessages(ctx, sessionID, 0)
	if err != nil {
		return nil, fmt.Errorf("aiops trace: list messages: %w", err)
	}
	kids, err := s.sessions.ListByParent(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("aiops trace: list children: %w", err)
	}
	return buildSessionTrace(sessionID, msgs, kids, caller.IsAdmin(), s.dumpFlagEnabled(ctx)), nil
}

// dumpFlagEnabled reads the ai_call_dump_enabled flag through the
// nil-safe provider (see trace_dump_seam.go). Unwired = off: the
// fail-safe direction — an assembly that never wired the flag must
// behave exactly like a deployment with the flag off.
func (s *Service) dumpFlagEnabled(ctx context.Context) bool {
	if s.dumpEnabled == nil {
		return false
	}
	return s.dumpEnabled(ctx)
}

// buildSessionTrace projects stored rows into the wire shape. Pure so
// the aggregate arithmetic is testable without a service instance.
//
// SWITCH POINT (tasks 3.4 / design D6): the aggregates below are
// computed from chat_messages at query time. When the ai-observability
// ledger lands (its tasks 1.5 / 2.1), this function's aggregate block
// can switch to ai_usage_records projections — the wire shape (Trace /
// TraceAggregates) stays identical, only this implementation changes.
// Both numbers share one source (the ObserveUsage fold), so the swap
// must not move a digit; the D1 columns and the ledger rows are
// written from the same observation point.
func buildSessionTrace(sessionID string, msgs []*model.Message, kids []*model.Session, isAdmin, dumpEnabled bool) *Trace {
	t := &Trace{
		SessionID: sessionID,
		Turns:     []TraceTurn{},
		Children:  []TraceChild{},
		Capabilities: TraceCapabilities{
			DumpEnabled: dumpEnabled,
			CanReadDump: dumpEnabled && isAdmin,
		},
	}

	// Sums and "was this component ever observed" flags. A component
	// nobody observed stays absent from tokens_total and disqualifies
	// cache_hit_ratio — NULL is "not observed", never 0.
	var (
		inputSum, outputSum, cacheReadSum, cacheWriteSum, reportedSum int64
		inputSeen, outputSeen, cacheReadSeen, cacheWriteSeen          bool
		reportedSeen                                                  bool
		costSum                                                       float64
		costSeen                                                      bool
		toolCount                                                     int64
	)
	var (
		firstStart time.Time
		lastEnd    time.Time
	)

	seq := int64(0)
	for _, m := range msgs {
		if m == nil || m.Role != model.RoleAssistant {
			continue
		}
		seq++
		turn := TraceTurn{
			Seq:       seq,
			MessageID: m.ID,
			Role:      m.Role,
			Status:    "success",
		}
		if m.Model != nil && *m.Model != "" {
			turn.Model = m.Model
		}
		if m.CreatedAt.IsZero() {
			// Defensive: a row without a timestamp carries no anchor.
			// (gorm rows always have one; the nil keeps the DTO honest
			// rather than emitting year-one.)
			turn.StartedAt = nil
		} else {
			started := m.CreatedAt
			turn.StartedAt = &started
			if firstStart.IsZero() {
				firstStart = m.CreatedAt
			}
			end := m.CreatedAt
			if m.DurationMs != nil {
				end = m.CreatedAt.Add(time.Duration(*m.DurationMs) * time.Millisecond)
			}
			lastEnd = end
		}

		tok := TraceTokens{}
		anyTok := false
		if m.PromptTokens != nil {
			tok.Input = int64Ptr(int64(*m.PromptTokens))
			inputSum += int64(*m.PromptTokens)
			inputSeen = true
			anyTok = true
		}
		if m.CompletionTokens != nil {
			tok.Output = int64Ptr(int64(*m.CompletionTokens))
			outputSum += int64(*m.CompletionTokens)
			outputSeen = true
			anyTok = true
		}
		if m.CacheReadTokens != nil {
			tok.CacheRead = int64Ptr(int64(*m.CacheReadTokens))
			cacheReadSum += int64(*m.CacheReadTokens)
			cacheReadSeen = true
			anyTok = true
		}
		if m.CacheWriteTokens != nil {
			tok.CacheWrite = int64Ptr(int64(*m.CacheWriteTokens))
			cacheWriteSum += int64(*m.CacheWriteTokens)
			cacheWriteSeen = true
			anyTok = true
		}
		if m.ReportedTotalTokens != nil {
			tok.ReportedTotal = int64Ptr(int64(*m.ReportedTotalTokens))
			reportedSum += int64(*m.ReportedTotalTokens)
			reportedSeen = true
			anyTok = true
		}
		if anyTok {
			turn.Tokens = &tok
		}
		if m.CostUSD != nil {
			turn.CostUSD = m.CostUSD
			costSum += *m.CostUSD
			costSeen = true
		}
		if m.DurationMs != nil {
			turn.DurationMs = m.DurationMs
		}
		if m.RequestID != nil && *m.RequestID != "" {
			turn.RequestID = m.RequestID
		}

		tcs := make([]TraceTurnToolCall, 0, len(m.ToolCalls))
		for _, tc := range m.ToolCalls {
			dto := TraceTurnToolCall{
				ID:     tc.ID,
				Name:   tc.ToolName,
				Status: tc.Status,
			}
			if tc.EndedAt != nil {
				ms := tc.EndedAt.Sub(tc.StartedAt).Milliseconds()
				dto.DurationMs = &ms
			}
			if tc.Error != nil && *tc.Error != "" {
				dto.Error = tc.Error
			}
			tcs = append(tcs, dto)
		}
		toolCount += int64(len(tcs))
		if len(tcs) > 0 {
			turn.ToolCalls = tcs
		}
		t.Turns = append(t.Turns, turn)
	}

	agg := TraceAggregates{
		Turns:     seq,
		LLMCalls:  seq, // D1: one assistant row is exactly one Completer call
		ToolCalls: toolCount,
	}
	if inputSeen || outputSeen || cacheReadSeen || cacheWriteSeen || reportedSeen {
		tt := TraceTokens{}
		if inputSeen {
			tt.Input = &inputSum
		}
		if outputSeen {
			tt.Output = &outputSum
		}
		if cacheReadSeen {
			tt.CacheRead = &cacheReadSum
		}
		if cacheWriteSeen {
			tt.CacheWrite = &cacheWriteSum
		}
		if reportedSeen {
			tt.ReportedTotal = &reportedSum
		}
		agg.TokensTotal = &tt
	}
	// cache_hit_ratio — present only when every participating component
	// has at least one observed value (spec 场景 "无缓存数据不造假").
	// intPtrIfPositive folds observed zeros to NULL on the write path,
	// so a seen component is a positive one; the denom guard is belt
	// and suspenders against a zero sum.
	if inputSeen && cacheReadSeen && cacheWriteSeen {
		if denom := inputSum + cacheReadSum + cacheWriteSum; denom > 0 {
			agg.CacheHitRatio = floatPtr(float64(cacheReadSum) / float64(denom))
		}
	}
	if costSeen {
		agg.CostTotal = &costSum
	}
	// wall_ms — first turn start → last turn end. Emitted when there is
	// more than one turn (the span exists regardless of durations), or
	// exactly one turn whose duration was observed (the span is that
	// call). A single duration-less turn has no honest wall clock.
	if seq > 0 && !firstStart.IsZero() && !lastEnd.IsZero() {
		if seq > 1 || lastEnd.After(firstStart) {
			wall := lastEnd.Sub(firstStart).Milliseconds()
			if wall >= 0 {
				agg.WallMs = &wall
			}
		}
	}
	t.Aggregates = agg

	for _, k := range kids {
		if k == nil {
			continue
		}
		child := TraceChild{
			SessionID: k.ID,
			Agent:     k.AgentID,
			Title:     k.Title,
			Status:    "open",
		}
		if child.Agent != nil && *child.Agent == "" {
			child.Agent = nil
		}
		if k.ClosedAt != nil {
			child.Status = "closed"
		}
		t.Children = append(t.Children, child)
	}
	return t
}

func int64Ptr(v int64) *int64 { return &v }

func floatPtr(v float64) *float64 { return &v }
