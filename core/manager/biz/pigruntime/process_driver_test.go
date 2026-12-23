package pigruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakePiGLaunch 生成固定 SHA-256 的 deterministic fake-PiG 工件（切片
// A.5 重做）。fake 不再复刻驱动的期望，而是复刻 PiG `--mode rpc` 的
// 协议：读 stdin 的 JSONL 命令、按 testdata/pig-rpc/ 里的录制/构造
// JSONL 吐事件。每个场景一段录制文件，来源见同目录 README.md。
//
// recording 是 testdata/pig-rpc/ 下的文件名。脚本把收到的每一行 stdin
// 原样落到 <artifact>.stdin（供断言提示词与探针确实写进去了）。
func fakePiGLaunch(t *testing.T, recording string) Config {
	t.Helper()
	return fakePiGLaunchWithScript(t, recording, fakePiGScript(t, recording, ""))
}

// fakePiGScript 返回一个读 stdin、按 recording 回放的 /bin/sh 脚本。
// extraScript 追加在读 stdin 之前（argv / env 回显等场景用）。
//
// 脚本读到 prompt 行就 break 去回放，不等 stdin EOF——真驱动在进程整个
// 生命周期内保持 stdin 打开（对真 PiG 关 stdin 等于让它立即退出），fake
// 也得在这个条件下工作。
func fakePiGScript(t *testing.T, recording, extraScript string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "pig-rpc", recording))
	if err != nil {
		t.Fatalf("读取 fake-PiG 录制件失败: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	var builder strings.Builder
	builder.WriteString("#!/bin/sh\n")
	builder.WriteString("# fake PiG --mode rpc：先读一条 get_state，再读一条 prompt，然后回放录制件。\n")
	builder.WriteString(extraScript)
	builder.WriteString("while IFS= read -r line; do\n")
	builder.WriteString("  printf '%s\\n' \"$line\" >> \"$0.stdin\"\n")
	builder.WriteString("  case \"$line\" in\n")
	builder.WriteString("    *'\"type\":\"get_state\"'*) printf '%s\\n' '" + fakeGetStateResponse + "'\n;;\n")
	builder.WriteString("    *'\"type\":\"prompt\"'*) break\n;;\n")
	builder.WriteString("  esac\n")
	builder.WriteString("done\n")
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		builder.WriteString("printf '%s\\n' '" + strings.ReplaceAll(line, "'", `'\''`) + "'\n")
	}
	return builder.String()
}

// fakeGetStateResponse 是 fake 对就绪探针的固定应答，形状取 PiG v0.4.0
// 的 RPCSessionState（rpc_types.go），只保留翻译层会读的字段。
const fakeGetStateResponse = `{"id":"opskeeper-probe","type":"response","command":"get_state","success":true,"data":{"model":{"id":"fake","name":"fake","api":"faux","provider":"test-faux","input":["text"],"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0}},"thinkingLevel":"off","isStreaming":false,"isCompacting":false,"steeringMode":"all","followUpMode":"all","autoCompactionEnabled":true,"messageCount":0,"pendingMessageCount":0}}`

func fakePiGLaunchWithScript(t *testing.T, name, script string) Config {
	t.Helper()
	artifact := filepath.Join(t.TempDir(), "fake-pig-"+name)
	if err := os.WriteFile(artifact, []byte(script), 0o755); err != nil {
		t.Fatalf("写入 fake-PiG 工件失败: %v", err)
	}
	digest, err := HashArtifact(artifact)
	if err != nil {
		t.Fatalf("HashArtifact() error = %v", err)
	}
	return Config{
		Enabled:         true,
		Mode:            ModeExecutable,
		PinnedArtifact:  artifact,
		ArtifactDigest:  digest,
		HeartbeatWindow: 5,
		LaunchTimeoutMS: 1000,
	}
}

// validDriverDescriptor 用 config 的工件摘要构造能过 NewProcessDriver
// 校验的描述符。
func validDriverDescriptor(config Config, release ReleaseRecord) RuntimeDescriptor {
	return RuntimeDescriptor{
		RuntimeID:        "runtime-pig-1",
		Kind:             RuntimeKindPiG,
		Version:          "1.2.3",
		ReleaseDigest:    config.ArtifactDigest,
		CapabilityDigest: ComputeCapabilityDigest(release.Manifest),
		MaxConcurrency:   2,
		SandboxProfile:   validSandbox(),
	}
}

