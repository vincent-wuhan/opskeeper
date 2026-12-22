package pigruntime

import (
	"strings"
	"testing"
	"time"
)

// TestTranslateRPCLineMapsAgentEventsToLifecycleTypes 是切片 A.2 的映射
// 表：PiG `--mode rpc` 的每一类事件翻译成驱动内部事件时，类型必须落在
// LifecycleEventType 六类闭集内，或者明确不产生事件。无法识别的类型不能
// 判 failed——PiG 会随版本增加事件类型，驱动不能因此拒绝整个进程。
func TestTranslateRPCLineMapsAgentEventsToLifecycleTypes(t *testing.T) {
	cases := []struct {
		name     string
		line     string
		want     []LifecycleEventType
		unknown  bool
		terminal TerminalState
		// detail 是期望出现在事件 Detail 里的子串：失败响应的证据、
		// 工具名、终态的 errorMessage。
		detail string
	}{
		{
			name: "get_state success is the readiness probe",
			line: `{"id":"probe-1","type":"response","command":"get_state","success":true,"data":{"sessionId":"s1","isStreaming":false}}`,
			want: []LifecycleEventType{LifecycleEventRegistered},
		},
		{
			name: "other success response produces nothing",
			line: `{"id":"p1","type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}`,
			want: nil,
		},
		{
			name:   "failed response is kept as progress evidence",
			line:   `{"id":"p1","type":"response","command":"prompt","success":false,"error":"No API key found for anthropic"}`,
			want:   []LifecycleEventType{LifecycleEventProgress},
			detail: `command "prompt" rejected: No API key found for anthropic`,
		},
		{
			name:   "parse failure has no id and still leaves evidence",
			line:   `{"type":"response","command":"parse","success":false,"error":"Failed to parse command: x"}`,
			want:   []LifecycleEventType{LifecycleEventProgress},
			detail: `command "parse" rejected: Failed to parse command: x`,
		},
		{
			name: "agent_start is not progress",
			line: `{"type":"agent_start"}`,
			want: nil,
		},
		{
			name: "turn_start is not progress",
			line: `{"type":"turn_start"}`,
			want: nil,
		},
		{
			name: "system message_end is not progress",
			line: `{"type":"message_end","message":{"role":"system","content":"","timestamp":1}}`,
			want: nil,
		},
		{
			name: "user message_end is not progress",
			line: `{"type":"message_end","message":{"role":"user","content":"say hi","timestamp":1}}`,
			want: nil,
		},
		{
			name: "assistant message_end before turn_end is progress",
			line: `{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"anthropic: HTTP 401: authentication_error: invalid x-api-key","timestamp":1}}`,
			want: []LifecycleEventType{LifecycleEventProgress},
		},
		{
			name:   "tool_execution_start is progress and names the tool",
			line:   `{"type":"tool_execution_start","toolCallId":"c1","toolName":"read","args":{"path":"a.go"}}`,
			want:   []LifecycleEventType{LifecycleEventProgress},
			detail: "read",
		},
		{
			name:   "tool_execution_end is progress",
			line:   `{"type":"tool_execution_end","toolCallId":"c1","toolName":"read","result":{"content":[],"isError":false},"isError":false}`,
			want:   []LifecycleEventType{LifecycleEventProgress},
			detail: "read",
		},
		{
			name:     "turn_end stop is completed",
			line:     `{"type":"turn_end","message":{"role":"assistant","content":[],"stopReason":"stop","timestamp":1},"toolResults":[]}`,
			want:     []LifecycleEventType{LifecycleEventCompleted},
			terminal: TerminalSucceeded,
		},
		{
			name:     "turn_end error is failed and carries errorMessage",
			line:     `{"type":"turn_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"anthropic: HTTP 401: authentication_error: invalid x-api-key","timestamp":1},"toolResults":[]}`,
			want:     []LifecycleEventType{LifecycleEventFailed},
			terminal: TerminalFailed,
			detail:   "anthropic: HTTP 401: authentication_error: invalid x-api-key",
		},
		{
			name:     "turn_end aborted is cancelled",
			line:     `{"type":"turn_end","message":{"role":"assistant","content":[],"stopReason":"aborted","timestamp":1},"toolResults":[]}`,
			want:     []LifecycleEventType{LifecycleEventCancelled},
			terminal: TerminalCancelled,
		},
		{
			name: "turn_end toolUse is an intermediate turn and keeps going",
			line: `{"type":"turn_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"read"}],"stopReason":"toolUse","timestamp":1},"toolResults":[{"role":"toolResult","toolCallId":"c1","toolName":"read","content":[],"isError":false,"timestamp":1}]}`,
			want: []LifecycleEventType{LifecycleEventProgress},
		},
		{
			name:    "unknown event type is recorded, not fatal",
			line:    `{"type":"some_future_event","x":1}`,
			want:    nil,
			unknown: true,
		},
		{
			name:    "line without type is unknown",
			line:    `{"id":"x","foo":1}`,
			want:    nil,
			unknown: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := translateRPCLine(nil, []byte(tc.line))
			if result.invalid {
				t.Fatalf("translateRPCLine() marked a well-formed line invalid: %q", tc.line)
			}
			if result.unknown != tc.unknown {
				t.Fatalf("unknown = %v, want %v", result.unknown, tc.unknown)
			}
			if len(result.events) != len(tc.want) {
				t.Fatalf("events = %+v, want %v", typesOf(result.events), tc.want)
			}
			for i, event := range result.events {
				if event.Type != tc.want[i] {
					t.Fatalf("events[%d].Type = %s, want %s", i, event.Type, tc.want[i])
				}
				// 身份字段（Sequence/RuntimeID/TenantID/TaskID/OccurredAt）由
				// 驱动填充，翻译层不得预填。
				if event.Sequence != 0 || event.RuntimeID != "" || event.TenantID != "" ||
					event.TaskID != "" || !event.OccurredAt.IsZero() {
					t.Fatalf("events[%d] pre-filled driver-owned identity: %+v", i, event)
				}
			}
			if tc.terminal != "" {
				if len(result.events) != 1 || result.events[0].Terminal == nil {
					t.Fatalf("terminal case produced %+v", result.events)
				}
				got := result.events[0].Terminal
				if got.State != tc.terminal {
					t.Fatalf("Terminal.State = %s, want %s", got.State, tc.terminal)
				}
				if !got.Sanitized {
					t.Fatalf("Terminal.Sanitized = false, want true")
				}
				if got.State == TerminalFailed && got.FailureReason == "" {
					t.Fatal("failed terminal carries no FailureReason")
				}
				// CompletedAt 由驱动在发出时填充（TerminalResult.Validate
				// 要求非零），翻译层不碰时间字段。
				if !got.CompletedAt.IsZero() {
					t.Fatalf("translation pre-filled Terminal.CompletedAt = %v", got.CompletedAt)
				}
				filled := *got
				filled.CompletedAt = time.Now().UTC()
				if err := filled.Validate(); err != nil {
					t.Fatalf("Terminal.Validate() after driver fill = %v", err)
				}
			} else if len(result.events) == 1 && result.events[0].Terminal != nil {
				t.Fatalf("non-terminal case produced a Terminal: %+v", result.events[0].Terminal)
			}
			if tc.detail != "" {
				if len(result.events) != 1 || !strings.Contains(result.events[0].Detail, tc.detail) {
					t.Fatalf("detail %q not found in %+v", tc.detail, result.events)
				}
			}
		})
	}
}

