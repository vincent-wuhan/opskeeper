// gate_service_test.go 是切片 B 的裁决通道单元测试：一条 unix socket、
// 一行 wire.GateRequest 进、一行 wire.GateVerdict 出；身份来自 Manager 在
// Launch 时钉住的 TaskScope，不来自请求自报的 SessionID（OQ-3）。
//
// 它与 broker_service_test.go 共用 gateServiceFixture：两条通道裁决的是
// 同一件事，fixture 必须只建一份。
package pigruntime

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/decorators"
	model "github.com/vincent-wuhan/opskeeper/core/manager/model/runtimemgmt"
	"github.com/vincent-wuhan/opskeeper/core/wire"
)

// socketLineClient 是一个真的 unix socket 客户端：连上服务端、发一行、
// 收一行。用真 socket 而不是 mock，是因为要测的是成帧、超时与断开——
// 这些只存在于两个进程之间。
type socketLineClient struct {
	conn   net.Conn
	reader *bufio.Reader
}

func dialSocketLine(t *testing.T, path string) *socketLineClient {
	t.Helper()
	conn, err := net.DialTimeout("unix", path, 5*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &socketLineClient{conn: conn, reader: bufio.NewReaderSize(conn, 64*1024)}
}

// send 发一行 JSON 请求并读回一行 JSON 回复。
func (c *socketLineClient) send(t *testing.T, payload any) []byte {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.conn.Write(append(body, '\n')); err != nil {
		t.Fatalf("write request: %v", err)
	}
	_ = c.conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	line, err := c.reader.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read reply: %v", err)
	}
	return line
}

// gateServiceFixture 是两条通道的公共装配：一份钉住的作用域、一个网关、
// 两条 socket。mutate 允许单个测试改坏网关的证据面（租户错位、恒拒限流
// 器、写不进的台账……）。
type gateServiceFixture struct {
	channels  *TaskChannels
	ledger    *fakeLedger
	auditSink *fakeAuditSink
	dispatch  ToolDispatcher
	scope     TaskScope
}

