package pigruntime

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/wire"
)

var (
	// ErrArtifactDrift 表示固定工件摘要与注册发布不一致。
	ErrArtifactDrift = errors.New("pigruntime: pinned artifact digest drift")

	// ErrLaunchFailed 表示隔离进程无法启动。
	ErrLaunchFailed = errors.New("pigruntime: process launch failed")

	// ErrEventStreamInvalid 表示 PiG 输出无法归一为合法生命周期事件。
	ErrEventStreamInvalid = errors.New("pigruntime: process event stream is invalid")

	// ErrConcurrencyExhausted 表示运行时并发额度已耗尽。
	ErrConcurrencyExhausted = errors.New("pigruntime: runtime concurrency exhausted")
)

// ProcessDriver 通过固定可执行文件与 PiG `--mode rpc` 协议实现
// AgentRuntimeAdapter。它只负责进程隔离、命令下发、事件翻译、取消与终态
// 兜底；能力授权、凭据、审批和工具分发仍留在 Manager 的治理面。
type ProcessDriver struct {
	config     Config
	descriptor RuntimeDescriptor

	mu      sync.RWMutex
	active  map[string]*processExecution
	closing bool
}

var _ AgentRuntimeAdapter = (*ProcessDriver)(nil)

// abortGracePeriod 是非强杀取消写下 abort 之后、撤销执行上下文（即
// kill 进程）之前留给 PiG 收尾的时间。PiG 收到 abort 会走完
// turn_end(aborted) → agent_settled 再退出，实测在百毫秒内；给 5 秒是
// 让重负载下的进程也有机会把终态事件写出来，超过就按强杀处理。
const abortGracePeriod = 5 * time.Second

type processExecution struct {
	taskID        string
	cancel        context.CancelFunc
	command       *exec.Cmd
	events        chan LifecycleEvent
	stdin         io.WriteCloser
	lastHeartbeat time.Time
	// gate 是这次执行的裁决服务。进程结束时它跟着收掉：socket 与它的
	// 目录是一次性的，留着就是一个别的进程还能连上的门。
	gate TaskGate
	// terminal / cancelled 由 ProcessDriver.mu 保护：Cancel 与 pump 两个
	// goroutine 都会读写。
	terminal  bool
	cancelled bool

	waitOnce sync.Once
	waitErr  error
}

// wait 等进程退出，记录退出错误，幂等。pump 在 stdout 读到 EOF 后调一次
// 以拿到退出码给兜底终态用，defer 里再调一次是 no-op。
func (e *processExecution) wait() {
	e.waitOnce.Do(func() { e.waitErr = e.command.Wait() })
}

// NewProcessDriver 在启动任何任务前校验配置、描述符和固定工件摘要。
// 构造成功不代表 PiG 获得授权，只代表驱动具备安全启动的基础条件。
func NewProcessDriver(config Config, descriptor RuntimeDescriptor) (*ProcessDriver, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if err := descriptor.Validate(); err != nil {
		return nil, err
	}
	if descriptor.Kind != RuntimeKindPiG {
		return nil, ErrInvalidContract
	}
	digest, err := HashArtifact(config.PinnedArtifact)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrArtifactDrift, err)
	}
	if digest != config.ArtifactDigest || descriptor.ReleaseDigest != config.ArtifactDigest {
		return nil, ErrArtifactDrift
	}
	return &ProcessDriver{
		config:     config,
		descriptor: descriptor,
		active:     make(map[string]*processExecution),
	}, nil
}

// Descriptor 返回固定运行时身份。
func (d *ProcessDriver) Descriptor() RuntimeDescriptor { return d.descriptor }

