// rpc_events.go 把 PiG `--mode rpc` 的一行 stdout 翻译成驱动的内部事件
// （pig-runtime-adapter 切片 A.2）。
//
// 为什么单独成文件：此前驱动把 json.Unmarshal 直接对着 LifecycleEvent
// 解，等于要求 PiG 按 Manager 的内部形状输出——PiG v0.4.0 实测输出是
// 小驼峰的 `{"type":"message_end",…}`，解出来每行 Type 都不在六类闭集
// 里。翻译层把「PiG 怎么说」收敛在这一个纯函数里：输入一行字节与跨行
// 状态，输出零或多个事件草稿；身份字段（Sequence/RuntimeID/TenantID/
// TaskID/OccurredAt）由驱动填充，这里不碰。
//
// 翻译只处理 JSON，不 import PiG 的任何包——manager 模块明文禁止直接
// import github.com/MichaelKinsy/PiG（见 core/manager/go.mod 注释）。
// 字段形状以 PiG v0.4.0 的 cmd/pig/rpc_events.go（rpcAgentEvent）与
// cmd/pig/rpc_types.go 为准，不猜。
//
// 容错立场：PiG 会随版本增加事件类型，驱动不认识的类型**不能**判
// failed——那会让一次 PiG 升级把所有进程拒掉。不认识的行记录下来继续
// 读；只有 JSON 本身损坏才是流无效（ErrEventStreamInvalid 的既有路径）。
package pigruntime

import (
	"encoding/json"
	"fmt"
	"strings"
)

// PiG RPC 事件类型（cmd/pig/rpc_events.go 的 rpcAgentEvent 各 case）。
const (
	rpcTypeResponse = "response"

	rpcEventAgentStart          = "agent_start"
	rpcEventAgentEnd            = "agent_end"
	rpcEventAgentSettled        = "agent_settled"
	rpcEventTurnStart           = "turn_start"
	rpcEventTurnEnd             = "turn_end"
	rpcEventMessageStart        = "message_start"
	rpcEventMessageUpdate       = "message_update"
	rpcEventMessageEnd          = "message_end"
	rpcEventToolExecutionStart  = "tool_execution_start"
	rpcEventToolExecutionUpdate = "tool_execution_update"
	rpcEventToolExecutionEnd    = "tool_execution_end"
)

// PiG 的 stopReason 闭集（ai/types.go:342-348）：pending、stop、length、
// toolUse、error、aborted、deferred。消息没有 stopReason 时 PiG **不写这个
// 键**（cmd/pig/rpc_stop_reason_test.go 钉住的行为），所以零值 "" 不在闭集里，
// 翻译层按「未定」处理。
//
// 下面只声明翻译层要**分辨**的四个。另外三个——pending、toolUse、deferred
// ——对驱动都是同一件事「这一轮结束了但任务没有终态」，走 default 分支记一条
// 进度，不需要各自的名字；写成常量反而会让 deadcode 把它们报成不可达，因为
// 没有一行代码比较它们。它们是什么、在哪，记在这里就够了。
const (
	rpcStopStop    = "stop"
	rpcStopLength  = "length"
	rpcStopError   = "error"
	rpcStopAborted = "aborted"
)

// rpcCommandProbe / rpcCommandPrompt 是驱动自己会往 PiG stdin 写的两条
// 命令名，用来认领对应的 response。
const (
	rpcCommandProbe  = "get_state"
	rpcCommandPrompt = "prompt"
)

// rpcMessage 是 turn_end / message_end 里的 assistant 消息体，只取翻译
// 需要的字段（rpcAgentMessage 的 assistant 分支）。
type rpcMessage struct {
	Role         string `json:"role"`
	StopReason   string `json:"stopReason"`
	ErrorMessage string `json:"errorMessage"`
}

