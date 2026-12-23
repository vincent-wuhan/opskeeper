// gate_service.go 是 pig-runtime-adapter 切片 B 的 Manager 侧裁决服务：
// PiG 子进程发起的工具调用经 unix socket 送进来，Manager 用**自己在任务
// Launch 时钉住的记录**裁决。它只回答一个问题——「这次调用能不能跑」。
//
// 它是 OQ-1 的落点：不复用 core/edge/policygate（manager 不链接节点面，
// 且 policygate 不知道「这次调用属于哪个任务、钉死了哪个事件和哪些资源」，
// 见 design.md 的对比表），而是新写一个薄适配器把 wire.GateRequest 接到
// 已有的 ToolGateway 上——七道闸正是为 Manager 的治理事实设计的。
//
// 裁决与执行是两条通道（与节点面同形）：gate 通道由 PiG 进程内的
// opskeeper-gate 扩展主动来问；broker 通道（broker_service.go）由承载工具
// 实现的扩展来要结果，并且**自己也过一遍闸**才执行。gate 只答「能不能
// 跑」、不搬运结果，因为 PiG 的 tool_call 事件只能承载 {"block", "reason"}，
// 承载不了工具结果。
//
// 三条立场贯穿全文件：
//
//  1. **身份以 Manager 的记录为准（OQ-3）。** 调用方自报的 SessionID 只是
//     查找键：裁决用的租户、角色、事件作用域、资源作用域全部来自
//     TaskScope——那是驱动在 Launch 时从 LaunchRequest 钉下来的东西。
//     一个伪造的 SessionID 换不到身份，因为它连裁决的输入都进不去。
//  2. **失败闭合。** 读不懂的一行、空工具名、裁决报错、台账写不进、超时——
//     每一条都是拒绝，没有一条是放行。
//  3. **socket 私有。** socket 建在 0700 的目录里，文件本身 0600；进程
//     结束时目录与 socket 一起清掉。一个别的本地账号能连上的裁决 socket
//     是一条比「能跑工具」更宽的门。
package pigruntime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/wire"
)

const (
	// maxPrivateLine 是私有 socket 上一行请求的上限。1 MiB 远高于任何合法
	// 工具调用，又远低于任何值得防的东西——不设上限的读端就是给乱发数据
	// 的调用方留的一个无界分配。
	maxPrivateLine = 1 << 20

	// defaultAdjudicationTimeout 是一次裁决的时限。它是天花板不是预算：
	// 模型正在等，一个迟迟不来的裁决和一个不来的裁决没有区别。
	defaultAdjudicationTimeout = 30 * time.Second

	// privateWriteTimeout 是一次回复的时限。回复写出去时活已经干完了，
	// 所以它很短。
	privateWriteTimeout = 10 * time.Second

	// gateSocketName / toolSocketName 是两条通道在私有目录里的文件名。
	gateSocketName = "gate.sock"
	toolSocketName = "tool.sock"
)

// ErrGateScopeInvalid 表示任务作用域缺必要治理事实：裁决没有输入就是
// 没有裁决。
var ErrGateScopeInvalid = errors.New("pigruntime: gate task scope is invalid")

// TaskScope 是 Manager 在任务 Launch 时钉住的治理事实。它是裁决的**唯一**
// 身份来源：子进程自报的一切（SessionID、进程环境里的 PIG_TASK_ID）都只是
// 查找键，不参与裁决。
type TaskScope struct {
	// TaskID 是这次执行的 Manager 侧任务标识。
	TaskID string
	// Semantics 是 LaunchRequest.Semantics 的原样投影：租户、角色、事件
	// 作用域、会话与轮次。
	Semantics RuntimeSemantics
	// Snapshot 是准入时固定的发布与沙箱快照：两枚摘要与只读边界的来源。
	Snapshot ExecutionSnapshot
	// Manifest 是当前生效的发布清单。它同时是身份翻译的声明侧与调用
	// 类别/资源作用域的来源——调用方不上报类别（wire.GateRequest 与
	// wire.ToolRequest 里都没有这个字段），所以类别只能来自 Manager 自己
	// 的清单。
	Manifest CapabilityManifest
	// Exposed 是该角色此刻的对账暴露集（ReconcileCapabilities 的输出）。
	Exposed []ExposedTool
}