// Launch 启动一次隔离 PiG 进程并返回归一后的生命周期事件流。
//
// 四禁复检（任务 2.4）：Config 与 SandboxProfile 的校验不只发生在
// NewProcessDriver 一次——Launch 每次都复检两份约束再放行。驱动的
// config/descriptor 字段虽未导出，但 Go 值语义下调用方持有同一
// RuntimeDescriptor 副本可以改了再传回 Launch 的 ExecutionSnapshot；
// Launch 侧 ExecutionSnapshot.Validate 已拒绝沙箱不闭合的快照，这里
// 对驱动自身持有的 Config 与 descriptor.SandboxProfile 再拦一次，
// 双闸不互信。
//
// 启动参数（切片 A.1）：PiG 只认 `--mode rpc`；此前传的
// `--pig-runtime-id` / `--pig-task-id` PiG 不认识也不报错——它把未知的
// `--xxx` 收进 flags.UnknownFlags 留给扩展读，驱动启动时没有加载扩展，
// 所以那两个参数被静默丢弃。治理事实只经环境变量下发
// （processEnvironment），由 Manager 侧加载的扩展读取；身份以 Manager
// 的记录为准，不从进程输出里读。
func (d *ProcessDriver) Launch(ctx context.Context, request LaunchRequest) (<-chan LifecycleEvent, error) {
	if err := d.config.Validate(); err != nil {
		return nil, err
	}
	if err := d.descriptor.SandboxProfile.Validate(); err != nil {
		return nil, err
	}
	if err := request.Semantics.Validate(); err != nil {
		return nil, err
	}
	if err := request.Execution.Validate(); err != nil {
		return nil, err
	}
	if request.Execution.RuntimeID != d.descriptor.RuntimeID ||
		request.Execution.PinnedArtifact != d.config.PinnedArtifact ||
		request.Execution.Release.ArtifactDigest != d.config.ArtifactDigest ||
		request.Execution.CapabilityDigest != d.descriptor.CapabilityDigest {
		return nil, ErrArtifactDrift
	}
	if request.Deadline.IsZero() || !request.Deadline.After(time.Now()) ||
		request.MaxEvents <= 0 || request.HeartbeatWindow <= 0 ||
		request.Prompt == "" {
		return nil, ErrInvalidContract
	}

	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()
		return nil, ErrLaunchFailed
	}
	if len(d.active) >= d.descriptor.MaxConcurrency {
		d.mu.Unlock()
		return nil, ErrConcurrencyExhausted
	}
	if _, exists := d.active[request.Semantics.TaskID]; exists {
		d.mu.Unlock()
		return nil, ErrInvalidContract
	}
	d.mu.Unlock()

	launchCtx, cancel := context.WithTimeout(ctx, time.Until(request.Deadline))
	args := append([]string{"--mode", "rpc"}, d.config.LaunchArguments...)
	command := exec.CommandContext(launchCtx, d.config.PinnedArtifact, args...)
	// 裁决服务（切片 B）：它必须在进程起来之前就绪——子进程可能在第一行
	// 输出之前就发第一次工具调用，那时门必须已经开着。socket 属于这次
	// 执行，进程结束时一起收掉。
	gate, err := d.openTaskGate(ctx, request)
	if err != nil {
		cancel()
		return nil, err
	}
	command.Env = d.processEnvironment(request, gate)
	command.Stdout = nil
	command.Stderr = &bytes.Buffer{}

	stdin, err := command.StdinPipe()
	if err != nil {
		_ = gate.Close()
		cancel()
		return nil, fmt.Errorf("%w: %v", ErrLaunchFailed, err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		_ = gate.Close()
		cancel()
		return nil, fmt.Errorf("%w: %v", ErrLaunchFailed, err)
	}
	if err := command.Start(); err != nil {
		_ = stdin.Close()
		_ = gate.Close()
		cancel()
		return nil, fmt.Errorf("%w: %v", ErrLaunchFailed, err)
	}

	events := make(chan LifecycleEvent, request.MaxEvents+1)
	execution := &processExecution{
		taskID:  request.Semantics.TaskID,
		cancel:  cancel,
		command: command,
		events:  events,
		stdin:   stdin,
		gate:    gate,
	}
	d.mu.Lock()
	if d.closing || len(d.active) >= d.descriptor.MaxConcurrency {
		d.mu.Unlock()
		_ = command.Process.Kill()
		_ = stdin.Close()
		_ = gate.Close()
		cancel()
		_ = command.Wait()
		return nil, ErrLaunchFailed
	}
	d.active[execution.taskID] = execution
	d.mu.Unlock()

	go d.pump(execution, stdout, launchCtx, request)
	return events, nil
}