func newGateServiceFixture(t *testing.T, mutate func(*GatewayConfig, *TaskScope)) *gateServiceFixture {
	t.Helper()
	scope := channelScopeFixture()
	config := GatewayConfig{
		Snapshot:   scope.Snapshot,
		TenantID:   scope.Semantics.TenantID,
		Manifest:   scope.Manifest,
		Exposed:    scope.Exposed,
		Roles:      []RoleAllowlist{investigatorAllowlist()},
		ReadOnly:   true,
		Limiter:    decorators.NoopLimiter{},
		Ledger:     &fakeLedger{},
		AuditSink:  &fakeAuditSink{},
		Dispatcher: &fakeDispatcher{},
	}
	if mutate != nil {
		mutate(&config, &scope)
	}
	gateway, err := NewToolGateway(config)
	if err != nil {
		t.Fatalf("NewToolGateway() error = %v", err)
	}
	// 短超时：超时路径的测试不想等三十秒。
	channels, err := NewTaskChannels(scope, gateway, ChannelOptions{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("NewTaskChannels() error = %v", err)
	}
	t.Cleanup(func() { _ = channels.Close() })
	return &gateServiceFixture{
		channels:  channels,
		ledger:    config.Ledger.(*fakeLedger),
		auditSink: config.AuditSink.(*fakeAuditSink),
		dispatch:  config.Dispatcher,
		scope:     scope,
	}
}

// channelScopeFixture 构造一份能过 validate 的作用域：investigator 角色、
// 首切片清单、任务 task-gate-1。
func channelScopeFixture() TaskScope {
	release := validRelease()
	return TaskScope{
		TaskID: "task-gate-1",
		Semantics: RuntimeSemantics{
			TenantID:       "tenant-1",
			IncidentID:     "inc-1",
			Role:           "investigator",
			ConversationID: "conversation-1",
			TaskID:         "task-gate-1",
			ReadOnly:       true,
		},
		Snapshot: ExecutionSnapshot{
			RuntimeID:        "runtime-pig-1",
			Release:          release,
			CapabilityDigest: ComputeCapabilityDigest(release.Manifest),
			PinnedArtifact:   "/dev/null-not-a-real-artifact",
		},
		Manifest: release.Manifest,
		Exposed: []ExposedTool{{
			StableToolID:  "opskeeper.host.status",
			Name:          "Host Status",
			Class:         "read",
			ResourceScope: "host",
		}},
	}
}

// gateRequest 是一条合法的 host.status 调用。
func gateRequest() wire.GateRequest {
	return wire.GateRequest{
		SessionID: "session-of-the-pig-process",
		ToolName:  "pig.host.status",
	}
}

// askGate 连裁决通道发一条请求并解出回复。
func askGate(t *testing.T, fx *gateServiceFixture, request any) wire.GateVerdict {
	t.Helper()
	client := dialSocketLine(t, fx.channels.SocketPath())
	var verdict wire.GateVerdict
	if err := json.Unmarshal(client.send(t, request), &verdict); err != nil {
		t.Fatalf("unmarshal verdict: %v", err)
	}
	return verdict
}

// TestGateChannelAllowsAReadOnlyToolForThePinnedRole 是合法基线：防止
// 「全拒只是装配坏了」的假阳性。
func TestGateChannelAllowsAReadOnlyToolForThePinnedRole(t *testing.T) {
	fx := newGateServiceFixture(t, nil)
	verdict := askGate(t, fx, gateRequest())
	if verdict.Outcome != wire.GateAllow {
		t.Fatalf("outcome = %q, want allowed; reason=%q", verdict.Outcome, verdict.Reason)
	}
	if verdict.Reason != "" {
		// 裁决通道不搬运结果：允许就是允许，没有附带载荷。
		t.Fatalf("allowed verdict carries payload: %+v", verdict)
	}
}

// TestGateChannelIsOneJSONLinePerVerdict 钉住行协议：一行请求、一行回复，
// 连接复用，同一连接可以带多次询问。
func TestGateChannelIsOneJSONLinePerVerdict(t *testing.T) {
	fx := newGateServiceFixture(t, nil)
	client := dialSocketLine(t, fx.channels.SocketPath())
	for i := 0; i < 3; i++ {
		var verdict wire.GateVerdict
		if err := json.Unmarshal(client.send(t, gateRequest()), &verdict); err != nil {
			t.Fatalf("round %d: unmarshal verdict: %v", i, err)
		}
		if verdict.Outcome != wire.GateAllow {
			t.Fatalf("round %d outcome = %q, want allowed", i, verdict.Outcome)
		}
	}
}

// TestGateChannelRefusesUndeclaredTool 工具不在清单/暴露集：undeclared。
func TestGateChannelRefusesUndeclaredTool(t *testing.T) {
	fx := newGateServiceFixture(t, nil)
	request := gateRequest()
	request.ToolName = "pig.host.reboot"
	verdict := askGate(t, fx, request)
	if verdict.Outcome != wire.GateBlock {
		t.Fatalf("outcome = %q, want blocked", verdict.Outcome)
	}
	if !strings.Contains(verdict.Reason, "not part of this runtime's declared capabilities") {
		t.Fatalf("reason = %q, want the undeclared reason", verdict.Reason)
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 0 {
		t.Fatalf("dispatch called %d times, want 0", calls)
	}
	if len(fx.ledger.starts) != 1 || fx.ledger.starts[0].DenyReason != DenyReasonUndeclaredTool {
		t.Fatalf("ledger = %+v, want one denied row with undeclared_tool", fx.ledger.starts)
	}
}

// TestGateChannelRefusesRoleNotAllowed：角色放行表不认这次调用的工具。
// 作用域钉的是 investigator；把网关的准入表换成别的角色，闸就会拒。
func TestGateChannelRefusesRoleNotAllowed(t *testing.T) {
	fx := newGateServiceFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		config.Roles = []RoleAllowlist{{Role: "operator", Tools: []string{"opskeeper.host.status"}}}
	})
	verdict := askGate(t, fx, gateRequest())
	if verdict.Outcome != wire.GateBlock {
		t.Fatalf("outcome = %q, want blocked", verdict.Outcome)
	}
	if !strings.Contains(verdict.Reason, "not allowed to run this tool") {
		t.Fatalf("reason = %q, want the role reason", verdict.Reason)
	}
	if len(fx.ledger.starts) != 1 || fx.ledger.starts[0].DenyReason != DenyReasonRoleNotAllowed {
		t.Fatalf("ledger = %+v, want role_not_allowed", fx.ledger.starts)
	}
}

