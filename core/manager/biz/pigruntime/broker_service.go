// broker_service.go 是 Manager 侧的执行通道：承载工具实现的 PiG 扩展把
// wire.ToolRequest 经 wire.ToolSocketEnv 送进来，Manager 裁决后执行、把
// wire.ToolReply 回出去。
//
// 为什么 gate 放行了这里还要再裁决一次（与 core/edge/toolbroker 同一条
// 理由）：gate 是 PiG 进程内的扩展，一个替换掉那个扩展的包就能让「能不能
// 跑」的检查沉默；broker 是宿主代码，只按名字可达。所以一次调用会被裁决
// 两次——gate 通道（扩展主动问）与 broker 通道（执行前强制）——两次都过
// ToolGateway 的七道闸、两次都落台账。这不是重复，是纵深防御：能绕过前者
// 的路径绕不过后者。
//
// 结果只走这条通道。PiG 的 tool_call 事件只能承载 {"block", "reason"}，
// 承载不了工具结果，所以 gate 通道永远不搬运结果。
//
// 身份仍以 Manager 的记录为准（OQ-3）：ToolRequest 里的 SessionID 只是
// 查找键，裁决用的作用域来自 TaskScope——与 gate 通道同一个投影。
package pigruntime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/wire"
)

// serveTool 是执行通道的接受循环。
func (c *TaskChannels) serveTool() {
	c.tool.serveLoop(c.handleTool)
}

// handleTool 服务执行通道上的一条连接。
//
// 与 gate 通道一样，一个连接带多次调用：承载工具的扩展持有一条连接，
// 模型每调一次工具问一次。
func (c *TaskChannels) handleTool(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReaderSize(conn, 64*1024)
	writer := bufio.NewWriter(conn)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(c.opts.Timeout))
		line, err := readPrivateLine(reader)
		if err != nil {
			if !errors.Is(err, io.EOF) && c.log != nil {
				c.log.Warn("pig tool socket read failed", "err", err.Error())
			}
			return
		}
		if len(line) == 0 {
			continue
		}
		body, err := json.Marshal(c.dispatch(line))
		if err != nil {
			body = []byte(`{"error":"the host could not encode this tool's result"}`)
		}
		if err := writeLine(conn, writer, body); err != nil {
			return
		}
	}
}

// dispatch 把一行 ToolRequest 变成一行 ToolReply。
//
// 每一条出口要么是「允许且已执行」的结果，要么是错误。读不懂的一行、
// 空工具名、裁决拒绝、裁决报错、台账写不进、工具自己失败——都落在错误
// 这一侧。没有一条路径在没执行的情况下报告成功。
func (c *TaskChannels) dispatch(line []byte) wire.ToolReply {
	var request wire.ToolRequest
	if err := json.Unmarshal(line, &request); err != nil {
		return wire.ToolReply{Error: "the host could not read that tool call"}
	}
	if request.ToolName == "" {
		return wire.ToolReply{Error: "a tool call with no name cannot be run"}
	}

	ctx, cancel := context.WithTimeout(context.Background(), c.opts.Timeout)
	defer cancel()

	// 一次裁决一次执行：Execute 内部先跑 Admit（七道闸），放行才分发、
	// 分发后回填收尾行。不在外面先调一次 Admit——那会让 broker 这一侧
	// 对同一次调用裁决两遍、落两行、吃两次限流额度。
	outcome := c.gateway.Execute(ctx, c.scope.project(request.ToolName, request.Arguments))
	return toolReplyOf(outcome)
}

// toolReplyOf 把网关的执行结果翻译成执行协议的一行。
//
// 拒绝与失败都是 Error：模型把两者都读成「这次没成」，而一个分不清「工具
// 坏了」和「宿主说不」的模型会去重试一次拒绝。区别保留在台账里——
// decision 与 status 两列各自回答各自的问题，模型只需要知道这次没成。
func toolReplyOf(outcome ExecuteOutcome) wire.ToolReply {
	switch outcome.Admit.Decision {
	case AdmitBlocked:
		return wire.ToolReply{Error: denyReasonText(outcome.Admit.DenyReason)}
	case AdmitProposalRequired:
		return wire.ToolReply{
			Error: "this call was recorded as a proposal and is waiting for a human; " +
				"it was not run in this round",
		}
	}
	if outcome.Err != nil {
		return wire.ToolReply{Error: outcome.Err.Error()}
	}
	if !json.Valid([]byte(outcome.Result)) {
		// 工具的结果必须是模型能读的东西。编不出来就当它失败，而不是把
		// 一段坏字节塞进模型的上下文。
		return wire.ToolReply{Error: "the tool's result was not JSON this agent could read"}
	}
	return wire.ToolReply{Result: json.RawMessage(outcome.Result)}
}