// openTaskGate 为这次执行开裁决服务。没装配 provider 时返回一个空门
// （socket 路径为空串），子进程因此拿不到门路径——那不是放行，是让
// opskeeper-gate 拒绝一切调用。
func (d *ProcessDriver) openTaskGate(ctx context.Context, request LaunchRequest) (TaskGate, error) {
	if d.config.GateProvider == nil {
		return noTaskGate{}, nil
	}
	gate, err := d.config.GateProvider.OpenTaskGate(ctx, request)
	if err != nil {
		return nil, fmt.Errorf("%w: task gate: %v", ErrLaunchFailed, err)
	}
	if gate == nil || gate.SocketPath() == "" || gate.ToolSocketPath() == "" {
		return nil, fmt.Errorf("%w: task gate returned incomplete socket paths", ErrLaunchFailed)
	}
	return gate, nil
}

// noTaskGate 是「没有裁决服务」的零值门：没有路径，没有 socket。
type noTaskGate struct{}

func (noTaskGate) SocketPath() string     { return "" }
func (noTaskGate) ToolSocketPath() string { return "" }
func (noTaskGate) Close() error           { return nil }

// Health 返回当前驱动级健康观察；没有活动进程时如实报告 Offline。
func (d *ProcessDriver) Health(context.Context) (HealthReport, error) {
	d.mu.RLock()
	active := len(d.active)
	var oldestHeartbeat time.Time
	for _, execution := range d.active {
		if execution.lastHeartbeat.IsZero() {
			continue
		}
		if oldestHeartbeat.IsZero() || execution.lastHeartbeat.Before(oldestHeartbeat) {
			oldestHeartbeat = execution.lastHeartbeat
		}
	}
	d.mu.RUnlock()

	if active == 0 {
		return HealthReport{Status: HealthOffline, Reason: "no active PiG process"}, nil
	}
	if oldestHeartbeat.IsZero() {
		return HealthReport{Status: HealthDegraded, ActiveExecutions: active, Reason: "registration or heartbeat not observed"}, nil
	}
	window := time.Duration(d.config.HeartbeatWindow) * time.Second
	overdue := time.Since(oldestHeartbeat) > window
	status := HealthHealthy
	reason := ""
	if overdue {
		status = HealthDegraded
		reason = "heartbeat overdue"
	}
	return HealthReport{
		Status:           status,
		LastHeartbeatAt:  oldestHeartbeat,
		ActiveExecutions: active,
		HeartbeatOverdue: overdue,
		Reason:           reason,
	}, nil
}

// Cancel 请求取消指定任务；Force 时直接终止进程，否则先往 PiG 的 stdin
// 写 abort 命令——PiG 收到后会走完 turn_end(aborted) → agent_settled 自己
// 退出，终态是 cancelled 而不是被 kill 后的「exited without terminal
// event」。写完 abort 等待 abortGracePeriod，进程仍不退再撤销执行上下文
// （即 kill），兜底仍由 pump 的退出路径合成 cancelled。
func (d *ProcessDriver) Cancel(_ context.Context, request CancellationRequest) (CancellationResult, error) {
	if request.RuntimeID != d.descriptor.RuntimeID || request.TaskID == "" {
		return CancellationResult{}, ErrInvalidContract
	}
	d.mu.Lock()
	execution, exists := d.active[request.TaskID]
	if !exists {
		d.mu.Unlock()
		return CancellationResult{State: CancellationAlreadyTerminal, Reason: "execution already terminal"}, nil
	}
	if execution.terminal {
		d.mu.Unlock()
		return CancellationResult{State: CancellationAlreadyTerminal, Reason: "terminal event already received"}, nil
	}
	execution.cancelled = true
	if request.Force {
		_ = execution.command.Process.Kill()
	} else {
		d.writeCommand(execution, map[string]any{"type": rpcCommandAbort, "id": rpcAbortID})
		// 宽限期后仍存活就按上下文取消处理（exec.CommandContext 会 kill）。
		time.AfterFunc(abortGracePeriod, execution.cancel)
	}
	d.mu.Unlock()
	return CancellationResult{State: CancellationTerminalPending, TerminatedProcess: request.Force, Reason: request.Reason}, nil
}