// validate 要求作用域带齐裁决所需的每一件治理事实：任务、租户、角色、
// 事件，以及与快照同源的清单。
func (s TaskScope) validate() error {
	if s.TaskID == "" || s.Semantics.TaskID == "" {
		return ErrGateScopeInvalid
	}
	if err := s.Semantics.Validate(); err != nil {
		return ErrGateScopeInvalid
	}
	if s.Semantics.IncidentID == "" {
		return ErrGateScopeInvalid
	}
	if err := s.Manifest.Validate(); err != nil {
		return ErrGateScopeInvalid
	}
	// 清单与快照必须同源：暴露集是按这份清单对账出来的，摘要对不上就
	// 意味着裁决用的声明侧与准入时固定的那份不是同一份。
	if s.Snapshot.CapabilityDigest == "" ||
		ComputeCapabilityDigest(s.Manifest) != s.Snapshot.CapabilityDigest {
		return ErrGateScopeInvalid
	}
	return nil
}

// workerIdentity 是这次执行的 worker 标识。与 Scope 同源：小队身份优先，
// 否则用任务标识（PiG 子进程一次执行就是一个 worker）。
func (s TaskScope) workerIdentity() string {
	if s.Semantics.TeamID != "" {
		return s.Semantics.TeamID
	}
	return s.Semantics.TaskID
}

// project 把子进程自报的（工具名, 参数）投影成网关要的 ToolCallRequest。
//
// 治理事实（租户、角色、事件作用域、worker、发布与能力摘要）全部取自
// Manager 自己的作用域；调用方能提供的只有一个工具名和一组参数。两条
// 通道（gate 与 broker）共用这一个投影，所以它们裁决的是同一件事。
func (s TaskScope) project(runtimeToolID string, arguments map[string]any) ToolCallRequest {
	// 声明侧事实：类别与资源作用域来自 Manager 的清单，不来自子进程。
	// 协议里没有类别字段，子进程也没有可信的资源字段。
	declared, found := s.declarationOf(runtimeToolID)
	reportedClass := ToolClassReadOnly
	resourceID := ""
	if found {
		reportedClass = declared.Class
		resourceID = declared.ResourceScope
	}
	// 参数只落哈希：网关的台账与审计要的是「可比对」，不是「可重放」。
	if arguments == nil {
		arguments = map[string]any{}
	}
	encoded, err := json.Marshal(arguments)
	if err != nil {
		// 编不出来说明参数不是可编码的 JSON 对象；按空参数记哈希，而不是
		// 让整次调用崩在投影阶段。
		encoded = []byte("{}")
	}
	return ToolCallRequest{
		RuntimeToolID:    runtimeToolID,
		ReportedClass:    reportedClass,
		Scope:            s.Semantics,
		Worker:           s.workerIdentity(),
		IncidentID:       s.Semantics.IncidentID,
		ResourceID:       resourceID,
		ParametersSHA256: HashToolPayload(string(encoded)),
		ReleaseDigest:    s.Snapshot.Release.ArtifactDigest,
		CapabilityDigest: s.Snapshot.CapabilityDigest,
		CalledAt:         time.Now().UTC(),
	}
}

// declarationOf 取出清单里这条 RuntimeToolID 的声明。
func (s TaskScope) declarationOf(runtimeToolID string) (ManifestTool, bool) {
	for _, tool := range s.Manifest.Tools {
		if tool.RuntimeToolID == runtimeToolID {
			return tool, true
		}
	}
	return ManifestTool{}, false
}

// TaskGateProvider 是驱动与管理面之间的接缝：驱动在 Launch 时把钉住的
// 任务语义交给它，由它开一组只属于这次执行的通道。
//
// 它是一个接缝而不是一个函数，是因为「网关的证据面从哪来」只有装配根
// 知道（台账、审计、限流、清单、角色准入表、工具实现都在那里），而驱动
// 只知道「这次执行是谁、钉死了什么」。两者在装配根相遇。
type TaskGateProvider interface {
	// OpenTaskGate 为这次执行开裁决与执行两条通道。返回错误即 Launch
	// 失败——没有裁决服务的执行不是「不受治理的执行」，是不该开始的
	// 执行。
	OpenTaskGate(ctx context.Context, request LaunchRequest) (TaskGate, error)
}