func processDriverFixture(t *testing.T, recording string) (*ProcessDriver, LaunchRequest) {
	t.Helper()
	config := fakePiGLaunch(t, recording)
	release := validRelease()
	release.ArtifactDigest = config.ArtifactDigest
	snapshot := ExecutionSnapshot{
		RuntimeID:        "runtime-pig-1",
		Release:          release,
		CapabilityDigest: ComputeCapabilityDigest(release.Manifest),
		PinnedArtifact:   config.PinnedArtifact,
	}
	descriptor := validDriverDescriptor(config, release)
	driver, err := NewProcessDriver(config, descriptor)
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	return driver, LaunchRequest{
		Semantics: FromChatRuntimeSemantics(
			"tenant-1", "incident-1", "investigator", "conversation-1", "task-1", true,
		),
		Execution:       snapshot,
		Prompt:          "summarise the incident",
		Deadline:        time.Now().Add(30 * time.Second),
		MaxEvents:       64,
		AllowedTools:    []string{"opskeeper.host.status"},
		HeartbeatWindow: time.Second,
	}
}

func collectEvents(t *testing.T, events <-chan LifecycleEvent, count int) []LifecycleEvent {
	t.Helper()
	result := make([]LifecycleEvent, 0, count)
	for len(result) < count {
		select {
		case event, ok := <-events:
			if !ok {
				return result
			}
			result = append(result, event)
		case <-time.After(10 * time.Second):
			t.Fatalf("等待事件超时，已收到 %+v", result)
		}
	}
	return result
}

// drainUntilTerminal 读到终态事件或通道关闭为止。
func drainUntilTerminal(t *testing.T, events <-chan LifecycleEvent) []LifecycleEvent {
	t.Helper()
	var result []LifecycleEvent
	deadline := time.After(15 * time.Second)
	for {
		select {
		case event, ok := <-events:
			if !ok {
				return result
			}
			result = append(result, event)
			if event.Type.Terminal() {
				return result
			}
		case <-deadline:
			t.Fatalf("等待终态超时，已收到 %+v", result)
		}
	}
}

func hasType(events []LifecycleEvent, want LifecycleEventType) bool {
	for _, event := range events {
		if event.Type == want {
			return true
		}
	}
	return false
}

