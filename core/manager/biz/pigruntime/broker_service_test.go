// broker_service_test.go 是切片 B 的执行通道单元测试：一条 unix socket、
// 一行 wire.ToolRequest 进、一行 wire.ToolReply 出。放行的调用被 Manager
// 执行并回结果；被 Admit 拒绝的调用回 Error 且执行次数为零。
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

	"github.com/vincent-wuhan/opskeeper/core/wire"
)

// fakeHostStatusDispatcher 是 host.status 的进程内 fake：返回固定 JSON，
// 计数调用。fake 而不是真的 HostStatusDispatcher，是因为这里测的是通道
// 与网关的合同，不是工具本身（工具自己的测试在 host_status_test.go）。
type fakeHostStatusDispatcher struct {
	calls int
	err   error
}

func (d *fakeHostStatusDispatcher) Dispatch(
	_ context.Context, _ ResolvedTool, _ ToolCallRequest,
) (string, error) {
	d.calls++
	if d.err != nil {
		return "", d.err
	}
	return `{"runtime_id":"runtime-pig-1","health":"online"}`, nil
}

// askTool 连执行通道发一条请求并解出回复。
func askTool(t *testing.T, fx *gateServiceFixture, request any) wire.ToolReply {
	t.Helper()
	client := dialSocketLine(t, fx.channels.ToolSocketPath())
	var reply wire.ToolReply
	if err := json.Unmarshal(client.send(t, request), &reply); err != nil {
		t.Fatalf("unmarshal tool reply: %v", err)
	}
	return reply
}

// toolRequest 是一条合法的 host.status 执行请求。
func toolRequest() wire.ToolRequest {
	return wire.ToolRequest{
		SessionID: "session-of-the-pig-process",
		ToolName:  "pig.host.status",
	}
}

// TestBrokerChannelRunsAPermittedCallAndReturnsTheResult 放行的调用被
// 执行并回结果：一次调用，一次分发，起始行与收尾行都落。
func TestBrokerChannelRunsAPermittedCallAndReturnsTheResult(t *testing.T) {
	fx := newBrokerFixture(t, nil)
	reply := askTool(t, fx, toolRequest())
	if !reply.OK() {
		t.Fatalf("reply error = %q, want a result", reply.Error)
	}
	if !strings.Contains(string(reply.Result), `"health":"online"`) {
		t.Fatalf("result = %s, want the dispatcher's payload", reply.Result)
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 1 {
		t.Fatalf("dispatch called %d times, want 1", calls)
	}
	if len(fx.ledger.starts) != 1 || fx.ledger.starts[0].Decision != "allowed" {
		t.Fatalf("starts = %+v, want one allowed row", fx.ledger.starts)
	}
	if len(fx.ledger.ends) != 1 || fx.ledger.ends[0].Status != "success" {
		t.Fatalf("ends = %+v, want one success end row", fx.ledger.ends)
	}
}

// newBrokerFixture 与 newGateServiceFixture 同一装配，但分发器换成
// host.status 的 fake——执行通道要真的分发。
func newBrokerFixture(t *testing.T, mutate func(*GatewayConfig, *TaskScope)) *gateServiceFixture {
	t.Helper()
	fx := newGateServiceFixture(t, func(config *GatewayConfig, scope *TaskScope) {
		config.Dispatcher = &fakeHostStatusDispatcher{}
		if mutate != nil {
			mutate(config, scope)
		}
	})
	return fx
}

// TestBrokerChannelRefusesUndeclaredTool 工具不在清单：回 Error，执行
// 次数为零，denied 行落台账。
func TestBrokerChannelRefusesUndeclaredTool(t *testing.T) {
	fx := newBrokerFixture(t, nil)
	request := toolRequest()
	request.ToolName = "pig.host.reboot"
	reply := askTool(t, fx, request)
	if reply.OK() {
		t.Fatalf("an undeclared tool produced a result: %s", reply.Result)
	}
	if !strings.Contains(reply.Error, "not part of this runtime's declared capabilities") {
		t.Fatalf("error = %q, want the undeclared reason", reply.Error)
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 0 {
		t.Fatalf("dispatch called %d times, want 0", calls)
	}
	if len(fx.ledger.starts) != 1 || fx.ledger.starts[0].DenyReason != DenyReasonUndeclaredTool {
		t.Fatalf("ledger = %+v, want one denied row", fx.ledger.starts)
	}
}

// TestBrokerChannelRefusesWhenTheRoleIsNotAllowed 角色闸。
func TestBrokerChannelRefusesWhenTheRoleIsNotAllowed(t *testing.T) {
	fx := newBrokerFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		config.Roles = []RoleAllowlist{{Role: "operator", Tools: []string{"opskeeper.host.status"}}}
	})
	reply := askTool(t, fx, toolRequest())
	if reply.OK() {
		t.Fatal("a role the allowlist does not name produced a result")
	}
	if !strings.Contains(reply.Error, "not allowed to run this tool") {
		t.Fatalf("error = %q, want the role reason", reply.Error)
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 0 {
		t.Fatalf("dispatch called %d times, want 0", calls)
	}
}

// TestBrokerChannelFailsClosedWhenTheLedgerIsUnwritable 台账写不进：
// 起始行写不进就没有分发（B.3 的 Manager 侧测试）。
func TestBrokerChannelFailsClosedWhenTheLedgerIsUnwritable(t *testing.T) {
	fx := newBrokerFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		config.Ledger = &fakeLedger{failNext: true}
	})
	reply := askTool(t, fx, toolRequest())
	if reply.OK() {
		t.Fatal("a call whose evidence row could not be written produced a result")
	}
	if !strings.Contains(reply.Error, "could not be recorded") {
		t.Fatalf("error = %q, want the ledger reason", reply.Error)
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 0 {
		t.Fatalf("dispatch called %d times, want 0 (no evidence row, no dispatch)", calls)
	}
	if len(fx.auditSink.events) == 0 {
		t.Fatal("audit events empty; audit is the last line of evidence when the ledger is down")
	}
}