// TestGateChannelRefusesTenantMismatch：网关钉的租户与作用域的租户不是
// 同一家。生产装配里两者同源（都取自 Semantics.TenantID），这道闸因此是
// 防装配错的深防线——装配错了必须拒，不能放。
func TestGateChannelRefusesTenantMismatch(t *testing.T) {
	fx := newGateServiceFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		config.TenantID = "tenant-someone-else"
	})
	verdict := askGate(t, fx, gateRequest())
	if verdict.Outcome != wire.GateBlock {
		t.Fatalf("outcome = %q, want blocked", verdict.Outcome)
	}
	if !strings.Contains(verdict.Reason, "does not match the tenant") {
		t.Fatalf("reason = %q, want the tenant reason", verdict.Reason)
	}
	if len(fx.ledger.starts) != 1 || fx.ledger.starts[0].DenyReason != DenyReasonTenantMismatch {
		t.Fatalf("ledger = %+v, want tenant_mismatch", fx.ledger.starts)
	}
}

// TestGateChannelRefusesMutatingToolUnderReadOnlyRelease 只读硬闸。
// 清单里加一枚 write 工具、暴露集放它，角色也放行——ReadOnly=true 仍然拒。
func TestGateChannelRefusesMutatingToolUnderReadOnlyRelease(t *testing.T) {
	fx := newGateServiceFixture(t, func(config *GatewayConfig, scope *TaskScope) {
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
	request := gateRequest()
	request.ToolName = "pig.config.write"
	verdict := askGate(t, fx, request)
	if verdict.Outcome != wire.GateBlock {
		t.Fatalf("outcome = %q, want blocked", verdict.Outcome)
	}
	if !strings.Contains(verdict.Reason, "read-only release") {
		t.Fatalf("reason = %q, want the read-only reason", verdict.Reason)
	}
	if len(fx.ledger.starts) != 1 || fx.ledger.starts[0].DenyReason != DenyReasonReadOnlyHard {
		t.Fatalf("ledger = %+v, want read_only_hard_gate", fx.ledger.starts)
	}
}

// TestGateChannelRefusesRateLimitedCalls ⑦ 限流闸。
func TestGateChannelRefusesRateLimitedCalls(t *testing.T) {
	fx := newGateServiceFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		config.Limiter = denyLimiter{}
	})
	verdict := askGate(t, fx, gateRequest())
	if verdict.Outcome != wire.GateBlock {
		t.Fatalf("outcome = %q, want blocked", verdict.Outcome)
	}
	if !strings.Contains(verdict.Reason, "too many calls") {
		t.Fatalf("reason = %q, want the rate-limit reason", verdict.Reason)
	}
	if len(fx.ledger.starts) != 1 || fx.ledger.starts[0].DenyReason != DenyReasonRateLimited {
		t.Fatalf("ledger = %+v, want rate_limited", fx.ledger.starts)
	}
}