// readFakeStdin 读回 fake 脚本落盘的 stdin 行。
func readFakeStdin(t *testing.T, driver *ProcessDriver) []string {
	t.Helper()
	data, err := os.ReadFile(driver.config.PinnedArtifact + ".stdin")
	if err != nil {
		t.Fatalf("读取 fake-PiG 的 stdin 记录失败: %v", err)
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestProcessDriverEnvironmentIsPIGOnly 证明进程环境不继承宿主凭据或
// Provider 配置，只保留 PiG 身份与只读语义。
//
// 切片 B 之后多一项：裁决 socket 的路径（wire.GateSocketEnv）。它不是
// 凭据也不是身份——路径本身说明不了谁是谁，裁决用的身份来自 Manager 的
// 记录——但它确实是子进程能碰到治理面的唯一入口，所以必须由 Manager 写，
// 且只能写这一条。这一项仍然不许带别的宿主变量。
func TestProcessDriverEnvironmentIsPIGOnly(t *testing.T) {
	driver, request := processDriverFixture(t, "turn-stop.jsonl")
	for _, item := range driver.processEnvironment(request, noTaskGate{}) {
		if !strings.HasPrefix(item, "PIG_") {
			t.Fatalf("子进程环境越界: %q", item)
		}
	}
}

// TestProcessDriverSendsProbeThenPrompt 钉住驱动与 PiG 的 stdin 协议：
// 先发 get_state 就绪探针，收到成功响应后合成 registered，再发 prompt。
// 提示词来自 LaunchRequest.Prompt，确实写进了子进程 stdin。
func TestProcessDriverSendsProbeThenPrompt(t *testing.T) {
	driver, request := processDriverFixture(t, "turn-stop.jsonl")
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	received := drainUntilTerminal(t, events)

	// 协议顺序：registered（探针响应合成）在所有 agent 事件之前。
	if len(received) < 2 || received[0].Type != LifecycleEventRegistered {
		t.Fatalf("first event = %+v, want registered from the get_state probe", received)
	}
	if received[len(received)-1].Type != LifecycleEventCompleted {
		t.Fatalf("terminal = %+v, want completed", received[len(received)-1])
	}
	if !hasType(received, LifecycleEventProgress) {
		t.Fatalf("no progress event in %+v", received)
	}
	for index, event := range received {
		if event.RuntimeID != request.Execution.RuntimeID ||
			event.TenantID != request.Semantics.TenantID ||
			event.TaskID != request.Semantics.TaskID {
			t.Fatalf("event[%d] identity was not normalized: %+v", index, event)
		}
		if event.Sequence != int64(index+1) {
			t.Fatalf("event[%d].Sequence = %d, want %d", index, event.Sequence, index+1)
		}
	}

	// stdin 上实际写的两条命令。
	lines := readFakeStdin(t, driver)
	if len(lines) != 2 {
		t.Fatalf("stdin lines = %q, want exactly probe + prompt", lines)
	}
	var probe, prompt map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &probe); err != nil {
		t.Fatalf("stdin[0] = %q: %v", lines[0], err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &prompt); err != nil {
		t.Fatalf("stdin[1] = %q: %v", lines[1], err)
	}
	if probe["type"] != "get_state" || probe["id"] == "" {
		t.Fatalf("probe = %v, want get_state with an id", probe)
	}
	if prompt["type"] != "prompt" || prompt["message"] != request.Prompt || prompt["id"] == "" {
		t.Fatalf("prompt = %v, want prompt carrying %q", prompt, request.Prompt)
	}
}

// TestProcessDriverLaunchArgumentsAreRPCMode 钉住 A.1：命令行只剩
// `--mode rpc` 加调用方的 LaunchArguments，不再有 PiG 不认识的
// `--pig-runtime-id` / `--pig-task-id`；治理事实经环境变量下发。
func TestProcessDriverLaunchArgumentsAreRPCMode(t *testing.T) {
	out := t.TempDir() + "/argv.txt"
	config := fakePiGLaunchWithScript(t, "argv", fakePiGScript(t, "turn-stop.jsonl",
		`printf '%s\n' "$@" > `+out+"\n"))
	release := validRelease()
	release.ArtifactDigest = config.ArtifactDigest
	config.LaunchArguments = []string{"--no-session"}
	driver, err := NewProcessDriver(config, validDriverDescriptor(config, release))
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	_, request := processDriverFixture(t, "turn-stop.jsonl")
	request.Execution.Release.ArtifactDigest = config.ArtifactDigest
	request.Execution.PinnedArtifact = config.PinnedArtifact
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	drainUntilTerminal(t, events)

	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("读取 argv 失败: %v", err)
	}
	args := strings.Fields(string(data))
	if len(args) < 2 || args[0] != "--mode" || args[1] != "rpc" {
		t.Fatalf("argv = %q, want --mode rpc first", args)
	}
	for _, arg := range args {
		if arg == "--pig-runtime-id" || arg == "--pig-task-id" {
			t.Fatalf("argv carries a flag PiG silently drops: %q", args)
		}
	}
	if !hasString(args, "--no-session") {
		t.Fatalf("argv = %q, want caller LaunchArguments preserved", args)
	}
}

func hasString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

// TestProcessDriverTurnErrorIsFailed 用真 PiG 的录制件（假 key，HTTP 401）
// 断言终态是 failed 且 FailureReason 带PiG 的 errorMessage。
func TestProcessDriverTurnErrorIsFailed(t *testing.T) {
	driver, request := processDriverFixture(t, "turn-auth-error.jsonl")
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	received := drainUntilTerminal(t, events)
	last := received[len(received)-1]
	if last.Type != LifecycleEventFailed || last.Terminal == nil ||
		last.Terminal.State != TerminalFailed {
		t.Fatalf("terminal = %+v, want failed", last)
	}
	if !strings.Contains(last.Terminal.FailureReason, "401") {
		t.Fatalf("FailureReason = %q, want PiG's 401 errorMessage", last.Terminal.FailureReason)
	}
	if received[0].Type != LifecycleEventRegistered {
		t.Fatalf("first event = %+v, want registered", received[0])
	}
	if !hasType(received, LifecycleEventProgress) {
		t.Fatalf("no progress in %+v", received)
	}
	// 录制件里的 system / user message_end 不该成为进度；assistant 的
	// 应该。只有一个 assistant message_end → 恰好一条「assistant message end」
	// 加一条 turn_end 进度。
	var assistantEnds int
	for _, event := range received {
		if strings.HasPrefix(event.Detail, "assistant message end") {
			assistantEnds++
		}
	}
	if assistantEnds != 1 {
		t.Fatalf("assistant message_end progress count = %d, want 1", assistantEnds)
	}
}

// TestProcessDriverToolTurnIsProgressThenCompleted 用构造的工具调用轮
// 断言 tool_execution_start / end 各成一条 progress、toolUse 的
// turn_end 不是终态、最终 stop 的轮次合成 completed。
func TestProcessDriverToolTurnIsProgressThenCompleted(t *testing.T) {
	driver, request := processDriverFixture(t, "turn-tool-use.jsonl")
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	received := drainUntilTerminal(t, events)
	var toolStarts, toolEnds, terminals int
	for _, event := range received {
		switch {
		case strings.HasPrefix(event.Detail, "tool start: read"):
			toolStarts++
		case strings.HasPrefix(event.Detail, "tool end: read"):
			toolEnds++
		}
		if event.Type.Terminal() {
			terminals++
		}
	}
	if toolStarts != 1 || toolEnds != 1 {
		t.Fatalf("tool progress = %d start / %d end, want 1 / 1", toolStarts, toolEnds)
	}
	if terminals != 1 || received[len(received)-1].Type != LifecycleEventCompleted {
		t.Fatalf("terminals = %d, last = %+v, want exactly one completed", terminals, received[len(received)-1])
	}
	if received[len(received)-1].Terminal == nil || received[len(received)-1].Terminal.State != TerminalSucceeded {
		t.Fatalf("terminal = %+v, want succeeded", received[len(received)-1].Terminal)
	}
}

// TestProcessDriverAbortedTurnIsCancelled 用实测录制的 abort 件断言
// stopReason=aborted → cancelled。
func TestProcessDriverAbortedTurnIsCancelled(t *testing.T) {
	driver, request := processDriverFixture(t, "turn-aborted.jsonl")
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	received := drainUntilTerminal(t, events)
	last := received[len(received)-1]
	if last.Type != LifecycleEventCancelled || last.Terminal == nil ||
		last.Terminal.State != TerminalCancelled {
		t.Fatalf("terminal = %+v, want cancelled", last)
	}
}

// TestProcessDriverCancelsIsolatedProcessViaAbort 证明非强杀取消走 PiG 的
// abort 命令：驱动往 stdin 写 abort，PiG 收尾后进程自己退出，驱动补发
// 取消终态。
func TestProcessDriverCancelsIsolatedProcessViaAbort(t *testing.T) {
	// 脚本：对 prompt 不回放，读到 abort 后回放 abort 录制件并退出。
	script := "#!/bin/sh\n" +
		"while IFS= read -r line; do\n" +
		"  printf '%s\\n' \"$line\" >> \"$0.stdin\"\n" +
		"  case \"$line\" in\n" +
		"    *'\"type\":\"get_state\"'*) printf '%s\\n' '{\"id\":\"probe-1\",\"type\":\"response\",\"command\":\"get_state\",\"success\":true,\"data\":{}}'\n;;\n" +
		"    *'\"type\":\"prompt\"'*) printf '%s\\n' '{\"id\":\"p1\",\"type\":\"response\",\"command\":\"prompt\",\"success\":true,\"data\":{\"disposition\":\"started\"}}' '{\"type\":\"agent_start\"}'\n;;\n" +
		"    *'\"type\":\"abort\"'*) /bin/cat <<'EOF'\n" +
		strings.TrimRight(readRecording(t, "turn-aborted.jsonl"), "\n") + "\n" +
		"EOF\nexit 0\n;;\n" +
		"  esac\n" +
		"done\n"
	config := fakePiGLaunchWithScript(t, "abort-on-cancel", script)
	release := validRelease()
	release.ArtifactDigest = config.ArtifactDigest
	driver, err := NewProcessDriver(config, validDriverDescriptor(config, release))
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	_, request := processDriverFixture(t, "turn-stop.jsonl")
	request.Execution.Release.ArtifactDigest = config.ArtifactDigest
	request.Execution.PinnedArtifact = config.PinnedArtifact

	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	pre := collectEvents(t, events, 2)
	if pre[0].Type != LifecycleEventRegistered {
		t.Fatalf("pre-cancel events = %+v", pre)
	}
	// 第二个是 prompt 响应后的 agent_start（不产生事件）之后的合成心跳
	// 或 abort 路径之前的任何进度——取消前只要不是终态就行。
	if pre[1].Type.Terminal() {
		t.Fatalf("terminal arrived before Cancel: %+v", pre[1])
	}
	result, err := driver.Cancel(t.Context(), CancellationRequest{
		RuntimeID: request.Execution.RuntimeID,
		TaskID:    request.Semantics.TaskID,
		Reason:    "operator requested cancellation",
	})
	if err != nil || result.State != CancellationTerminalPending {
		t.Fatalf("Cancel() = %+v, %v", result, err)
	}
	received := append(pre, drainUntilTerminal(t, events)...)
	last := received[len(received)-1]
	if last.Type != LifecycleEventCancelled || last.Terminal == nil ||
		last.Terminal.State != TerminalCancelled {
		t.Fatalf("terminal event = %+v, want cancelled", last)
	}
	// abort 确实写进了 stdin。
	var sawAbort bool
	for _, line := range readFakeStdin(t, driver) {
		if strings.Contains(line, `"type":"abort"`) {
			sawAbort = true
		}
	}
	if !sawAbort {
		t.Fatal("Cancel did not write an abort command to PiG's stdin")
	}
}

func readRecording(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "pig-rpc", name))
	if err != nil {
		t.Fatalf("读取录制件失败: %v", err)
	}
	return string(data)
}