// TestBrokerChannelReportsAToolFailureWithoutPretendingSuccess 工具自己
// 失败：回 Error（模型读到的是一次失败），但那次调用确实分发过——收尾行
// 落 error，不是 blocked。
func TestBrokerChannelReportsAToolFailureWithoutPretendingSuccess(t *testing.T) {
	fx := newBrokerFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		config.Dispatcher = &fakeHostStatusDispatcher{err: errors.New("the registry row is unreadable")}
	})
	reply := askTool(t, fx, toolRequest())
	if reply.OK() {
		t.Fatal("a failed tool produced a result")
	}
	if !strings.Contains(reply.Error, "registry row is unreadable") {
		t.Fatalf("error = %q, want the tool's own failure", reply.Error)
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 1 {
		t.Fatalf("dispatch called %d times, want 1 (the call was permitted)", calls)
	}
	if len(fx.ledger.ends) != 1 || fx.ledger.ends[0].Status != "error" {
		t.Fatalf("ends = %+v, want one error end row", fx.ledger.ends)
	}
}

// TestBrokerChannelRefusesAResultThatIsNotJSON 工具的结果不是模型能读
// 的 JSON：当它失败，而不是把坏字节塞进模型的上下文。
func TestBrokerChannelRefusesAResultThatIsNotJSON(t *testing.T) {
	fx := newBrokerFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		config.Dispatcher = notJSONDispatcher{}
	})
	reply := askTool(t, fx, toolRequest())
	if reply.OK() {
		t.Fatalf("a non-JSON result was returned verbatim: %s", reply.Result)
	}
	if !strings.Contains(reply.Error, "not JSON") {
		t.Fatalf("error = %q, want the unreadable-result reason", reply.Error)
	}
}

// notJSONDispatcher 返回不是 JSON 的「结果」。
type notJSONDispatcher struct{}

func (notJSONDispatcher) Dispatch(context.Context, ResolvedTool, ToolCallRequest) (string, error) {
	return "definitely not json", nil
}