// rpcEvent 是一行 PiG RPC 输出的松散解码。PiG 的事件形状很多
// （message_update / compaction_* / auto_retry_* …），这里不逐一定义，
// 认不出来的走 unknown 分支。
type rpcEvent struct {
	Type string `json:"type"`

	// response 类（rpc_types.go RPCResponse）。Command 在未知命令的响应里
	// 可能是任意 JSON 值（rpcUnknownCommandResponse），所以用 RawMessage。
	ID      json.RawMessage `json:"id"`
	Command json.RawMessage `json:"command"`
	Success bool            `json:"success"`
	Error   string          `json:"error"`

	Message *rpcMessage `json:"message"`

	// tool_execution_start / end。
	ToolCallID string `json:"toolCallId"`
	ToolName   string `json:"toolName"`
	IsError    bool   `json:"isError"`

	// agent_end。
	WillRetry bool `json:"willRetry"`
}

// rpcStreamState 是跨行累积的翻译状态。一个 LifecycleEvent 通道对应
// 一次 PiG 进程，所以状态按进程持有、只在驱动的单个读取 goroutine 里
// 访问，不加锁；进程退出后的兜底路径也由同一 goroutine 执行。
type rpcStreamState struct {
	// turnEndSeen 记录本轮是否收到过最终轮的 turn_end（非 toolUse）。
	turnEndSeen bool
	// pending 是最终轮 turn_end 已定、等 agent_settled 收尾的终态。
	// 驱动的退出兜底在进程没等到 agent_settled 就结束时也取它——
	// turn_end(aborted) 之后进程被 kill，终态仍应是 cancelled 而不是
	// 「exited without terminal event」的 failed。
	pending *TerminalResult
	// terminalEmitted 防止终态之后再发第二个终态。
	terminalEmitted bool
}

// rpcTranslation 是一行输出的翻译结果。
type rpcTranslation struct {
	// events 是翻译出的事件草稿，类型已归一到六类闭集；身份字段未填。
	events []LifecycleEvent
	// invalid 为真表示这一行不是合法 JSON 对象，流无效。
	invalid bool
	// unknown 为真表示行是合法 JSON 但驱动不认识——只记录，不判失败。
	unknown bool
	// settled 为真表示这一行是 agent_settled，一轮彻底结束。
	settled bool
}

// translateRPCLine 是翻译层的纯函数入口。state 可为 nil（单行无状态
// 翻译，测试用）；nil 时最终轮 turn_end 直接返回终态。
func translateRPCLine(state *rpcStreamState, line []byte) rpcTranslation {
	var event rpcEvent
	if err := json.Unmarshal(line, &event); err != nil {
		return rpcTranslation{invalid: true}
	}
	if event.Type == "" {
		// 合法 JSON 但没有 type：PiG 的每一行都带 type，没有的就是驱动
		// 不认识的输出——按 unknown 记录，不按损坏处理。
		return rpcTranslation{unknown: true}
	}

	switch event.Type {
	case rpcTypeResponse:
		return translateRPCResponse(&event)
	case rpcEventMessageEnd:
		return translateRPCMessageEnd(&event)
	case rpcEventToolExecutionStart, rpcEventToolExecutionEnd:
		return translateRPCToolExecution(&event)
	case rpcEventTurnEnd:
		return translateRPCTurnEnd(state, &event)
	case rpcEventAgentEnd:
		return translateRPCAgentEnd(state, &event)
	case rpcEventAgentSettled:
		return translateRPCAgentSettled(state)
	case rpcEventAgentStart, rpcEventTurnStart, rpcEventMessageStart, rpcEventMessageUpdate,
		rpcEventToolExecutionUpdate:
		// 开始类与流式增量（message_update 是每个 token 片一条、
		// tool_execution_update 是工具的 partialResult）只是边界/增量标记，
		// 不携带比前后事件更多的信息；逐条翻成 progress 只会刷屏。
		return rpcTranslation{}
	default:
		return rpcTranslation{unknown: true}
	}
}