// TestProcessDriverForceCancelKillsProcess 强杀取消直接终止进程，由
// 驱动补发取消终态，避免事件流悬空。
func TestProcessDriverForceCancelKillsProcess(t *testing.T) {
	script := "#!/bin/sh\n" +
		"while IFS= read -r line; do\n" +
		"  case \"$line\" in\n" +
		"    *'\"type\":\"get_state\"'*) printf '%s\\n' '{\"id\":\"probe-1\",\"type\":\"response\",\"command\":\"get_state\",\"success\":true,\"data\":{}}'\n;;\n" +
		"    *'\"type\":\"prompt\"'*) printf '%s\\n' '{\"id\":\"p1\",\"type\":\"response\",\"command\":\"prompt\",\"success\":true}' '{\"type\":\"agent_start\"}' '{\"type\":\"turn_start\"}'\n;;\n" +
		"  esac\n" +
		"done\n"
	config := fakePiGLaunchWithScript(t, "force-kill", script)
	release := validRelease()
	release.ArtifactDigest = config.ArtifactDigest
	driver, err := NewProcessDriver(config, validDriverDescriptor(config, release))
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	_, request := processDriverFixture(t, "turn-stop.jsonl")
	request.Execution.Release.ArtifactDigest = config.ArtifactDigest
	request.Execution.PinnedArtifact = config.PinnedArtifact
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	_ = collectEvents(t, events, 4)
	result, err := driver.Cancel(t.Context(), CancellationRequest{RuntimeID: request.Execution.RuntimeID, TaskID: request.Semantics.TaskID, Force: true})
	if err != nil || result.State != CancellationTerminalPending {
		t.Fatalf("Cancel(force) = %+v, %v", result, err)
	}
	received := drainUntilTerminal(t, events)
	if last := received[len(received)-1]; last.Type != LifecycleEventCancelled {
		t.Fatalf("terminal = %+v, want cancelled", last)
	}
}

