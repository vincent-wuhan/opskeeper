// gate_service_e2e_test.go 是切片 B 的 fake-PiG 端到端：真的子进程、
// 真的驱动 Launch、真的两条 socket。fake 脚本读 stdin 的 JSONL 命令（与
// 切片 A 的夹具同款），在收到 prompt 之后连两条 socket：先问 gate 通道
// 「能不能跑」，放行再把调用送到 broker 通道拿结果，并把两份回复落盘供
// 断言。
//
// 它证明的是完成标准：一次子进程发起的只读调用经 gate → 放行 → broker →
// 执行 → 结果回到子进程；一个被策略拒绝的调用在台账里有 denied 行且
// 执行次数为零。
package pigruntime

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/decorators"
	"github.com/vincent-wuhan/opskeeper/core/wire"
)

// fakeSocketClient 是子进程里跑的那段「扩展」：读一个请求文件、连 socket、
// 发一行、收一行、把回复写到输出文件。它得是一个真的可执行文件（子进程
// 环境里没有 nc 也不该有），所以测试用 go build 把它编出来——与
// real_pig_smoke_integration_test.go 用 go build 编 PiG 是同一个办法。
const fakeSocketClientSource = `package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"time"
)

// 用法：client <socket> <request-json-file> <reply-out-file>
// 请求文件里是一行 JSON，原样发出去；回复原样写进输出文件。
func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: client <socket> <request> <reply>")
		os.Exit(2)
	}
	body, err := os.ReadFile(os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, "read request:", err)
		os.Exit(1)
	}
	conn, err := net.DialTimeout("unix", os.Args[1], 5*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "dial:", err)
		os.Exit(1)
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Write(append(body, '\n')); err != nil {
		fmt.Fprintln(os.Stderr, "write:", err)
		os.Exit(1)
	}
	_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		fmt.Fprintln(os.Stderr, "read:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(os.Args[3], line, 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "write reply:", err)
		os.Exit(1)
	}
}
`

// buildFakeSocketClient 编出子进程用的 socket 客户端。源码只依赖标准库，
// 所以 go build 不碰模块图；放在 t.TempDir 里，用完即删。
func buildFakeSocketClient(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go toolchain not found: %v", err)
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte(fakeSocketClientSource), 0o600); err != nil {
		t.Fatalf("write client source: %v", err)
	}
	binary := filepath.Join(dir, "client")
	cmd := exec.Command(goBin, "build", "-o", binary, src)
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build socket client: %v\n%s", err, out)
	}
	return binary
}

// e2eFixture 把驱动的 Launch 接到真的裁决服务上：provider 在 OpenTaskGate
// 时按 fixture 的作用域开通道，fake 分发器计数。
type e2eFixture struct {
	provider *recordingGateProvider
	channels *TaskChannels
	ledger   *fakeLedger
	audit    *fakeAuditSink
	dispatch *fakeHostStatusDispatcher
}

// recordingGateProvider 记下驱动为这次执行开的通道，供断言路径与清理。
type recordingGateProvider struct {
	fixture *e2eFixture
}

func (p *recordingGateProvider) OpenTaskGate(_ context.Context, request LaunchRequest) (TaskGate, error) {
	scope := channelScopeFixture()
	scope.TaskID = request.Semantics.TaskID
	scope.Semantics = request.Semantics
	gateway, err := NewToolGateway(GatewayConfig{
		Snapshot:   scope.Snapshot,
		TenantID:   scope.Semantics.TenantID,
		Manifest:   scope.Manifest,
		Exposed:    scope.Exposed,
		Roles:      []RoleAllowlist{investigatorAllowlist()},
		ReadOnly:   true,
		Limiter:    decorators.NoopLimiter{},
		Ledger:     p.fixture.ledger,
		AuditSink:  p.fixture.audit,
		Dispatcher: p.fixture.dispatch,
	})
	if err != nil {
		return nil, err
	}
	channels, err := NewTaskChannels(scope, gateway, ChannelOptions{Timeout: 10 * time.Second})
	if err != nil {
		return nil, err
	}
	p.fixture.channels = channels
	return channels, nil
}

// fakePiGWithSockets 写一个 fake-PiG 工件：读 get_state / prompt，收到
// prompt 后调 socket 客户端跑 scenario 里的那几步，再回放录制件。
//
// scenario 是一段 shell，由测试拼：每一步写一个请求文件、调客户端、把
// 回复落到 out 目录。录制件回放在其后，所以驱动看到的是正常的一轮。
func fakePiGWithSockets(t *testing.T, recording, scenario string) Config {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "pig-rpc", recording))
	if err != nil {
		t.Fatalf("读取 fake-PiG 录制件失败: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("while IFS= read -r line; do\n")
	b.WriteString("  case \"$line\" in\n")
	b.WriteString("    *'\"type\":\"get_state\"'*) printf '%s\\n' '" + fakeGetStateResponse + "'\n;;\n")
	b.WriteString("    *'\"type\":\"prompt\"'*) break\n;;\n")
	b.WriteString("  esac\n")
	b.WriteString("done\n")
	b.WriteString(scenario)
	// 回放录制件：驱动看到的是正常的一轮（与 fakePiGScript 同款）。
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		b.WriteString("printf '%s\\n' '" + strings.ReplaceAll(line, "'", `'\''`) + "'\n")
	}
	return fakePiGLaunchWithScript(t, "e2e-sockets", b.String())
}