// translateRPCResponse 处理 response 类。get_state 的成功响应是驱动自己
// 发的就绪探针——PiG 不发 registered，进程「起来了且能应答」这个事实
// 只能从它合成注册。其余成功响应（prompt 的 started 确认）不产生事件。
// 失败响应是 PiG 拒绝了一条命令的证据——不能静默吞掉，进一条 progress
// 事件的 Detail 留痕。
func translateRPCResponse(event *rpcEvent) rpcTranslation {
	command := rpcCommandName(event.Command)
	if !event.Success {
		return rpcTranslation{events: []LifecycleEvent{{
			Type:   LifecycleEventProgress,
			Detail: fmt.Sprintf("command %q rejected: %s", command, event.Error),
		}}}
	}
	if command != rpcCommandProbe {
		return rpcTranslation{}
	}
	return rpcTranslation{events: []LifecycleEvent{{Type: LifecycleEventRegistered}}}
}

// translateRPCMessageEnd 把 assistant 的 message_end 映射成 progress。
// system / user 消息的 message_end 是 PiG 回放上下文，不是进度。
//
// 最终轮的 assistant message_end 带着与 turn_end 相同的 stopReason，但它
// 先于 turn_end 到达，且在 toolUse 轮里它只是「模型决定调工具」。终态
// 只在 turn_end + agent_settled 上合成（见 translateRPCTurnEnd），这里
// 一律按进度处理，不抢跑。
func translateRPCMessageEnd(event *rpcEvent) rpcTranslation {
	if event.Message == nil || event.Message.Role != "assistant" {
		return rpcTranslation{}
	}
	detail := "assistant message end"
	if event.Message.StopReason != "" {
		detail += " (stopReason=" + event.Message.StopReason + ")"
	}
	return rpcTranslation{events: []LifecycleEvent{{
		Type:   LifecycleEventProgress,
		Detail: detail,
	}}}
}

// translateRPCToolExecution 把工具调用的起止映射成 progress，带上工具
// 名。工具调用的治理（裁决、台账、审计）在网关，不在这条流上——这里
// 只是进度观察。
func translateRPCToolExecution(event *rpcEvent) rpcTranslation {
	verb := "start"
	if event.Type == rpcEventToolExecutionEnd {
		verb = "end"
	}
	detail := "tool " + verb + ": " + event.ToolName
	if event.Type == rpcEventToolExecutionEnd && event.IsError {
		detail += " (isError)"
	}
	return rpcTranslation{events: []LifecycleEvent{{
		Type:   LifecycleEventProgress,
		Detail: detail,
	}}}
}

// translateRPCTurnEnd 由 stopReason 决定终态方向：
//
//	stop / length      → completed（length 是输出到上限、模型自己停的，
//	                     PiG 视为正常结束）
//	error              → failed，FailureReason 带 PiG 的 errorMessage
//	aborted            → cancelled
//	toolUse            → 中间轮（模型要调工具），progress，不是终态
//	pending / deferred → 未定，progress
//
// 最终轮的终态**不在这里发出**：PiG 在 error 后可能自动重试（agent_end
// 的 willRetry=true），提前发终态会把一次最终成功的执行记成失败。这里
// 只把裁决存进 state.pending，等 agent_settled 确认不会再有重试再发。
func translateRPCTurnEnd(state *rpcStreamState, event *rpcEvent) rpcTranslation {
	stop := ""
	if event.Message != nil {
		stop = event.Message.StopReason
	}
	switch stop {
	case rpcStopStop, rpcStopLength, rpcStopError, rpcStopAborted:
		terminal := TerminalResult{State: TerminalSucceeded, Sanitized: true}
		switch stop {
		case rpcStopError:
			terminal.State = TerminalFailed
			terminal.FailureReason = pigFailureReason(event.Message)
		case rpcStopAborted:
			terminal.State = TerminalCancelled
			terminal.FailureReason = "pig turn aborted"
		}
		if state == nil {
			return rpcTranslation{events: []LifecycleEvent{{
				Type: terminalTypeOf(terminal.State), Terminal: &terminal,
				Detail: rpcTurnEndDetail(stop, terminal.FailureReason),
			}}}
		}
		state.turnEndSeen = true
		state.pending = &terminal
		// 最终轮的 turn_end 本身也留一条进度，终态等 agent_settled。
		return rpcTranslation{events: []LifecycleEvent{{
			Type: LifecycleEventProgress, Detail: rpcTurnEndDetail(stop, terminal.FailureReason),
		}}}
	default:
		detail := "turn end"
		if stop != "" {
			detail += " (stopReason=" + stop + ")"
		}
		return rpcTranslation{events: []LifecycleEvent{{Type: LifecycleEventProgress, Detail: detail}}}
	}
}