// TestProcessDriverEmitsTerminalWhenParentContextCancelsWhileStreaming 覆盖
// 父上下文取消的终态兜底路径：取消后消费者**能**观察到 cancelled 终态。
func TestProcessDriverEmitsTerminalWhenParentContextCancelsWhileStreaming(t *testing.T) {
	driver, request := processDriverFixture(t, "turn-stop.jsonl")
	ctx, cancel := context.WithCancel(t.Context())
	events, err := driver.Launch(ctx, request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	cancel()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case event, ok := <-events:
			if event.Type == LifecycleEventCancelled {
				if event.Terminal == nil || event.Terminal.State != TerminalCancelled {
					t.Fatalf("cancelled terminal = %+v, want TerminalCancelled", event)
				}
				return
			}
			if !ok {
				t.Fatalf("channel closed without a Cancelled terminal")
			}
		case <-deadline:
			t.Fatalf("no Cancelled terminal within 10s")
		}
	}
}

// TestProcessDriverConvertsCrashToFailedTerminal 证明非法退出码会被归一为
// 失败终态，而不是让 Manager 等待一个已经消失的进程。
func TestProcessDriverConvertsCrashToFailedTerminal(t *testing.T) {
	script := "#!/bin/sh\n" +
		"while IFS= read -r line; do\n" +
		"  case \"$line\" in\n" +
		"    *'\"type\":\"get_state\"'*) printf '%s\\n' '{\"id\":\"probe-1\",\"type\":\"response\",\"command\":\"get_state\",\"success\":true,\"data\":{}}'\n;;\n" +
		"    *'\"type\":\"prompt\"'*) printf '%s\\n' '{\"id\":\"p1\",\"type\":\"response\",\"command\":\"prompt\",\"success\":true}'\nexit 42\n;;\n" +
		"  esac\n" +
		"done\nexit 42\n"
	config := fakePiGLaunchWithScript(t, "crash", script)
	release := validRelease()
	release.ArtifactDigest = config.ArtifactDigest
	driver, err := NewProcessDriver(config, validDriverDescriptor(config, release))
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	_, request := processDriverFixture(t, "turn-stop.jsonl")
	request.Execution.Release.ArtifactDigest = config.ArtifactDigest
	request.Execution.PinnedArtifact = config.PinnedArtifact
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	received := drainUntilTerminal(t, events)
	last := received[len(received)-1]
	if last.Type != LifecycleEventFailed || last.Terminal == nil ||
		last.Terminal.State != TerminalFailed {
		t.Fatalf("crash terminal = %+v, want failed", last)
	}
	if !strings.Contains(last.Terminal.FailureReason, "exit") {
		t.Fatalf("crash FailureReason = %q, want exit status", last.Terminal.FailureReason)
	}
}

// TestProcessDriverExitsCleanlyWithoutTurnEnd 证明进程 exit 0 但没发
// turn_end 时仍判 failed——没有结果就不是成功。
func TestProcessDriverExitsCleanlyWithoutTurnEnd(t *testing.T) {
	script := "#!/bin/sh\n" +
		"while IFS= read -r line; do\n" +
		"  case \"$line\" in\n" +
		"    *'\"type\":\"get_state\"'*) printf '%s\\n' '{\"id\":\"probe-1\",\"type\":\"response\",\"command\":\"get_state\",\"success\":true,\"data\":{}}'\n;;\n" +
		"    *'\"type\":\"prompt\"'*) printf '%s\\n' '{\"id\":\"p1\",\"type\":\"response\",\"command\":\"prompt\",\"success\":true}'\nexit 0\n;;\n" +
		"  esac\n" +
		"done\nexit 0\n"
	config := fakePiGLaunchWithScript(t, "exit0", script)
	release := validRelease()
	release.ArtifactDigest = config.ArtifactDigest
	driver, err := NewProcessDriver(config, validDriverDescriptor(config, release))
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	_, request := processDriverFixture(t, "turn-stop.jsonl")
	request.Execution.Release.ArtifactDigest = config.ArtifactDigest
	request.Execution.PinnedArtifact = config.PinnedArtifact
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	received := drainUntilTerminal(t, events)
	last := received[len(received)-1]
	if last.Type != LifecycleEventFailed || last.Terminal.State != TerminalFailed {
		t.Fatalf("exit-0-without-turn_end terminal = %+v, want failed", last)
	}
}