// socketStep 是子进程里的一步：往 socket 发 request，回复落 replyName。
func socketStep(client, socketEnv, replyDir, replyName, request string) string {
	reqFile := replyDir + "/" + replyName + ".req"
	return "printf '%s' '" + request + "' > " + reqFile + "\n" +
		"\"" + client + "\" \"${" + socketEnv + "}\" " + reqFile + " " + replyDir + "/" + replyName + "\n"
}

// TestFakePiGReadOnlyCallGoesGateBrokerAndBack 是切片 B 的完成标准：
// 子进程连两条 socket，走完「gate 放行 → broker 执行 → 结果回到子进程」。
func TestFakePiGReadOnlyCallGoesGateBrokerAndBack(t *testing.T) {
	client := buildFakeSocketClient(t)
	out := t.TempDir()
	gateReq, _ := json.Marshal(wire.GateRequest{SessionID: "pig-session", ToolName: "pig.host.status"})
	toolReq, _ := json.Marshal(wire.ToolRequest{SessionID: "pig-session", ToolName: "pig.host.status"})
	scenario := socketStep(client, wire.GateSocketEnv, out, "gate", string(gateReq)) +
		socketStep(client, wire.ToolSocketEnv, out, "tool", string(toolReq))
	config := fakePiGWithSockets(t, "turn-stop.jsonl", scenario)
	config.GateProvider = &recordingGateProvider{fixture: &e2eFixture{
		ledger:   &fakeLedger{},
		audit:    &fakeAuditSink{},
		dispatch: &fakeHostStatusDispatcher{},
	}}
	provider := config.GateProvider.(*recordingGateProvider)
	release := validRelease()
	release.ArtifactDigest = config.ArtifactDigest
	descriptor := RuntimeDescriptor{
		RuntimeID:        "runtime-pig-1",
		Kind:             RuntimeKindPiG,
		Version:          "1.2.3",
		ReleaseDigest:    config.ArtifactDigest,
		CapabilityDigest: ComputeCapabilityDigest(release.Manifest),
		MaxConcurrency:   2,
		SandboxProfile:   validSandbox(),
	}
	driver, err := NewProcessDriver(config, descriptor)
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })

	request := LaunchRequest{
		Semantics: FromChatRuntimeSemantics(
			"tenant-1", "inc-1", "investigator", "conversation-1", "task-gate-1", true,
		),
		Execution: ExecutionSnapshot{
			RuntimeID:        descriptor.RuntimeID,
			Release:          release,
			CapabilityDigest: descriptor.CapabilityDigest,
			PinnedArtifact:   config.PinnedArtifact,
		},
		Prompt:          "summarise the incident",
		Deadline:        time.Now().Add(30 * time.Second),
		MaxEvents:       64,
		AllowedTools:    []string{"opskeeper.host.status"},
		HeartbeatWindow: time.Second,
	}
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	received := drainUntilTerminal(t, events)
	if !hasType(received, LifecycleEventCompleted) {
		t.Fatalf("stream did not complete: %+v", received)
	}

	// 子进程环境里确实拿到了两条 socket 的路径——这是子进程能碰到治理面
	// 的唯一入口。
	for _, item := range driver.processEnvironment(request, provider.fixture.channels) {
		if strings.HasPrefix(item, wire.GateSocketEnv+"=") || strings.HasPrefix(item, wire.ToolSocketEnv+"=") {
			continue
		}
		if !strings.HasPrefix(item, "PIG_") {
			t.Fatalf("子进程环境越界: %q", item)
		}
	}

	// gate 通道：放行，且不带载荷。
	var verdict wire.GateVerdict
	mustReadJSON(t, filepath.Join(out, "gate"), &verdict)
	if verdict.Outcome != wire.GateAllow {
		t.Fatalf("gate verdict = %+v, want allowed", verdict)
	}
	// broker 通道：结果回来了，就是分发器给的那段。
	var reply wire.ToolReply
	mustReadJSON(t, filepath.Join(out, "tool"), &reply)
	if !reply.OK() {
		t.Fatalf("tool reply error = %q, want a result", reply.Error)
	}
	if !strings.Contains(string(reply.Result), `"health":"online"`) {
		t.Fatalf("tool result = %s, want the host.status dispatcher's payload", reply.Result)
	}
	// 执行恰好一次（只有 broker 执行）；台账两行——两条通道各裁决一次。
	if provider.fixture.dispatch.calls != 1 {
		t.Fatalf("dispatch called %d times, want 1", provider.fixture.dispatch.calls)
	}
	if len(provider.fixture.ledger.starts) != 2 {
		t.Fatalf("ledger starts = %d, want 2 (gate + broker)", len(provider.fixture.ledger.starts))
	}
	for _, row := range provider.fixture.ledger.starts {
		if row.TaskID != "task-gate-1" || row.TenantID != "tenant-1" || row.CallerRole != "investigator" {
			t.Fatalf("ledger row identity = %+v, want the pinned task", row)
		}
	}
	// 进程结束后 socket 与目录都清掉了。收尾在驱动的 pump defer 里，与
	// 终态事件的送达是并发的，所以这里等一下而不是断言它已经发生。
	dir := filepath.Dir(provider.fixture.channels.SocketPath())
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("socket dir %s still exists after the process ended", dir)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestFakePiGPolicyRefusalIsRecordedAndNeverExecuted 完成标准的另一半：
// 一个被策略拒绝的调用在台账里有 denied 行，且执行次数为零。两条通道都
// 拒——gate 拒在扩展问的时候，broker 拒在有人绕过 gate 直接要执行的
// 时候（节点面的纵深防御）。
func TestFakePiGPolicyRefusalIsRecordedAndNeverExecuted(t *testing.T) {
	client := buildFakeSocketClient(t)
	out := t.TempDir()
	gateReq, _ := json.Marshal(wire.GateRequest{SessionID: "pig-session", ToolName: "pig.host.reboot"})
	toolReq, _ := json.Marshal(wire.ToolRequest{SessionID: "pig-session", ToolName: "pig.host.reboot"})
	scenario := socketStep(client, wire.GateSocketEnv, out, "gate", string(gateReq)) +
		socketStep(client, wire.ToolSocketEnv, out, "tool", string(toolReq))
	config := fakePiGWithSockets(t, "turn-stop.jsonl", scenario)
	config.GateProvider = &recordingGateProvider{fixture: &e2eFixture{
		ledger:   &fakeLedger{},
		audit:    &fakeAuditSink{},
		dispatch: &fakeHostStatusDispatcher{},
	}}
	provider := config.GateProvider.(*recordingGateProvider)
	release := validRelease()
	release.ArtifactDigest = config.ArtifactDigest
	descriptor := RuntimeDescriptor{
		RuntimeID:        "runtime-pig-1",
		Kind:             RuntimeKindPiG,
		Version:          "1.2.3",
		ReleaseDigest:    config.ArtifactDigest,
		CapabilityDigest: ComputeCapabilityDigest(release.Manifest),
		MaxConcurrency:   2,
		SandboxProfile:   validSandbox(),
	}
	driver, err := NewProcessDriver(config, descriptor)
	if err != nil {
		t.Fatalf("NewProcessDriver() error = %v", err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	request := LaunchRequest{
		Semantics: FromChatRuntimeSemantics(
			"tenant-1", "inc-1", "investigator", "conversation-1", "task-gate-1", true,
		),
		Execution: ExecutionSnapshot{
			RuntimeID:        descriptor.RuntimeID,
			Release:          release,
			CapabilityDigest: descriptor.CapabilityDigest,
			PinnedArtifact:   config.PinnedArtifact,
		},
		Prompt:          "summarise the incident",
		Deadline:        time.Now().Add(30 * time.Second),
		MaxEvents:       64,
		AllowedTools:    []string{"opskeeper.host.status"},
		HeartbeatWindow: time.Second,
	}
	events, err := driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	received := drainUntilTerminal(t, events)
	if !hasType(received, LifecycleEventCompleted) {
		t.Fatalf("stream did not complete: %+v", received)
	}

	var verdict wire.GateVerdict
	mustReadJSON(t, filepath.Join(out, "gate"), &verdict)
	if verdict.Outcome != wire.GateBlock {
		t.Fatalf("gate verdict = %+v, want blocked", verdict)
	}
	var reply wire.ToolReply
	mustReadJSON(t, filepath.Join(out, "tool"), &reply)
	if reply.OK() {
		t.Fatalf("broker returned a result for a refused call: %s", reply.Result)
	}
	if provider.fixture.dispatch.calls != 0 {
		t.Fatalf("dispatch called %d times, want 0 (refused on both channels)", provider.fixture.dispatch.calls)
	}
	if len(provider.fixture.ledger.starts) != 2 {
		t.Fatalf("ledger starts = %d, want 2 denied rows (one per channel)", len(provider.fixture.ledger.starts))
	}
	for _, row := range provider.fixture.ledger.starts {
		if row.Decision != "blocked" || row.DenyReason != DenyReasonUndeclaredTool {
			t.Fatalf("ledger row = %+v, want blocked/undeclared_tool", row)
		}
	}
	for _, ev := range provider.fixture.audit.events {
		if ev.Status != audit.StatusDenied || ev.ErrorCode != DenyReasonUndeclaredTool {
			t.Fatalf("audit event = %+v, want denied/undeclared_tool", ev)
		}
	}
}

// mustReadJSON 读子进程落盘的回复行并解出来。
func mustReadJSON(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("unmarshal %s (%q): %v", path, strings.TrimSpace(string(data)), err)
	}
}