// TaskGate 是一次执行的两条通道的句柄。
type TaskGate interface {
	// SocketPath 是裁决通道（wire.GateSocketEnv）的 unix socket 路径。
	SocketPath() string
	// ToolSocketPath 是执行通道（wire.ToolSocketEnv）的 unix socket 路径。
	ToolSocketPath() string
	// Close 收拢两条通道并删掉 socket 与它的目录。幂等。
	Close() error
}

// ChannelOptions 配置一次执行的两条通道。
type ChannelOptions struct {
	// ParentDir 是 socket 目录的父目录；空串表示系统临时目录。目录本身
	// 由服务创建（0700），服务关闭时一并删掉。
	ParentDir string
	// Timeout 是一次裁决的时限；0 取默认值。
	Timeout time.Duration
	// Log 接收告警；可选。
	Log ChannelLogger
}

// ChannelLogger 是两条通道需要的日志切片。
type ChannelLogger interface {
	Warn(msg string, args ...any)
}

// TaskChannels 是一次执行的 gate 与 broker 两条通道。它们共用一个作用域、
// 一个网关、一个私有目录——两条 socket 回答的是同一个任务的两个问题。
type TaskChannels struct {
	scope   TaskScope
	gateway *ToolGateway
	opts    ChannelOptions

	dir  string
	gate *privateListener
	tool *privateListener
	log  ChannelLogger

	closeOnce sync.Once
	closeErr  error
}

var _ TaskGate = (*TaskChannels)(nil)