// Close 停止后续启动并撤销所有仍在执行的子进程。
func (d *ProcessDriver) Close() error {
	d.mu.Lock()
	if d.closing {
		d.mu.Unlock()
		return nil
	}
	d.closing = true
	for _, execution := range d.active {
		if !execution.terminal {
			execution.cancelled = true
			execution.cancel()
		}
	}
	d.mu.Unlock()
	return nil
}

// 驱动会往 PiG stdin 写的三条命令的 id。get_state 是就绪探针，prompt 送
// 提示词，abort 取消当前轮（rpc_types.go RPCPromptCommand / RPCAbortCommand）。
const (
	rpcCommandAbort = "abort"
	rpcProbeID      = "opskeeper-probe"
	rpcPromptID     = "opskeeper-prompt"
	rpcAbortID      = "opskeeper-abort"
)

// writeCommand 往 PiG stdin 写一条 JSONL 命令。pump goroutine 在等待探针
// 响应期间独占 stdin；Cancel 的 abort 与 pump 的 prompt 不会同时写——
// Cancel 持有 d.mu 时 execution 还没就绪（没发过 prompt）的话，pump
// 此刻阻塞在读 stdout，没有写在飞中的命令。写失败只能记下：stdin 断了
// 说明进程已走，终态由退出路径兜底。
func (d *ProcessDriver) writeCommand(execution *processExecution, payload map[string]any) {
	if execution.stdin == nil {
		return
	}
	line, err := json.Marshal(payload)
	if err != nil {
		return
	}
	line = append(line, '\n')
	_, _ = execution.stdin.Write(line)
}

// processEnvironment 组装子进程的环境。
//
// 它是「子进程继承不到宿主任何东西」这条不变量的落点：这里列出的每一项
// 都是 Manager 亲手写下的治理事实，没有一项来自宿主的继承环境。
//
// 唯一一项不是 PIG_ 前缀的是 wire.GateSocketEnv——裁决 socket 的路径。
// 它不是凭据也不是身份：路径本身说明不了谁是谁（裁决用的身份来自
// Manager 的记录，见 gate_service.go），但它确实是子进程能碰到治理面的
// 唯一入口，所以必须由 Manager 写、且只能写这一条。
func (d *ProcessDriver) processEnvironment(request LaunchRequest, gate TaskGate) []string {
	values := []string{
		"PIG_RUNTIME_ID=" + d.descriptor.RuntimeID,
		"PIG_TENANT_ID=" + request.Semantics.TenantID,
		"PIG_INCIDENT_ID=" + request.Semantics.IncidentID,
		"PIG_TASK_ID=" + request.Semantics.TaskID,
		"PIG_ROLE=" + request.Semantics.Role,
		"PIG_READ_ONLY=true",
	}
	if request.Semantics.ConversationID != "" {
		values = append(values, "PIG_CONVERSATION_ID="+request.Semantics.ConversationID)
	}
	if request.Semantics.TeamID != "" {
		values = append(values, "PIG_TEAM_ID="+request.Semantics.TeamID)
	}
	if request.Semantics.TurnID != "" {
		values = append(values, "PIG_TURN_ID="+request.Semantics.TurnID)
	}
	// AllowedNetworkHosts 的下发（任务 2.4）：SandboxProfile 声明的网络
	// 边界以逗号拼接进 PIG_ALLOWED_HOSTS，子进程把它当唯一可达集。空
	// 列表下发空值——「无边界声明」与「无网络」对子进程是同一件事，
	// 不允许把空解释成不受限。
	if len(d.descriptor.SandboxProfile.AllowedNetworkHosts) > 0 {
		values = append(values, "PIG_ALLOWED_HOSTS="+
			strings.Join(d.descriptor.SandboxProfile.AllowedNetworkHosts, ","))
	}
	// 两条通道的路径（切片 B）。没有裁决服务时不下发这两项：子进程拿不到
	// 门路径，opskeeper-gate 因此拒绝一切调用；拿不到执行通道的路径，承载
	// 工具的扩展每次调用都报错——两者都是拒绝，不是放行。
	if gate != nil {
		if path := gate.SocketPath(); path != "" {
			values = append(values, wire.GateSocketEnv+"="+path)
		}
		if path := gate.ToolSocketPath(); path != "" {
			values = append(values, wire.ToolSocketEnv+"="+path)
		}
	}
	return values
}