func typesOf(events []LifecycleEvent) []LifecycleEventType {
	out := make([]LifecycleEventType, 0, len(events))
	for _, event := range events {
		out = append(out, event.Type)
	}
	return out
}

// TestTranslateRPCLineRejectsBrokenJSON 钉住：无法识别的事件**类型**可以
// 放行，但 JSON 本身损坏的行仍是流无效——沿用 ErrEventStreamInvalid 的
// 既有路径，不能被「不认识的行不判 failed」顺带放过去。
func TestTranslateRPCLineRejectsBrokenJSON(t *testing.T) {
	for _, line := range []string{`{not-json`, ``, `[]`, `"string"`, `{"type":123}`} {
		result := translateRPCLine(nil, []byte(line))
		if !result.invalid {
			t.Fatalf("translateRPCLine(%q) accepted a broken line", line)
		}
		if len(result.events) != 0 {
			t.Fatalf("translateRPCLine(%q) emitted events for a broken line", line)
		}
	}
}

// TestTranslateRPCLineTracksTurnOutcomeAcrossRetry 断言终态合成的时序：
// 一轮里可能有多个 turn_end（工具调用轮 stopReason=toolUse 不是终轮）；
// 最终轮之后 agent_end.willRetry=false 才确认可以收尾，终态在
// agent_settled 上发出——这是「一轮彻底结束、不会再有重试」的信号。
func TestTranslateRPCLineTracksTurnOutcomeAcrossRetry(t *testing.T) {
	state := &rpcStreamState{}
	feed := func(line string) []LifecycleEvent {
		return translateRPCLine(state, []byte(line)).events
	}
	if got := feed(`{"type":"turn_start"}`); len(got) != 0 {
		t.Fatalf("turn_start produced %+v", got)
	}
	// 工具调用轮：turn_end(toolUse) 是进度，不是终态。
	if got := feed(`{"type":"turn_end","message":{"role":"assistant","stopReason":"toolUse","timestamp":1},"toolResults":[]}`); len(got) != 1 || got[0].Type != LifecycleEventProgress {
		t.Fatalf("toolUse turn_end = %+v, want one progress", got)
	}
	// 一个会重试的 error 轮：turn_end(error) 只留进度、不发终态；
	// agent_end.willRetry=true 把它作废。
	if got := feed(`{"type":"turn_end","message":{"role":"assistant","stopReason":"error","errorMessage":"HTTP 429"},"toolResults":[]}`); len(got) != 1 || got[0].Type != LifecycleEventProgress || got[0].Terminal != nil {
		t.Fatalf("retryable error turn_end = %+v, want one progress without terminal", got)
	}
	if !state.turnEndSeen || state.pending == nil {
		t.Fatal("turn_end(error) did not stage a pending terminal")
	}
	if got := feed(`{"type":"agent_end","messages":[],"willRetry":true}`); len(got) != 0 {
		t.Fatalf("agent_end(willRetry) produced %+v, want nothing", got)
	}
	if state.pending != nil || state.turnEndSeen {
		t.Fatal("agent_end(willRetry=true) did not drop the staged terminal")
	}
	// 重试轮成功收尾：turn_end(stop) 先存，agent_settled 才发。
	if got := feed(`{"type":"turn_end","message":{"role":"assistant","stopReason":"stop","timestamp":2},"toolResults":[]}`); len(got) != 1 || got[0].Terminal != nil {
		t.Fatalf("final turn_end produced %+v, want one progress without terminal", got)
	}
	if got := feed(`{"type":"agent_end","messages":[],"willRetry":false}`); len(got) != 0 {
		t.Fatalf("agent_end produced %+v before agent_settled", got)
	}
	got := feed(`{"type":"agent_settled"}`)
	if len(got) != 1 || got[0].Type != LifecycleEventCompleted || got[0].Terminal == nil || got[0].Terminal.State != TerminalSucceeded {
		t.Fatalf("agent_settled = %+v, want one completed terminal", got)
	}
	// 终态之后再来事件不再产生第二个终态。
	if got := feed(`{"type":"agent_settled"}`); len(got) != 0 {
		t.Fatalf("second agent_settled produced %+v", got)
	}
}