// TestProcessDriverRejectsInvalidJSONL 证明协议错误会 fail closed 并补发
// 已脱敏的失败终态。
func TestProcessDriverRejectsInvalidJSONL(t *testing.T) {
	script := "#!/bin/sh\n" +
		"while IFS= read -r line; do\n" +
		"  case \"$line\" in\n" +
		"    *'\"type\":\"get_state\"'*) printf '%s\\n' '{\"id\":\"probe-1\",\"type\":\"response\",\"command\":\"get_state\",\"success\":true,\"data\":{}}'\n;;\n" +
		"    *'\"type\":\"prompt\"'*) /bin/echo '{not-json'\n;;\n" +
		"  esac\n" +
		"done\n"
	config := fakePiGLaunchWithScript(t, "invalid-json", script)
	release := validRelease()
	release.ArtifactDigest = config.ArtifactDigest
	driver, err := NewProcessDriver(config, validDriverDescriptor(config, release))
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	_, request := processDriverFixture(t, "turn-stop.jsonl")
	request.Execution.Release.ArtifactDigest = config.ArtifactDigest
	request.Execution.PinnedArtifact = config.PinnedArtifact
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	received := drainUntilTerminal(t, events)
	last := received[len(received)-1]
	if last.Terminal == nil || last.Type != LifecycleEventFailed ||
		!strings.Contains(last.Terminal.FailureReason, ErrEventStreamInvalid.Error()) {
		t.Fatalf("invalid JSON terminal = %+v", last)
	}
}

// TestProcessDriverToleratesUnknownEventTypes 钉住容错立场：PiG 随版本
// 新增的事件类型不能让驱动判 failed——流继续，终态照常由 turn_end 合成。
func TestProcessDriverToleratesUnknownEventTypes(t *testing.T) {
	data := readRecording(t, "turn-stop.jsonl")
	injected := strings.Replace(data, `{"type":"turn_start"}`,
		`{"type":"turn_start"}`+"\n"+`{"type":"some_future_event","x":1}`+"\n"+`{"id":"z","noType":true}`, 1)
	lines := strings.Split(strings.TrimRight(injected, "\n"), "\n")
	var builder strings.Builder
	builder.WriteString("#!/bin/sh\nwhile IFS= read -r line; do\n  case \"$line\" in\n")
	builder.WriteString("    *'\"type\":\"get_state\"'*) printf '%s\\n' '" + fakeGetStateResponse + "'\n;;\n")
	builder.WriteString("    *'\"type\":\"prompt\"'*) break\n;;\n  esac\ndone\n")
	for _, line := range lines {
		builder.WriteString("printf '%s\\n' '" + strings.ReplaceAll(line, "'", `'\''`) + "'\n")
	}
	config := fakePiGLaunchWithScript(t, "unknown-events", builder.String())
	release := validRelease()
	release.ArtifactDigest = config.ArtifactDigest
	driver, err := NewProcessDriver(config, validDriverDescriptor(config, release))
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	_, request := processDriverFixture(t, "turn-stop.jsonl")
	request.Execution.Release.ArtifactDigest = config.ArtifactDigest
	request.Execution.PinnedArtifact = config.PinnedArtifact
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	received := drainUntilTerminal(t, events)
	if last := received[len(received)-1]; last.Type != LifecycleEventCompleted {
		t.Fatalf("unknown event types broke the stream: %+v", last)
	}
	// 两行不认识的输出各留一条进度证据（不是 failed）。
	var unknown int
	for _, event := range received {
		if strings.HasPrefix(event.Detail, "unrecognised pig event:") {
			unknown++
		}
	}
	if unknown != 2 {
		t.Fatalf("unrecognised-event evidence = %d, want 2", unknown)
	}
}

// TestProcessDriverRejectsEmptyPrompt 空提示词不启动进程——没有要执行的
// 输入，Launch 没有意义。
func TestProcessDriverRejectsEmptyPrompt(t *testing.T) {
	driver, request := processDriverFixture(t, "turn-stop.jsonl")
	request.Prompt = ""
	if _, err := driver.Launch(t.Context(), request); !errors.Is(err, ErrInvalidContract) {
		t.Fatalf("Launch with empty prompt error = %v, want ErrInvalidContract", err)
	}
}