// TestGateChannelFailsClosedWhenTheLedgerIsUnwritable 台账写不进（B.3 的
// Manager 侧测试）：起始行写不进就没有分发——没有证据行的调用与静默放行
// 不可区分。
func TestGateChannelFailsClosedWhenTheLedgerIsUnwritable(t *testing.T) {
	fx := newGateServiceFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		ledger := &fakeLedger{failNext: true}
		config.Ledger = ledger
	})
	verdict := askGate(t, fx, gateRequest())
	if verdict.Outcome != wire.GateBlock {
		t.Fatalf("outcome = %q, want blocked", verdict.Outcome)
	}
	if !strings.Contains(verdict.Reason, "could not be recorded") {
		t.Fatalf("reason = %q, want the ledger reason", verdict.Reason)
	}
	if calls := dispatcherCalls(fx.dispatch); calls != 0 {
		t.Fatalf("dispatch called %d times, want 0", calls)
	}
	// 审计行仍然发了：两个证据面独立，审计是表写不进时的最后防线。
	if len(fx.auditSink.events) == 0 {
		t.Fatal("audit events empty; audit is the last line of evidence when the ledger is down")
	}
}

// TestGateChannelFailsClosedOnUnparseableLine 读不懂的一行是拒绝，不是
// 放行，也不是断开不答。
func TestGateChannelFailsClosedOnUnparseableLine(t *testing.T) {
	fx := newGateServiceFixture(t, nil)
	client := dialSocketLine(t, fx.channels.SocketPath())
	reply := client.send(t, "this is not json")
	var verdict wire.GateVerdict
	if err := json.Unmarshal(reply, &verdict); err != nil {
		t.Fatalf("unmarshal reply %q: %v", reply, err)
	}
	if verdict.Outcome != wire.GateBlock {
		t.Fatalf("outcome = %q, want blocked for an unparseable line", verdict.Outcome)
	}
}

// TestGateChannelFailsClosedOnToollessCall 没有名字的调用无法裁决。
func TestGateChannelFailsClosedOnToollessCall(t *testing.T) {
	fx := newGateServiceFixture(t, nil)
	verdict := askGate(t, fx, wire.GateRequest{SessionID: "s"})
	if verdict.Outcome != wire.GateBlock {
		t.Fatalf("outcome = %q, want blocked", verdict.Outcome)
	}
	if !strings.Contains(verdict.Reason, "no name") {
		t.Fatalf("reason = %q, want the no-name reason", verdict.Reason)
	}
}

// TestGateSocketLivesInAUserPrivateDirectory socket 权限：目录 0700、
// socket 0600。一条别的本地账号能连上的裁决 socket 是一条多出来的门。
func TestGateSocketLivesInAUserPrivateDirectory(t *testing.T) {
	fx := newGateServiceFixture(t, nil)
	for name, path := range map[string]string{
		"gate": fx.channels.SocketPath(),
		"tool": fx.channels.ToolSocketPath(),
	} {
		dirInfo, err := os.Stat(filepath.Dir(path))
		if err != nil {
			t.Fatalf("stat %s dir: %v", name, err)
		}
		if dirInfo.Mode().Perm() != 0o700 {
			t.Fatalf("%s socket dir mode = %v, want 0700", name, dirInfo.Mode().Perm())
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s socket: %v", name, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s socket mode = %v, want 0600", name, info.Mode().Perm())
		}
	}
}

// TestGateCloseRemovesTheSocketAndDirectory 进程结束时清理 socket 文件。
func TestGateCloseRemovesTheSocketAndDirectory(t *testing.T) {
	fx := newGateServiceFixture(t, nil)
	gatePath := fx.channels.SocketPath()
	toolPath := fx.channels.ToolSocketPath()
	dir := filepath.Dir(gatePath)
	if err := fx.channels.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	for _, path := range []string{gatePath, toolPath, dir} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s still exists after Close: %v", path, err)
		}
	}
	// 幂等：关两次是关停的事实，不是错误。
	if err := fx.channels.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
}