// TestTranslateRPCLineFallsBackToExitWhenNoTurnEnd 断言：进程一个
// turn_end 都没发就结束时，终态由驱动的退出码兜底合成（沿用现有的
// 「exited without terminal event」路径）——翻译层只负责报告「没有终态」。
func TestTranslateRPCLineFallsBackToExitWhenNoTurnEnd(t *testing.T) {
	state := &rpcStreamState{}
	for _, line := range []string{
		`{"id":"p1","type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}`,
		`{"type":"agent_start"}`,
		`{"type":"turn_start"}`,
	} {
		if got := translateRPCLine(state, []byte(line)).events; len(got) != 0 {
			t.Fatalf("%s produced %+v", line, got)
		}
	}
	if state.terminalEmitted {
		t.Fatal("terminalEmitted without a turn_end")
	}
}

// TestRPCStreamStateHandsPendingTerminalToExitFallback 断言退出兜底：
// turn_end(aborted) 之后进程没等到 agent_settled 就被 kill，驱动在
// 退出路径上仍要把已定的 cancelled 终态发出去，而不是记成 failed。
func TestRPCStreamStateHandsPendingTerminalToExitFallback(t *testing.T) {
	state := &rpcStreamState{}
	translateRPCLine(state, []byte(`{"type":"turn_end","message":{"role":"assistant","stopReason":"aborted"},"toolResults":[]}`))
	pending := state.takePendingTerminal()
	if pending == nil || pending.State != TerminalCancelled {
		t.Fatalf("takePendingTerminal() = %+v, want cancelled", pending)
	}
	if state.takePendingTerminal() != nil {
		t.Fatal("takePendingTerminal() handed out the terminal twice")
	}
	if !state.terminalEmitted {
		t.Fatal("terminalEmitted not set after handing out the terminal")
	}
	empty := &rpcStreamState{}
	if empty.takePendingTerminal() != nil {
		t.Fatal("empty state handed out a terminal")
	}
}