// TestProcessDriverSynthesizesHeartbeatWhileIdle 真 PiG 不发心跳；进程
// 起来后一直沉默时，驱动按固定间隔合成 heartbeat。这里用「对 prompt
// 不回放、沉默 3 秒再回放」的脚本，HeartbeatIntervalMS 设 200。
func TestProcessDriverSynthesizesHeartbeatWhileIdle(t *testing.T) {
	script := "#!/bin/sh\n" +
		"while IFS= read -r line; do\n" +
		"  case \"$line\" in\n" +
		"    *'\"type\":\"get_state\"'*) printf '%s\\n' '{\"id\":\"probe-1\",\"type\":\"response\",\"command\":\"get_state\",\"success\":true,\"data\":{}}'\n;;\n" +
		"    *'\"type\":\"prompt\"'*) /bin/sleep 1; /bin/cat <<'EOF'\n" +
		strings.TrimRight(readRecording(t, "turn-stop.jsonl"), "\n") + "\n" +
		"EOF\n;;\n" +
		"  esac\n" +
		"done\n"
	config := fakePiGLaunchWithScript(t, "idle", script)
	config.HeartbeatIntervalMS = 200
	release := validRelease()
	release.ArtifactDigest = config.ArtifactDigest
	driver, err := NewProcessDriver(config, validDriverDescriptor(config, release))
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	_, request := processDriverFixture(t, "turn-stop.jsonl")
	request.Execution.Release.ArtifactDigest = config.ArtifactDigest
	request.Execution.PinnedArtifact = config.PinnedArtifact
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	received := drainUntilTerminal(t, events)
	heartbeats := 0
	for _, event := range received {
		if event.Type == LifecycleEventHeartbeat {
			heartbeats++
		}
	}
	// 1 秒沉默、200ms 间隔：至少 2 条；上限防失控。
	if heartbeats < 2 || heartbeats > 10 {
		t.Fatalf("heartbeats = %d, want between 2 and 10 during a 1s silence", heartbeats)
	}
	if !hasType(received, LifecycleEventCompleted) {
		t.Fatalf("no completed terminal in %+v", received)
	}
	// 心跳之间要有单调性，且都带健康报告。
	var last time.Time
	for _, event := range received {
		if event.Type != LifecycleEventHeartbeat {
			continue
		}
		if event.Health == nil || event.Health.Status != HealthHealthy {
			t.Fatalf("heartbeat without healthy report: %+v", event)
		}
		if event.OccurredAt.Before(last) {
			t.Fatalf("heartbeat time regressed: %v before %v", event.OccurredAt, last)
		}
		last = event.OccurredAt
	}
}

// TestProcessDriverRejectsArtifactDrift 在启动前校验固定工件摘要。
func TestProcessDriverRejectsArtifactDrift(t *testing.T) {
	config := fakePiGLaunch(t, "turn-stop.jsonl")
	config.ArtifactDigest = strings.Repeat("b", 64)
	descriptor := RuntimeDescriptor{
		RuntimeID:        "runtime-pig-1",
		Kind:             RuntimeKindPiG,
		Version:          "1.2.3",
		ReleaseDigest:    config.ArtifactDigest,
		CapabilityDigest: testDigest,
		MaxConcurrency:   1,
		SandboxProfile:   validSandbox(),
	}
	if _, err := NewProcessDriver(config, descriptor); !errors.Is(err, ErrArtifactDrift) {
		t.Fatalf("NewProcessDriver() error = %v, want ErrArtifactDrift", err)
	}
}

// ---- 目录工件（opskeeper.io/pig-runtime-artifact/v1）----
//
// 自包含工件是一个目录：启动器脚本、PiG 二进制、（可选）受管 go 工具链。
// 摘要按目录内容算——内容变即摘要变，三者任何一个都不能漂移。这是「固定
// 工件」语义在目录形态下的诚实版本：钉一个文件时脚本改了没人知道，钉
// 目录时谁都不能动。
//
// 框架纪律沿 pluginmanifest.TreeDigest 的三条（长度前缀防「ab/c」与
// 「a/bc」同哈希、定序防走序漂移、拒绝符号链接防两台机器指向不同处），
// 但域前缀是本域自己的——插件树的摘要不能被重放为 PiG 工件的摘要。

// dirArtifact 建一个两文件的目录工件：启动器 + 假 PiG。
func dirArtifact(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nexec ./pig \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "launch.sh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write launcher: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pig"), []byte("#!/bin/sh\nsleep 0\n"), 0o755); err != nil {
		t.Fatalf("write pig: %v", err)
	}
	return dir
}

func TestHashArtifactAcceptsADirectory(t *testing.T) {
	d := dirArtifact(t)
	d1, err := HashArtifact(d)
	if err != nil {
		t.Fatalf("HashArtifact(dir): %v", err)
	}
	d2, err := HashArtifact(d)
	if err != nil {
		t.Fatalf("second HashArtifact(dir): %v", err)
	}
	if d1 != d2 || len(d1) != 64 {
		t.Fatalf("digest = %q (stable=%v), want a stable 64-hex digest", d1, d1 == d2)
	}
}