// TestGateChannelRefusesWhenTheGatewayIsMissing 网关没装配（NewToolGateway
// 的证据面缺失）时，两条通道根本起不来：fail closed 在构造期。
func TestGateChannelRefusesWhenTheGatewayIsMissing(t *testing.T) {
	scope := channelScopeFixture()
	if _, err := NewTaskChannels(scope, nil, ChannelOptions{}); !errors.Is(err, ErrGatewayClosed) {
		t.Fatalf("NewTaskChannels(nil gateway) error = %v, want ErrGatewayClosed", err)
	}
}

// TestGateChannelRejectsScopeWithoutIncidentScope 作用域缺事件作用域：
// 裁决没有输入就是没有裁决。
func TestGateChannelRejectsScopeWithoutIncidentScope(t *testing.T) {
	scope := channelScopeFixture()
	scope.Semantics.IncidentID = ""
	gateway, err := NewToolGateway(GatewayConfig{
		Snapshot:   scope.Snapshot,
		TenantID:   scope.Semantics.TenantID,
		Manifest:   scope.Manifest,
		Exposed:    scope.Exposed,
		Roles:      []RoleAllowlist{investigatorAllowlist()},
		ReadOnly:   true,
		Limiter:    decorators.NoopLimiter{},
		Ledger:     &fakeLedger{},
		AuditSink:  &fakeAuditSink{},
		Dispatcher: &fakeDispatcher{},
	})
	if err != nil {
		t.Fatalf("NewToolGateway() error = %v", err)
	}
	if _, err := NewTaskChannels(scope, gateway, ChannelOptions{}); !errors.Is(err, ErrGateScopeInvalid) {
		t.Fatalf("NewTaskChannels(incident-less scope) error = %v, want ErrGateScopeInvalid", err)
	}
}

// TestGateChannelRejectsScopeWhoseManifestDriftsFromTheSnapshot 清单与
// 快照不同源：裁决用的声明侧不是准入时钉的那份。
func TestGateChannelRejectsScopeWhoseManifestDriftsFromTheSnapshot(t *testing.T) {
	scope := channelScopeFixture()
	scope.Manifest.Tools = append(scope.Manifest.Tools, ManifestTool{
		RuntimeToolID: "pig.other.tool",
		StableToolID:  "opskeeper.other.tool",
		Name:          "Other",
		Class:         ToolClassReadOnly,
		ResourceScope: "host",
	})
	gateway, err := NewToolGateway(GatewayConfig{
		Snapshot:   scope.Snapshot,
		TenantID:   scope.Semantics.TenantID,
		Manifest:   scope.Manifest,
		Exposed:    scope.Exposed,
		Roles:      []RoleAllowlist{investigatorAllowlist()},
		ReadOnly:   true,
		Limiter:    decorators.NoopLimiter{},
		Ledger:     &fakeLedger{},
		AuditSink:  &fakeAuditSink{},
		Dispatcher: &fakeDispatcher{},
	})
	if err != nil {
		t.Fatalf("NewToolGateway() error = %v", err)
	}
	if _, err := NewTaskChannels(scope, gateway, ChannelOptions{}); !errors.Is(err, ErrGateScopeInvalid) {
		t.Fatalf("NewTaskChannels(drifted manifest) error = %v, want ErrGateScopeInvalid", err)
	}
}