// TestBrokerChannelFailsClosedOnUnparseableLine 读不懂的一行是拒绝。
func TestBrokerChannelFailsClosedOnUnparseableLine(t *testing.T) {
	fx := newBrokerFixture(t, nil)
	client := dialSocketLine(t, fx.channels.ToolSocketPath())
	var reply wire.ToolReply
	if err := json.Unmarshal(client.send(t, "this is not json"), &reply); err != nil {
		t.Fatalf("unmarshal reply: %v", err)
	}
	if reply.OK() {
		t.Fatal("an unparseable line produced a result")
	}
}

// TestBrokerChannelFailsClosedOnToollessCall 没有名字的调用不能跑。
func TestBrokerChannelFailsClosedOnToollessCall(t *testing.T) {
	fx := newBrokerFixture(t, nil)
	reply := askTool(t, fx, wire.ToolRequest{SessionID: "s"})
	if reply.OK() {
		t.Fatal("a call with no name produced a result")
	}
}

// TestBrokerChannelIsOneJSONLinePerReply 行协议：同一连接带多次调用。
func TestBrokerChannelIsOneJSONLinePerReply(t *testing.T) {
	fx := newBrokerFixture(t, nil)
	client := dialSocketLine(t, fx.channels.ToolSocketPath())
	for i := 0; i < 3; i++ {
		var reply wire.ToolReply
		if err := json.Unmarshal(client.send(t, toolRequest()), &reply); err != nil {
			t.Fatalf("round %d: unmarshal reply: %v", i, err)
		}
		if !reply.OK() {
			t.Fatalf("round %d error = %q", i, reply.Error)
		}
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 3 {
		t.Fatalf("dispatch called %d times, want 3", calls)
	}
}

// TestBrokerSocketIsPrivateAndCleanedUp socket 权限与清理（与裁决通道
// 同一个私有目录，这里只再钉一次文件本身）。
func TestBrokerSocketIsPrivateAndCleanedUp(t *testing.T) {
	fx := newBrokerFixture(t, nil)
	path := fx.channels.ToolSocketPath()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat broker socket: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("broker socket mode = %v, want 0600", info.Mode().Perm())
	}
	dir := filepath.Dir(path)
	if err := fx.channels.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket dir still exists after Close: %v", err)
	}
}

// TestBrokerChannelForgedSessionIDCannotSwitchIdentity OQ-3 在执行通道
// 上的同一断言：伪造的 SessionID 换不到身份，台账里落的仍是钉住的任务。
func TestBrokerChannelForgedSessionIDCannotSwitchIdentity(t *testing.T) {
	fx := newBrokerFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		// 只放 operator：钉住的 investigator 会被拒。若身份随 SessionID
		// 走，一个自称 operator 会话的请求就能跑到结果。
		config.Roles = []RoleAllowlist{{Role: "operator", Tools: []string{"opskeeper.host.status"}}}
	})
	for _, session := range []string{"session-of-the-operator-task", "task-gate-2", ""} {
		request := toolRequest()
		request.SessionID = session
		reply := askTool(t, fx, request)
		if reply.OK() {
			t.Fatalf("session %q switched identity and reached the operator allowlist", session)
		}
		row := fx.ledger.starts[len(fx.ledger.starts)-1]
		if row.TaskID != "task-gate-1" || row.CallerRole != "investigator" {
			t.Fatalf("session %q moved the ledger row to %+v", session, row)
		}
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 0 {
		t.Fatalf("dispatch called %d times, want 0", calls)
	}
}