// NewTaskChannels 为一次执行开两条通道。
//
// 两条 socket 都建在一个 0700 的私有目录里、文件本身 0600：裁决 socket 能
// 回答「能不能跑」，执行 socket 能把工具跑起来，它们连着的进程是子进程，
// 能被别的本地账号连上就是一条多出来的门。
func NewTaskChannels(scope TaskScope, gateway *ToolGateway, opts ChannelOptions) (*TaskChannels, error) {
	if gateway == nil {
		return nil, ErrGatewayClosed
	}
	if err := scope.validate(); err != nil {
		return nil, err
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultAdjudicationTimeout
	}
	dir, err := os.MkdirTemp(opts.ParentDir, "opskeeper-pig-")
	if err != nil {
		return nil, fmt.Errorf("pigruntime: create socket dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("pigruntime: chmod socket dir: %w", err)
	}
	gate, err := listenPrivate(dir, gateSocketName)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	tool, err := listenPrivate(dir, toolSocketName)
	if err != nil {
		_ = gate.close()
		_ = os.RemoveAll(dir)
		return nil, err
	}
	channels := &TaskChannels{
		scope:   scope,
		gateway: gateway,
		opts:    opts,
		dir:     dir,
		gate:    gate,
		tool:    tool,
		log:     opts.Log,
	}
	go channels.serveGate()
	go channels.serveTool()
	return channels, nil
}

// SocketPath 是裁决通道的路径（wire.GateSocketEnv）。
func (c *TaskChannels) SocketPath() string { return c.gate.path }

// ToolSocketPath 是执行通道的路径（wire.ToolSocketEnv）。
func (c *TaskChannels) ToolSocketPath() string { return c.tool.path }

// Scope 返回这次执行钉住的作用域。
func (c *TaskChannels) Scope() TaskScope { return c.scope }

// Close 停掉两条通道并删掉 socket 与目录。幂等：关闭路径会竞争（运行时
// 要收拢、socket 要关、子进程可能还握着一条连接），关两次是关停的事实，
// 不是错误。
func (c *TaskChannels) Close() error {
	c.closeOnce.Do(func() {
		var err error
		if gerr := c.gate.close(); gerr != nil {
			err = gerr
		}
		if terr := c.tool.close(); terr != nil && err == nil {
			err = terr
		}
		// 目录是本服务自己建的，删它不会带走别人的 socket。
		if rerr := os.RemoveAll(c.dir); rerr != nil && err == nil {
			err = rerr
		}
		c.closeErr = err
	})
	return c.closeErr
}

// privateListener 是私有目录里的一条 unix socket。
type privateListener struct {
	listener net.Listener
	path     string

	mu     sync.Mutex
	closed bool
}

// listenPrivate 在 dir 下建一条 0600 的 unix socket。
func listenPrivate(dir, name string) (*privateListener, error) {
	path := filepath.Join(dir, name)
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("pigruntime: listen %s: %w", name, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("pigruntime: chmod %s: %w", name, err)
	}
	return &privateListener{listener: listener, path: path}, nil
}

// close 关监听器并删 socket 文件。幂等。
func (p *privateListener) close() error {
	p.mu.Lock()
	listener := p.listener
	p.listener = nil
	p.closed = true
	p.mu.Unlock()

	var err error
	if listener != nil {
		if cerr := listener.Close(); cerr != nil && !errors.Is(cerr, net.ErrClosed) {
			err = cerr
		}
	}
	if rerr := os.Remove(p.path); rerr != nil && !errors.Is(rerr, os.ErrNotExist) && err == nil {
		err = rerr
	}
	return err
}

// accept 接受下一条连接；监听器已关或出错时返回 false。
func (p *privateListener) accept() (net.Conn, bool) {
	p.mu.Lock()
	listener := p.listener
	p.mu.Unlock()
	if listener == nil {
		return nil, false
	}
	conn, err := listener.Accept()
	if err != nil {
		p.mu.Lock()
		closed := p.closed
		p.mu.Unlock()
		if closed {
			return nil, false
		}
		return nil, false
	}
	return conn, true
}

// serveLoop 为每条连接起一个 goroutine，直到监听器关闭。
func (p *privateListener) serveLoop(handle func(net.Conn)) {
	for {
		conn, ok := p.accept()
		if !ok {
			return
		}
		go handle(conn)
	}
}

// readPrivateLine 读一行以换行结尾的请求，长度上限 maxPrivateLine。
func readPrivateLine(reader *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := reader.ReadLine()
		if err != nil {
			return nil, err
		}
		if len(buf)+len(chunk) > maxPrivateLine {
			return nil, fmt.Errorf("pigruntime: request exceeds %d bytes", maxPrivateLine)
		}
		buf = append(buf, chunk...)
		if !isPrefix {
			return buf, nil
		}
	}
}

// writeLine 写一行回复并刷出去。写不出去就断开：一条回复都不能送到
// 的连接没有必要再留着。
func writeLine(conn net.Conn, writer *bufio.Writer, body []byte) error {
	_ = conn.SetWriteDeadline(time.Now().Add(privateWriteTimeout))
	if _, err := writer.Write(append(body, '\n')); err != nil {
		return err
	}
	return writer.Flush()
}

// ─── gate 通道：只回答「能不能跑」 ────────────────────────────────────────

// serveGate 是裁决通道的接受循环。
func (c *TaskChannels) serveGate() {
	c.gate.serveLoop(c.handleGate)
}

// handleGate 服务裁决通道上的一条连接。
//
// 一个连接带多次询问：子进程侧的 opskeeper-gate 持有一条连接，每次工具
// 调用问一次——每次询问都重新握手会把门控的延迟变成模型每一步都要付
// 的往返。
func (c *TaskChannels) handleGate(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReaderSize(conn, 64*1024)
	writer := bufio.NewWriter(conn)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(c.opts.Timeout))
		line, err := readPrivateLine(reader)
		if err != nil {
			if !errors.Is(err, io.EOF) && c.log != nil {
				c.log.Warn("pig gate socket read failed", "err", err.Error())
			}
			return
		}
		if len(line) == 0 {
			continue
		}
		body, err := json.Marshal(c.adjudicate(line))
		if err != nil {
			// 几个字段的结构体在实践中不会编不出来，但「实践中不会」正是
			// 不可恢复的写操作被发出去的方式。报出来，别什么都不说就断开。
			body = []byte(`{"outcome":"blocked","reason":"the host could not encode this verdict"}`)
		}
		if err := writeLine(conn, writer, body); err != nil {
			return
		}
	}
}