// TestForgedSessionIDCannotSwitchIdentity 是 OQ-3 的专门测试：一个伪造的
// SessionID 不能让调用换一个身份。
//
// 两个通道上各试一次：请求带另一个任务的会话 id、另一个任务的 PIG_TASK_ID
// 形状、以及空串。裁决用的作用域是 socket 钉住的那份——连上这个 socket 的
// 进程不需要（也不允许）自报身份。
func TestForgedSessionIDCannotSwitchIdentity(t *testing.T) {
	fx := newGateServiceFixture(t, nil)
	// 另一个任务的身份：别的租户、别的事件、别的角色。若 SessionID 是
	// 身份的来源，这些请求就会以 task-2 的身份被裁决并放行（task-2 的
	// 角色是 operator，也放 host.status）。它们必须仍然以 task-1 的身份
	// 被裁决——也就是照常放行，且台账里落的还是 task-1 的租户与角色。
	for _, session := range []string{
		"session-of-task-2",
		"task-gate-2",
		"",
		"tenant-2/incident-2/operator/task-gate-2",
	} {
		request := gateRequest()
		request.SessionID = session
		verdict := askGate(t, fx, request)
		if verdict.Outcome != wire.GateAllow {
			t.Fatalf("session %q changed the verdict to %q (%s); the pinned scope, not the session, decides",
				session, verdict.Outcome, verdict.Reason)
		}
		row := fx.ledger.starts[len(fx.ledger.starts)-1]
		if row.TaskID != "task-gate-1" || row.TenantID != "tenant-1" || row.CallerRole != "investigator" {
			t.Fatalf("session %q moved the ledger row to %+v; identity comes from the pinned scope", session, row)
		}
	}
}

// TestForgedSessionIDCannotReachAnotherTasksTool OQ-3 的另一半：换身份
// 不只换名字，还想换能跑什么。网关钉 investigator 的准入表，请求自报
// operator 会话——工具必须仍按 investigator 裁决。
func TestForgedSessionIDCannotReachAnotherTasksTool(t *testing.T) {
	fx := newGateServiceFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		// 只放 operator，钉住的 investigator 因此被拒——若身份随 SessionID
		// 走，这个请求会自称 operator 会话而放行。
		config.Roles = []RoleAllowlist{{Role: "operator", Tools: []string{"opskeeper.host.status"}}}
	})
	request := gateRequest()
	request.SessionID = "session-of-the-operator-task"
	verdict := askGate(t, fx, request)
	if verdict.Outcome != wire.GateBlock {
		t.Fatalf("forged session reached the operator allowlist; identity must come from the pinned scope")
	}
	if len(fx.ledger.starts) != 1 || fx.ledger.starts[0].CallerRole != "investigator" {
		t.Fatalf("ledger = %+v, want the pinned investigator role recorded", fx.ledger.starts)
	}
}

// TestGateWritesDeniedRowsForEveryRefusedCall 拒绝留痕（B.2/B.3）：每次
// 拒绝都先落 denied 调用行与审计行，再回给 PiG。
func TestGateWritesDeniedRowsForEveryRefusedCall(t *testing.T) {
	fx := newGateServiceFixture(t, func(config *GatewayConfig, _ *TaskScope) {
		config.Limiter = denyLimiter{}
	})
	askGate(t, fx, gateRequest())
	if len(fx.ledger.starts) != 1 {
		t.Fatalf("ledger starts = %d, want 1", len(fx.ledger.starts))
	}
	row := fx.ledger.starts[0]
	if row.Decision != "blocked" || row.DenyReason != DenyReasonRateLimited {
		t.Fatalf("row = %+v, want blocked/%s", row, DenyReasonRateLimited)
	}
	if len(fx.auditSink.events) != 1 {
		t.Fatalf("audit events = %d, want 1", len(fx.auditSink.events))
	}
	if fx.auditSink.events[0].Status != audit.StatusDenied {
		t.Fatalf("audit status = %q, want denied", fx.auditSink.events[0].Status)
	}
}

// dispatcherCalls 数一个 fake 分发器被调了几次。真实实现没有这个观察面，
// 也就不会被这条路径问到。
func dispatcherCalls(dispatcher ToolDispatcher) int {
	switch typed := dispatcher.(type) {
	case *fakeDispatcher:
		return typed.calls
	case *fakeHostStatusDispatcher:
		return typed.calls
	case *blockingDispatcher:
		return 0
	default:
		return 0
	}
}