// TestHashArtifactChangesWhenAnyFileChanges: 目录里任何一个变化都移动摘要
// ——这就是「钉目录」比「钉一个文件」多买到的保证。
func TestHashArtifactChangesWhenAnyFileChanges(t *testing.T) {
	type mutation struct {
		name  string
		apply func(dir string)
	}
	cases := []mutation{
		{"launcher edited", func(d string) {
			_ = os.WriteFile(filepath.Join(d, "launch.sh"), []byte("#!/bin/sh\nexec ./pig --changed \"$\"\n"), 0o755)
		}},
		{"pig binary swapped", func(d string) {
			_ = os.WriteFile(filepath.Join(d, "pig"), []byte("#!/bin/sh\nsleep 1\n"), 0o755)
		}},
		{"a file added", func(d string) {
			_ = os.WriteFile(filepath.Join(d, "toolchains"), []byte("placeholder"), 0o644)
		}},
		{"a file removed", func(d string) {
			_ = os.Remove(filepath.Join(d, "pig"))
		}},
		{"a file renamed", func(d string) {
			_ = os.Rename(filepath.Join(d, "pig"), filepath.Join(d, "pig2"))
		}},
		{"the executable bit dropped", func(d string) {
			_ = os.Chmod(filepath.Join(d, "launch.sh"), 0o644)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fresh := dirArtifact(t)
			base, err := HashArtifact(fresh)
			if err != nil {
				t.Fatalf("before: %v", err)
			}
			c.apply(fresh)
			after, err := HashArtifact(fresh)
			if err != nil {
				t.Fatalf("after: %v", err)
			}
			if after == base {
				t.Errorf("the digest did not move: the pinned directory changed and nobody noticed")
			}
		})
	}
}

// TestHashArtifactRefusesASymlinkInTheTree: 目录里的符号链接拒绝哈希——
// 它指向的东西在部署机和管理机上可以不同。
func TestHashArtifactRefusesASymlinkInTheTree(t *testing.T) {
	d := dirArtifact(t)
	if err := os.Symlink(t.TempDir(), filepath.Join(d, "escape")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := HashArtifact(d); err == nil {
		t.Fatal("a directory containing a symlink was hashed; what it points at can differ between machines")
	}
}

// TestHashArtifactFramingIsUnambiguous: 「文件 ab 内容 c」与「文件 a 内容
// bc」必须不同哈希——长度前缀存在的原因。
func TestHashArtifactFramingIsUnambiguous(t *testing.T) {
	mk := func(name, body string) string {
		d := t.TempDir()
		if err := os.WriteFile(filepath.Join(d, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		return d
	}
	h1, err := HashArtifact(mk("ab", "c"))
	if err != nil {
		t.Fatalf("h1: %v", err)
	}
	h2, err := HashArtifact(mk("a", "bc"))
	if err != nil {
		t.Fatalf("h2: %v", err)
	}
	if h1 == h2 {
		t.Fatal("framing is ambiguous: (ab, c) and (a, bc) hash identically")
	}
}

// TestNewProcessDriverAcceptsADirectoryArtifact: 驱动以目录为固定工件，
// 摘要对得上则构造成功——装配侧从此可以指向自包含工件目录。
func TestNewProcessDriverAcceptsADirectoryArtifact(t *testing.T) {
	d := dirArtifact(t)
	digest, err := HashArtifact(d)
	if err != nil {
		t.Fatalf("HashArtifact: %v", err)
	}
	config := fakePiGLaunch(t, "turn-stop.jsonl")
	config.PinnedArtifact = d
	config.ArtifactDigest = digest
	driver, err := NewProcessDriver(config, validDriverDescriptor(config, validRelease()))
	if err != nil || driver == nil {
		t.Fatalf("NewProcessDriver with a directory artifact: (%v, %v), want success", driver != nil, err)
	}
}

// TestNewProcessDriverRejectsADirectoryArtifactWhoseContentsDrifted: 目录
// 里的一个文件变了，摘要不匹配，构造被拒。
func TestNewProcessDriverRejectsADirectoryArtifactWhoseContentsDrifted(t *testing.T) {
	d := dirArtifact(t)
	digest, err := HashArtifact(d)
	if err != nil {
		t.Fatalf("HashArtifact: %v", err)
	}
	if err := os.WriteFile(filepath.Join(d, "pig"), []byte("#!/bin/sh\nsleep 2\n"), 0o755); err != nil {
		t.Fatalf("swap pig: %v", err)
	}
	config := fakePiGLaunch(t, "turn-stop.jsonl")
	config.PinnedArtifact = d
	config.ArtifactDigest = digest
	if _, err := NewProcessDriver(config, validDriverDescriptor(config, validRelease())); !errors.Is(err, ErrArtifactDrift) {
		t.Fatalf("err = %v, want ErrArtifactDrift: a file in the pinned directory changed and the digest did not move", err)
	}
}