// pump 是一次执行的读取循环：下发探针与提示词、翻译每一行 stdout、合成
// 心跳、在进程退出时兜底终态。
//
// 时序（切片 A）：
//
//  1. 进程起来立刻写 get_state 就绪探针。PiG 对 stdin 立即 EOF 的反应是
//     exit 0 零输出，所以 stdin 必须在进程的整个生命周期内保持打开——
//     这里只写命令，不关 stdin，关闭留给 defer。
//  2. 收到 get_state 的成功响应 → 翻译层给出 registered → 驱动填身份后
//     发出，然后写 prompt。「进程起来了但还没准备好读命令」在这个顺序下
//     不会表现为事件丢失。
//  3. 之后每行经 translateRPCLine 翻译；JSON 损坏的行按流无效 fail
//     closed，不认识的事件类型只计数继续读。
//  4. 心跳：真 PiG 不发。每行输出到达、以及每隔 HeartbeatIntervalMS
//     进程仍存活，都合成一条。
//  5. stdout 读到 EOF → 等进程退出 → 没发过终态就兜底：先取翻译层已
//     定的 pending（turn_end(aborted) 之后被 kill 的情况），再按
//     launchCtx / 退出码判 cancelled / failed。
func (d *ProcessDriver) pump(execution *processExecution, stdout io.Reader, launchCtx context.Context, request LaunchRequest) {
	defer func() {
		execution.wait()
		_ = execution.stdin.Close()
		d.mu.Lock()
		delete(d.active, execution.taskID)
		d.mu.Unlock()
		// 裁决服务随进程一起收掉：socket 文件与它的 0700 目录是一次性
		// 的，留下来就是一个下一次执行之外的进程还能连上的门。
		if execution.gate != nil {
			_ = execution.gate.Close()
		}
		execution.cancel()
		close(execution.events)
	}()

	lines := make(chan []byte)
	readerDone := make(chan struct{})
	go func() {
		defer close(lines)
		defer close(readerDone)
		reader := bufio.NewReader(stdout)
		for {
			line, err := reader.ReadBytes('\n')
			if len(line) > 0 {
				select {
				case lines <- line:
				case <-launchCtx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	d.writeCommand(execution, map[string]any{"type": rpcCommandProbe, "id": rpcProbeID})

	state := &rpcStreamState{}
	sequence := int64(0)
	promptSent := false
	heartbeat := time.NewTicker(d.config.heartbeatInterval())
	defer heartbeat.Stop()

	emit := func(event LifecycleEvent) bool {
		sequence++
		event.Sequence = sequence
		event.RuntimeID = d.descriptor.RuntimeID
		event.TenantID = request.Semantics.TenantID
		event.TaskID = request.Semantics.TaskID
		event.OccurredAt = time.Now().UTC()
		if event.Terminal != nil {
			event.Terminal.CompletedAt = event.OccurredAt
		}
		if err := event.Validate(); err != nil {
			d.emitTerminal(execution, launchCtx, request, LifecycleEventFailed,
				fmt.Sprintf("%v: %s", ErrEventStreamInvalid, err.Error()))
			return false
		}
		if event.Type.Terminal() {
			d.mu.Lock()
			execution.terminal = true
			d.mu.Unlock()
		}
		if event.Type == LifecycleEventHeartbeat || event.Type == LifecycleEventRegistered {
			d.mu.Lock()
			execution.lastHeartbeat = event.OccurredAt
			d.mu.Unlock()
		}
		select {
		case execution.events <- event:
			return true
		case <-launchCtx.Done():
			d.emitExitTerminal(execution, launchCtx, request, state)
			return false
		}
	}

	synthesizeHeartbeat := func() bool {
		return emit(LifecycleEvent{
			Type:   LifecycleEventHeartbeat,
			Health: &HealthReport{Status: HealthHealthy, ActiveExecutions: 1},
		})
	}

	for {
		select {
		case <-launchCtx.Done():
			d.emitExitTerminal(execution, launchCtx, request, state)
			<-readerDone
			return
		case <-heartbeat.C:
			if !synthesizeHeartbeat() {
				<-readerDone
				return
			}
		case line, ok := <-lines:
			if !ok {
				// stdout 关闭不等于进程已退出：先等到 Wait 拿退出码，兜底
				// 终态才带得上 exit status。
				<-readerDone
				execution.wait()
				d.emitExitTerminal(execution, launchCtx, request, state)
				return
			}
			result := translateRPCLine(state, line)
			if result.invalid {
				d.emitTerminal(execution, launchCtx, request, LifecycleEventFailed,
					fmt.Sprintf("%v: line is not a JSON object", ErrEventStreamInvalid))
				<-readerDone
				return
			}
			if result.unknown {
				// 不认识的事件类型：留一条进度证据，不判失败。PiG 随版本
				// 加事件类型，驱动不能因此拒掉整个进程。
				if !emit(LifecycleEvent{Type: LifecycleEventProgress,
					Detail: "unrecognised pig event: " + strings.TrimSpace(string(line))}) {
					<-readerDone
					return
				}
				continue
			}
			for _, event := range result.events {
				if event.Type == LifecycleEventRegistered {
					// 就绪：探针响应合成注册，紧接着送提示词。
					event.Health = &HealthReport{Status: HealthHealthy, ActiveExecutions: 1}
				}
				if !emit(event) {
					<-readerDone
					return
				}
				if event.Type == LifecycleEventRegistered && !promptSent {
					d.writeCommand(execution, map[string]any{
						"type": rpcCommandPrompt, "id": rpcPromptID, "message": request.Prompt,
					})
					promptSent = true
				}
			}
		}
	}
}

// emitExitTerminal 是进程退出或上下文结束时的终态兜底。先看翻译层有没有
// 已定但没等到 agent_settled 的终态（turn_end 之后进程被 kill），没有再
// 按取消 / 退出码判。
func (d *ProcessDriver) emitExitTerminal(
	execution *processExecution,
	launchCtx context.Context,
	request LaunchRequest,
	state *rpcStreamState,
) {
	d.mu.RLock()
	alreadyTerminal := execution.terminal
	cancelled := execution.cancelled
	d.mu.RUnlock()
	if alreadyTerminal {
		return
	}
	if pending := state.takePendingTerminal(); pending != nil {
		if cancelled {
			// 取消后的收尾：PiG 自己报的 stopReason 已定终态方向，但
			// 操作员取消的事实优先记为 cancelled（aborted 本就映射到它；
			// 若 PiG 在取消race里报了 error，取消仍是更准确的归因）。
			pending.State = TerminalCancelled
			pending.FailureReason = "PiG process cancelled"
		}
		d.emitTerminalEvent(execution, launchCtx, request,
			LifecycleEvent{Type: terminalTypeOf(pending.State), Terminal: pending})
		return
	}
	if errors.Is(launchCtx.Err(), context.Canceled) || cancelled {
		d.emitTerminal(execution, launchCtx, request, LifecycleEventCancelled, "PiG process cancelled")
		return
	}
	if launchCtx.Err() == nil {
		reason := "PiG process exited without terminal event"
		if execution.waitErr != nil {
			reason = fmt.Sprintf("%s: %v", reason, execution.waitErr)
		}
		d.emitTerminal(execution, launchCtx, request, LifecycleEventFailed, reason)
		return
	}
	d.emitTerminal(execution, launchCtx, request, LifecycleEventFailed, "PiG execution deadline exceeded")
}

func (d *ProcessDriver) emitTerminal(
	execution *processExecution,
	launchCtx context.Context,
	request LaunchRequest,
	eventType LifecycleEventType,
	reason string,
) {
	terminal := TerminalResult{
		State:         TerminalFailed,
		FailureReason: reason,
		Sanitized:     true,
		CompletedAt:   time.Now().UTC(),
	}
	if eventType == LifecycleEventCancelled {
		terminal.State = TerminalCancelled
	}
	d.emitTerminalEvent(execution, launchCtx, request, LifecycleEvent{
		Type:     eventType,
		Terminal: &terminal,
	})
}

// emitTerminalEvent 发出一个带 Terminal 的事件；已是终态则丢弃，保证
// 一次执行只有一个终态。
func (d *ProcessDriver) emitTerminalEvent(
	execution *processExecution,
	launchCtx context.Context,
	request LaunchRequest,
	event LifecycleEvent,
) {
	d.mu.Lock()
	alreadyTerminal := execution.terminal
	execution.terminal = true
	d.mu.Unlock()
	if alreadyTerminal {
		return
	}
	event.Sequence = time.Now().UnixNano()
	event.RuntimeID = d.descriptor.RuntimeID
	event.TenantID = request.Semantics.TenantID
	event.TaskID = request.Semantics.TaskID
	event.OccurredAt = time.Now().UTC()
	if event.Terminal != nil && event.Terminal.CompletedAt.IsZero() {
		event.Terminal.CompletedAt = event.OccurredAt
	}
	// 终态事件必须尽力发出：通道满或上下文已取消都不能让消费者拿不到
	// 终态，所以非阻塞发送；MaxEvents 的容量保证终态前至少留一个槽位
	// （pump 在发出前会先关流）。
	select {
	case execution.events <- event:
	default:
	}
}

// pigArtifactDigestPrefix 域分离本哈希与系统里任何其它 sha256：PiG 工件的
// 摘要不能被重放为插件树的摘要（pluginmanifest.TreeDigest 有它自己的前缀），
// 反之亦然。
const pigArtifactDigestPrefix = "opskeeper.io/pig-runtime-artifact/v1\n"

// HashArtifact 计算固定工件的摘要；驱动用它拒绝漂移或可变来源。
//
// 工件可以是**文件**（摘要 = 域前缀 + 文件内容，与历史行为同形，只是多了
// 前缀），也可以是**目录**（自包含工件：启动器 + PiG 二进制 +（可选）受管
// go 工具链）。目录摘要沿 pluginmanifest.TreeDigest 的三条框架纪律——
// 长度前缀（「文件 ab 内容 c」与「文件 a 内容 bc」不同哈希）、按路径定序
// （walk 顺序不是稳定输入）、拒绝符号链接（它指向的东西在部署机和管理机
// 上可以不同）——并且记录可执行位：那是唯一一个改变构建行为的 mode，记
// umask 派生位会让摘要取决于解包的机器。
func HashArtifact(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, _ = io.WriteString(h, pigArtifactDigestPrefix)
	if !info.IsDir() {
		file, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer file.Close()
		if _, err := io.Copy(h, file); err != nil {
			return "", err
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	entries, err := collectArtifactTree(path)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return "", fmt.Errorf("%s: the artifact directory is empty, so there is nothing to pin", path)
	}
	writeArtifactField(h, fmt.Sprintf("%d", len(entries)))
	for _, e := range entries {
		writeArtifactField(h, e.relPath)
		writeArtifactField(h, e.mode)
		writeArtifactField(h, fmt.Sprintf("%d", e.size))
		h.Write(e.content)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// artifactEntry 是目录工件里的一个普通文件，已读入。
type artifactEntry struct {
	relPath string
	mode    string // "x" 可执行，"-" 其它
	size    int64
	content []byte
}

// collectArtifactTree 收集 root 下的普通文件，按路径排序，遇到符号链接报错。
func collectArtifactTree(root string) ([]artifactEntry, error) {
	var out []artifactEntry
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is a symlink: what it points at can differ between machines, and the digest would not say which one", path)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		mode := "-"
		if info.Mode()&0o100 != 0 {
			mode = "x"
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out = append(out, artifactEntry{relPath: filepath.ToSlash(rel), mode: mode, size: info.Size(), content: content})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].relPath < out[j].relPath })
	return out, nil
}

// writeArtifactField 以长度前缀写入一个字段。
func writeArtifactField(h io.Writer, s string) {
	var len8 [8]byte
	binary.LittleEndian.PutUint64(len8[:], uint64(len(s)))
	_, _ = h.Write(len8[:])
	_, _ = h.Write([]byte(s))
}