// ---- gate 通道放行的行：收尾为 admitted，而不是停在 dispatched ----
//
// 一次调用被裁决两次（gate + broker），各落一行。broker 通道的行由执行收尾；
// gate 通道只裁决、不执行，它放行时写下的起始行此前没有任何东西去收尾，
// 永远停在 status=dispatched——对一条「已放行」的裁决来说这是个半真半假的
// 描述：dispatched 的意思是「已分发、未收尾」，而 gate 通道根本没有分发任何东西。
// admitted 是这条防线的真实事实：它放行了，它的事做完了。

// TestAGateChannelAllowIsConcludedAsAdmitted: 放行的裁决行立刻收尾，
// 状态是 admitted，带收尾时刻。
func TestAGateChannelAllowIsConcludedAsAdmitted(t *testing.T) {
	fx := newBrokerFixture(t, nil)
	verdict := askGate(t, fx, gateRequest())
	if verdict.Outcome != wire.GateAllow {
		t.Fatalf("gate outcome = %q, want allowed", verdict.Outcome)
	}

	if len(fx.ledger.ends) != 1 {
		t.Fatalf("ledger ends = %d, want 1: the gate's allowed row must be concluded", len(fx.ledger.ends))
	}
	end := fx.ledger.ends[0]
	if end.Status != model.ToolCallStatusAdmitted {
		t.Errorf("gate row concluded as %q, want admitted", end.Status)
	}
	if end.EndedAt.IsZero() {
		t.Error("gate row's end has no timestamp")
	}
	if end.ID != "ledger-1" {
		t.Errorf("concluded row id = %q, want the gate channel's own start row (ledger-1)", end.ID)
	}
	// 放行的裁决行没有错误：它不是一次失败的执行。
	if end.ErrorMessage != "" {
		t.Errorf("gate row carries error %q; an allow is not a failure", end.ErrorMessage)
	}
}

// TestABrokerChannelRowIsStillConcludedByItsExecution: broker 通道的起始行
// 保持 dispatched 直到执行收尾它。只裁决的那条通道才用 admitted。
func TestABrokerChannelRowIsStillConcludedByItsExecution(t *testing.T) {
	fx := newBrokerFixture(t, nil)
	if verdict := askGate(t, fx, gateRequest()); verdict.Outcome != wire.GateAllow {
		t.Fatalf("gate outcome = %q, want allowed", verdict.Outcome)
	}
	if !askTool(t, fx, toolRequest()).OK() {
		t.Fatalf("broker error = %q, want a result", askTool(t, fx, toolRequest()).Error)
	}

	var statuses []string
	for _, end := range fx.ledger.ends {
		statuses = append(statuses, end.Status)
	}
	if len(statuses) != 2 {
		t.Fatalf("concluded rows = %v, want exactly two (gate: admitted, broker: success)", statuses)
	}
	if statuses[0] != model.ToolCallStatusAdmitted || statuses[1] != model.ToolCallStatusSuccess {
		t.Errorf("concluded statuses = %v, want [admitted success]", statuses)
	}
}

// TestADeniedGateRowIsNeverAdmitted: 被拒的裁决行是 blocked，带拒绝理由。
func TestADeniedGateRowIsNeverAdmitted(t *testing.T) {
	fx := newBrokerFixture(t, nil)
	request := gateRequest()
	request.ToolName = "pig.not.declared"
	verdict := askGate(t, fx, request)
	if verdict.Outcome == wire.GateAllow {
		t.Fatal("an undeclared tool was allowed")
	}
	for _, end := range fx.ledger.ends {
		if end.Status == model.ToolCallStatusAdmitted {
			t.Fatalf("a denied call's row was concluded as admitted: %+v", end)
		}
	}
	if len(fx.ledger.starts) != 1 {
		t.Fatalf("ledger starts = %d, want 1 (the denied row)", len(fx.ledger.starts))
	}
	if fx.ledger.starts[0].DenyReason != DenyReasonUndeclaredTool {
		t.Errorf("deny reason = %q, want undeclared_tool", fx.ledger.starts[0].DenyReason)
	}
}