// translateRPCAgentEnd 读 willRetry：为 true 时丢弃 pending 的终态——
// PiG 要重试，这一轮的 error 不是最终结果。
func translateRPCAgentEnd(state *rpcStreamState, event *rpcEvent) rpcTranslation {
	if state != nil && event.WillRetry {
		state.pending = nil
		state.turnEndSeen = false
	}
	return rpcTranslation{}
}

// translateRPCAgentSettled 在 agent_settled 上发出 pending 的终态。
// agent_settled 表示一轮彻底结束、不会再有重试，是「可以收尾」的信号。
//
// 没有任何最终轮 turn_end 就 settled（PiG 在 prompt 之前就结束、或被
// 扩展终止）时不发终态，交给驱动的进程退出兜底。
func translateRPCAgentSettled(state *rpcStreamState) rpcTranslation {
	result := rpcTranslation{settled: true}
	if state == nil || state.pending == nil || state.terminalEmitted {
		return result
	}
	terminal := *state.pending
	state.pending = nil
	state.terminalEmitted = true
	result.events = []LifecycleEvent{{
		Type:     terminalTypeOf(terminal.State),
		Detail:   "agent settled",
		Terminal: &terminal,
	}}
	return result
}

// takePendingTerminal 供驱动的退出兜底路径调用：进程没等到 agent_settled
// 就结束时，把 turn_end 已定的终态交出来，别让 turn_end(aborted) 之后
// 被 kill 的进程被记成「exited without terminal event」的 failed。
func (s *rpcStreamState) takePendingTerminal() *TerminalResult {
	if s == nil || s.pending == nil {
		return nil
	}
	terminal := s.pending
	s.pending = nil
	s.terminalEmitted = true
	return terminal
}

// rpcTurnEndDetail 是 turn_end 进度事件的说明：stopReason 加上已定的
// 失败理由（如果有）。
func rpcTurnEndDetail(stop, failureReason string) string {
	detail := "turn end (stopReason=" + stop + ")"
	if failureReason != "" {
		detail += ": " + failureReason
	}
	return detail
}

// pigFailureReason 把 PiG 的 errorMessage 转成驱动的 FailureReason。
// 空 errorMessage 也要有理由（TerminalResult.Validate 要求 failed 必带
// FailureReason），退到 stopReason 本身。
func pigFailureReason(message *rpcMessage) string {
	if message != nil && message.ErrorMessage != "" {
		return "pig turn error: " + message.ErrorMessage
	}
	return "pig turn error"
}

func terminalTypeOf(state TerminalState) LifecycleEventType {
	switch state {
	case TerminalSucceeded:
		return LifecycleEventCompleted
	case TerminalCancelled:
		return LifecycleEventCancelled
	default:
		return LifecycleEventFailed
	}
}

// rpcCommandName 把 response.command 的 RawMessage 还原成字符串。PiG
// 正常写的是 JSON 字符串，未知命令的响应里可能是任意 JSON；解不出
// 字符串就原样显示。
func rpcCommandName(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "?"
	}
	var name string
	if err := json.Unmarshal(raw, &name); err != nil {
		return strings.TrimSpace(string(raw))
	}
	return name
}