// TestAdjudicationIsDeliberatelyTwicePerCall 钉住「一次调用裁决两次」的
// 事实（与节点面的纵深防御同构）：gate 通道一次、broker 通道一次，两次
// 都过网关、都落台账。这不是重复——gate 在 agent 进程内的扩展里，替换
// 掉那个扩展就能让「能不能跑」的检查沉默；broker 是宿主代码，只按名字
// 可达。两次裁决是两条不同的防线，台账里两行是各自的证据。
func TestAdjudicationIsDeliberatelyTwicePerCall(t *testing.T) {
	fx := newBrokerFixture(t, nil)
	verdict := askGate(t, fx, gateRequest())
	if verdict.Outcome != wire.GateAllow {
		t.Fatalf("gate outcome = %q, want allowed", verdict.Outcome)
	}
	reply := askTool(t, fx, toolRequest())
	if !reply.OK() {
		t.Fatalf("broker error = %q, want a result", reply.Error)
	}
	// 两次裁决，两行台账，一次执行。
	if len(fx.ledger.starts) != 2 {
		t.Fatalf("ledger starts = %d, want 2 (one per channel)", len(fx.ledger.starts))
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 1 {
		t.Fatalf("dispatch called %d times, want 1 (only the broker channel executes)", calls)
	}
}

// TestBrokerChannelIsAlsoBoundedByTheReadOnlyHardGate 执行通道与裁决
// 通道过同一套闸：只读硬闸在 broker 侧同样拦截。
func TestBrokerChannelIsAlsoBoundedByTheReadOnlyHardGate(t *testing.T) {
	fx := newBrokerFixture(t, func(config *GatewayConfig, scope *TaskScope) {
		scope.Manifest.Tools = append(scope.Manifest.Tools, ManifestTool{
			RuntimeToolID: "pig.config.write",
			StableToolID:  "opskeeper.config.write",
			Name:          "Config Write",
			Class:         ToolClassWrite,
			ResourceScope: "config",
		})
		scope.Exposed = append(scope.Exposed, ExposedTool{
			StableToolID: "opskeeper.config.write", Name: "Config Write", Class: "write", ResourceScope: "config",
		})
		scope.Snapshot.CapabilityDigest = ComputeCapabilityDigest(scope.Manifest)
		config.Manifest = scope.Manifest
		config.Exposed = scope.Exposed
		config.Roles = append(config.Roles, RoleAllowlist{
			Role: "investigator", Tools: []string{"opskeeper.host.status", "opskeeper.config.write"},
		})
	})
	request := toolRequest()
	request.ToolName = "pig.config.write"
	reply := askTool(t, fx, request)
	if reply.OK() {
		t.Fatal("a write tool under a read-only release produced a result")
	}
	if !strings.Contains(reply.Error, "read-only release") {
		t.Fatalf("error = %q, want the read-only reason", reply.Error)
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 0 {
		t.Fatalf("dispatch called %d times, want 0", calls)
	}
}

// TestBrokerReplyForRateLimitedCall 限流闸在执行通道上的拒绝。
func TestBrokerReplyForRateLimitedCall(t *testing.T) {
	fx := newBrokerFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		config.Limiter = denyLimiter{}
	})
	reply := askTool(t, fx, toolRequest())
	if reply.OK() {
		t.Fatal("a rate-limited call produced a result")
	}
	if !strings.Contains(reply.Error, "too many calls") {
		t.Fatalf("error = %q, want the rate-limit reason", reply.Error)
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 0 {
		t.Fatalf("dispatch called %d times, want 0", calls)
	}
}

// TestBrokerChannelTimesOutAsRefusal 超时：一次裁决超过通道时限，回复
// 是错误，不是静默断开。blocking dispatcher 尊重 ctx（真实现也应该：
// 工具的取消就是请求的取消），挂在分发里直到超时或测试收尾。
func TestBrokerChannelTimesOutAsRefusal(t *testing.T) {
	slow := &blockingDispatcher{release: make(chan struct{})}
	t.Cleanup(func() { close(slow.release) })
	fx := newGateServiceFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		config.Dispatcher = slow
	})
	_ = fx
	client := dialSocketLine(t, fx.channels.ToolSocketPath())
	request := toolRequest()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	_ = client.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := client.conn.Write(append(body, '\n')); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = client.conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	line, err := client.reader.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read reply: %v", err)
	}
	var reply wire.ToolReply
	if err := json.Unmarshal(line, &reply); err != nil {
		t.Fatalf("unmarshal reply %q: %v", line, err)
	}
	if reply.OK() {
		t.Fatal("a timed-out call produced a result")
	}
}

// blockingDispatcher 是挂起不返回的分发器（超时路径测试用）。
type blockingDispatcher struct {
	release chan struct{}
}

func (b *blockingDispatcher) Dispatch(ctx context.Context, _ ResolvedTool, _ ToolCallRequest) (string, error) {
	select {
	case <-b.release:
		return "late", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