// adjudicate 把一行请求变成一行裁决。这是 gate 通道唯一的判定入口。
//
// 每一条出口要么是允许，要么是拒绝。读不懂的一行、空工具名、裁决报错、
// 台账写不进——都落在拒绝这一侧。放行之后**不执行**：执行在 broker 通道，
// 那里的结果才能回到模型。
func (c *TaskChannels) adjudicate(line []byte) wire.GateVerdict {
	var request wire.GateRequest
	if err := json.Unmarshal(line, &request); err != nil {
		return wire.GateVerdict{
			Outcome: wire.GateBlock,
			Reason:  "the host could not read that tool call",
		}
	}
	if request.ToolName == "" {
		// 没有名字的调用无法裁决，而替它猜一个等于裁决一个操作员从没看到
		// 过的工具。
		return wire.GateVerdict{
			Outcome: wire.GateBlock,
			Reason:  "this tool call has no name, so the host cannot check it",
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), c.opts.Timeout)
	defer cancel()

	admit := c.gateway.Admit(ctx, c.scope.project(request.ToolName, request.Arguments))
	// 这条通道只裁决。放行与「已记为待审批」各有一行起始行，而执行不归它
	// 管——没有人会来收尾它们。这里收尾：放行是 admitted，待审批沿用执行
	// 通道对同一裁决的写法。拒绝的行在 Admit 里已经以 blocked 落定。
	c.gateway.RecordAdmitted(ctx, admit)
	c.gateway.RecordProposalSeen(ctx, admit, ErrProposalRequired)
	return gateVerdictOf(admit)
}

// gateVerdictOf 把网关的裁决翻译成裁决协议的一行。
//
// 三种裁决事实对应三种答复：闸上拒绝是 blocked（策略不许，没有人能放
// 行），待人工批准是 denied（本轮不执行），放行是 allowed。
func gateVerdictOf(admit AdmitResult) wire.GateVerdict {
	switch admit.Decision {
	case AdmitBlocked:
		return wire.GateVerdict{
			Outcome: wire.GateBlock,
			Reason:  denyReasonText(admit.DenyReason),
		}
	case AdmitProposalRequired:
		return wire.GateVerdict{
			Outcome: wire.GateDeny,
			Reason: "this call was recorded as a proposal and is waiting for a human; " +
				"it was not run in this round",
		}
	default:
		return wire.GateVerdict{Outcome: wire.GateAllow}
	}
}

// denyReasonText 把拒绝理由码翻成给模型读的一句话。理由码回答「死在哪道
// 闸」，这句话回答「哪里错了」——模型能从后一句里学到东西。
func denyReasonText(reason string) string {
	switch reason {
	case DenyReasonUndeclaredTool:
		return "this tool is not part of this runtime's declared capabilities"
	case DenyReasonDuplicateTool:
		return "this runtime's capability declaration is ambiguous for this tool, so the call was refused"
	case DenyReasonDriftedClass:
		return "this tool's declared effect no longer matches what this runtime exposes"
	case DenyReasonTenantMismatch:
		return "this task's tenant does not match the tenant this runtime was started for"
	case DenyReasonRoleNotAllowed:
		return "the role that started this task is not allowed to run this tool"
	case DenyReasonCrossIncident:
		return "this call targets a different incident than the one this task was started for"
	case DenyReasonCrossResource:
		return "this call targets a resource outside the scope this task was started with"
	case DenyReasonReadOnlyHard:
		return "this runtime is a read-only release, so it does not run change requests"
	case DenyReasonRateLimited:
		return "too many calls for this task in a short window; wait and try again"
	case DenyReasonLedgerFailed:
		return "the call could not be recorded, so it was not run"
	default:
		if strings.TrimSpace(reason) == "" {
			return "the host refused this call without giving a reason"
		}
		return "the host refused this call: " + reason
	}
}
