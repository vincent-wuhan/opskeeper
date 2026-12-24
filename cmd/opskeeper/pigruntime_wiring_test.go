package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	pigruntime "github.com/vincent-wuhan/opskeeper/core/manager/biz/pigruntime"
	pigruntimedata "github.com/vincent-wuhan/opskeeper/core/manager/data/pigruntime"
	runtimemgmtstore "github.com/vincent-wuhan/opskeeper/core/manager/data/runtimemgmt/store"
	runtimemgmtmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/runtimemgmt"
)

// fakePigAuditSink 是 audit.Sink 的内存 fake。装配根现在要求治理网关有
// 审计面（切片 B），所以装配测试必须给它一个。
type fakePigAuditSink struct {
	mu     sync.Mutex
	events []audit.Event
}

func (f *fakePigAuditSink) Emit(_ context.Context, ev audit.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, ev)
}

func (f *fakePigAuditSink) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

// newPigTestDB 建一个带 runtimemgmt 两张表的真实 sqlite 库——归一层的
// 落库断言要有真 gorm 行可比对，内存 fake 证明不了表形状。
func newPigTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "pig.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := runtimemgmtstore.Migrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// 事件流表（6.2）：sink 的每次 ApplyEvent 都先落流，装配的测试库里
	// 必须有它，否则第一条事件就报「no such table」而吞掉注册行。
	if err := pigruntimedata.MigrateRuntimeEventTable(db); err != nil {
		t.Fatalf("migrate pig events: %v", err)
	}
	return db
}

// fakePigGetStateResponse 是 fake 对就绪探针的应答，形状取 PiG v0.4.0
// 的 RPCSessionState（cmd/pig/rpc_types.go）。
const fakePigGetStateResponse = `{"id":"opskeeper-probe","type":"response","command":"get_state","success":true,"data":{"model":{"id":"fake","name":"fake","api":"faux","provider":"test-faux","input":["text"],"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0}},"thinkingLevel":"off","isStreaming":false,"isCompacting":false,"steeringMode":"all","followUpMode":"all","autoCompactionEnabled":true,"messageCount":0,"pendingMessageCount":0}}`

// writeFakePiGArtifact 写一个按 PiG `--mode rpc` 协议走的 fake-PiG 工件
// 并返回 (path, digest)。它读 stdin：对 get_state 应答就绪，读到 prompt
// 后回放一段构造的正常一轮（response(prompt) → agent_start → turn_start
// → assistant message_end(stop) → turn_end(stop) → agent_end → agent_settled）。
// terminalJSON 已不再使用——终态由驱动从 turn_end 合成，保留参数只为
// 少改调用点。
func writeFakePiGArtifact(t *testing.T, terminalJSON string) (string, string) {
	t.Helper()
	artifact := filepath.Join(t.TempDir(), "fake-pig-completion")
	// 回放前停 300ms：模拟真 PiG「进程活着但模型在想」的那段，让驱动的
	// 定时心跳有机会在终态之前落一条（配合 pigEnvMapWithHeartbeat 的短
	// 间隔）。
	script := "#!/bin/sh\n" +
		"while IFS= read -r line; do\n" +
		"  case \"$line\" in\n" +
		"    *'\"type\":\"get_state\"'*) printf '%s\\n' '" + fakePigGetStateResponse + "'\n;;\n" +
		"    *'\"type\":\"prompt\"'*) break\n;;\n" +
		"  esac\n" +
		"done\n" +
		"/bin/sleep 0.3\n" +
		"/bin/cat <<'EOF'\n" +
		strings.TrimRight(fakePigCompletionTurn, "\n") + "\n" +
		"EOF\n"
	if err := os.WriteFile(artifact, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake pig artifact: %v", err)
	}
	digest, err := pigruntime.HashArtifact(artifact)
	if err != nil {
		t.Fatalf("hash artifact: %v", err)
	}
	return artifact, digest
}

// fakePigCompletionTurn 是构造的正常一轮（不是录制；构造规则见
// core/manager/biz/pigruntime/testdata/pig-rpc/README.md），与
// turn-stop.jsonl 同形。
const fakePigCompletionTurn = `{"id":"opskeeper-prompt","type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}
{"type":"agent_start"}
{"type":"turn_start"}
{"type":"message_start","message":{"role":"assistant","content":[],"api":"faux","provider":"test-faux","model":"fake","usage":{"input":1,"output":0,"cacheRead":0,"cacheWrite":0,"totalTokens":1,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"timestamp":1797914305438}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}],"api":"faux","provider":"test-faux","model":"fake","usage":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":2,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"stopReason":"stop","timestamp":1797914306100}}
{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"done"}],"api":"faux","provider":"test-faux","model":"fake","usage":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":2,"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"stopReason":"stop","timestamp":1797914306100},"toolResults":[]}
{"type":"agent_end","messages":[],"willRetry":false}
{"type":"agent_settled"}`

func pigEnvMap(artifact, digest string) func(string) string {
	return pigEnvMapWithHeartbeat(artifact, digest, "")
}

// pigEnvMapWithHeartbeat 同 pigEnvMap，但可指定合成心跳间隔（毫秒）。
// fake-PiG 在毫秒内回放完整一轮，5 秒的默认间隔下终态会先于第一条
// 心跳到达；要让注册表的 ActiveTasks 像真 PiG 那样被心跳推进，测试得
// 把间隔缩到回放时长以下。
func pigEnvMapWithHeartbeat(artifact, digest, heartbeatIntervalMS string) func(string) string {
	return func(key string) string {
		switch key {
		case envPigRuntimeEnabled:
			return "true"
		case envPigRuntimePath:
			return artifact
		case envPigRuntimeDigest:
			return digest
		case envPigRuntimeID:
			return "pig:manager-1"
		case envPigHeartbeatIntervalMS:
			return heartbeatIntervalMS
		case envPigGateExtension:
			return pigExtensionSourceDir("opskeeper-gate")
		case envPigHostToolsExtension:
			return pigExtensionSourceDir("opskeeper-host-tools")
		default:
			return ""
		}
	}
}

// pigExtensionSourceDir 是 core/pig/extensions/<name> 相对本包的路径：装配
// 根在 cmd/opskeeper，测试从这里往上两层找仓库根。
func pigExtensionSourceDir(name string) string {
	return filepath.Join("..", "..", "core", "pig", "extensions", name)
}

// TestPigAssemblyRequiresBothExtensionSources 钉住切片 B 的装配契约：
// 两个扩展的源码目录都必须给，缺一个是启动错误——「只加载存在的那个」
// 会让治理悄悄缺席，比启动失败更危险。
func TestPigAssemblyRequiresBothExtensionSources(t *testing.T) {
	db := newPigTestDB(t)
	artifact, digest := writeFakePiGArtifact(t, "")
	base := pigEnvMap(artifact, digest)
	for name, drop := range map[string]func(func(string) string) func(string) string{
		"no gate courier": func(env func(string) string) func(string) string {
			return func(key string) string {
				if key == envPigGateExtension {
					return ""
				}
				return env(key)
			}
		},
		"no host tools": func(env func(string) string) func(string) string {
			return func(key string) string {
				if key == envPigHostToolsExtension {
					return ""
				}
				return env(key)
			}
		},
		"gate courier without go.mod": func(env func(string) string) func(string) string {
			return func(key string) string {
				if key == envPigGateExtension {
					return t.TempDir()
				}
				return env(key)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := buildPigRuntime(db, &fakePigAuditSink{}, drop(base)); err == nil {
				t.Fatal("an assembly with an incomplete extension set was accepted")
			}
		})
	}
}

// TestPigAssemblyLoadsExactlyTheTwoNamedExtensions 钉住启动参数：先
// `--no-extensions`（关掉一切环境发现），再 -e 恰好两个目录——没有第三个。
func TestPigAssemblyLoadsExactlyTheTwoNamedExtensions(t *testing.T) {
	db := newPigTestDB(t)
	artifact, digest := writeFakePiGArtifact(t, "")
	asm, err := buildPigRuntime(db, &fakePigAuditSink{}, pigEnvMap(artifact, digest))
	if err != nil {
		t.Fatalf("buildPigRuntime() error = %v", err)
	}
	t.Cleanup(func() { _ = asm.Close() })
	args := asm.LaunchArguments
	if len(args) != 5 || args[0] != "--no-extensions" {
		t.Fatalf("launch arguments = %q, want --no-extensions followed by two --extension pairs", args)
	}
	var names []string
	for i := 1; i < len(args); i += 2 {
		if args[i] != "--extension" {
			t.Fatalf("launch arguments = %q, want --extension pairs", args)
		}
		names = append(names, filepath.Base(args[i+1]))
	}
	if len(names) != 2 || names[0] != "opskeeper-gate" || names[1] != "opskeeper-host-tools" {
		t.Fatalf("loaded extensions = %q, want exactly opskeeper-gate and opskeeper-host-tools", names)
	}
}

// TestPigAssemblyDisabledByDefault 钉住默认零行为：不设任何环境变量时
// 装配返回 (nil, nil)，注册表无行。
func TestPigAssemblyDisabledByDefault(t *testing.T) {
	db := newPigTestDB(t)
	asm, err := buildPigRuntime(db, &fakePigAuditSink{}, func(string) string { return "" })
	if err != nil {
		t.Fatalf("buildPigRuntime() error = %v", err)
	}
	if asm != nil {
		t.Fatalf("default build = %+v, want nil", asm)
	}
	var count int64
	db.Model(&runtimemgmtmodel.RuntimeRecord{}).Count(&count)
	if count != 0 {
		t.Fatalf("default assembly wrote %d runtime rows", count)
	}
}

// TestPigAssemblyRejectsIncompleteConfig 钉住启用但三元组缺失即启动错误。
func TestPigAssemblyRejectsIncompleteConfig(t *testing.T) {
	db := newPigTestDB(t)
	if _, err := buildPigRuntime(db, &fakePigAuditSink{}, pigEnvMap("", strings.Repeat("a", 64))); err == nil {
		t.Fatal("incomplete env was accepted")
	}
}

// TestPigAssemblyRejectsDigestDrift 钉住摘要漂移 fail closed。
func TestPigAssemblyRejectsDigestDrift(t *testing.T) {
	db := newPigTestDB(t)
	artifact, _ := writeFakePiGArtifact(t, "")
	if _, err := buildPigRuntime(db, &fakePigAuditSink{}, pigEnvMap(artifact, strings.Repeat("b", 64))); err == nil {
		t.Fatal("digest drift was accepted")
	}
}

// TestPigLifecycleNormalizationEndToEnd 是 issue 2.2 的核心集成断言：
// 起真 fake-PiG 进程走完整 Launch → 事件流 → ConsumePigEvents，验证
// RuntimeRecord 与 TaskResult 双双落库。
func TestPigLifecycleNormalizationEndToEnd(t *testing.T) {
	db := newPigTestDB(t)
	artifact, digest := writeFakePiGArtifact(t, "")
	asm, err := buildPigRuntime(db, &fakePigAuditSink{}, pigEnvMapWithHeartbeat(artifact, digest, "100"))
	if err != nil {
		t.Fatalf("buildPigRuntime() error = %v", err)
	}
	t.Cleanup(func() { _ = asm.Close() })

	descriptor := asm.Driver.Descriptor()
	request := pigruntime.LaunchRequest{
		Semantics: pigruntime.FromChatRuntimeSemantics(
			"tenant-1", "incident-1", "investigator", "conversation-1", "pig-task-1", true,
		),
		Execution: pigruntime.ExecutionSnapshot{
			RuntimeID:        descriptor.RuntimeID,
			Release:          validPigReleaseForAssembly(digest),
			CapabilityDigest: descriptor.CapabilityDigest,
			PinnedArtifact:   artifact,
		},
		Deadline:        time.Now().Add(30 * time.Second),
		MaxEvents:       16,
		AllowedTools:    []string{"opskeeper.host.status"},
		HeartbeatWindow: time.Second,
		Prompt:          "summarise the incident",
	}
	events, err := asm.Driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}

	done := make(chan struct{})
	go func() {
		asm.ConsumePigEvents(context.Background(), events, slog.Default())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("event consumption did not finish")
	}

	// RuntimeRecord：注册行由 registered 事件建立，heartbeat 事件把
	// ActiveTasks 推到 1，identity 全部来自 descriptor 而非子进程。
	var rec runtimemgmtmodel.RuntimeRecord
	if err := db.Where("runtime_id = ?", "pig:manager-1").First(&rec).Error; err != nil {
		t.Fatalf("runtime record missing: %v", err)
	}
	if rec.Kind != runtimemgmtmodel.RuntimeKindPiG {
		t.Fatalf("record kind = %q, want pig", rec.Kind)
	}
	if rec.ArtifactDigest != digest {
		t.Fatalf("record artifact digest = %q, want pinned %q", rec.ArtifactDigest, digest)
	}
	if rec.ActiveTasks != 1 {
		t.Fatalf("record ActiveTasks = %d, want 1 (from heartbeat health)", rec.ActiveTasks)
	}
	if rec.LastHeartbeatAt == nil {
		t.Fatal("record has no heartbeat timestamp")
	}
	if got := rec.EvaluateHealth(time.Now().UTC()); got != runtimemgmtmodel.RuntimeHealthOnline {
		t.Fatalf("EvaluateHealth = %q, want online", got)
	}

	// TaskResult：completed 终态落库，SanitizerStatus=applied。
	var result runtimemgmtmodel.TaskResult
	if err := db.Where("task_id = ?", "pig-task-1").First(&result).Error; err != nil {
		t.Fatalf("task result missing: %v", err)
	}
	if result.Status != runtimemgmtmodel.TaskStateSucceeded {
		t.Fatalf("result status = %q, want succeeded", result.Status)
	}
	if result.SanitizerStatus != runtimemgmtmodel.SanitizerStatusApplied {
		t.Fatalf("result sanitizer status = %q, want applied", result.SanitizerStatus)
	}
	if result.TenantID != "tenant-1" || result.CompletedBy != "pig:manager-1" {
		t.Fatalf("result identity = %+v", result)
	}
	// PiG 的 RPC 协议里没有「结果工件引用」这回事；OutputRef 要等切片
	// B/C 把助手回复落到工件存储才有来源。驱动合成的终态必须不带它，
	// 而不是编一个。
	if result.OutputRef != "" {
		t.Fatalf("result output ref = %q, want empty (no artifact source yet)", result.OutputRef)
	}
}

// TestPigLifecycleDriverTerminalIsAlwaysSanitized 钉住切片 A 之后的
// 事实：终态由驱动从 turn_end 合成，Sanitized 恒为 true（PiG 的 RPC 输出
// 里没有「脱敏流水线跳过」的信号，驱动也不会替它编一个）。skipped /
// 拒绝两条分支只剩 lifecycle_sink_test.go 的进程内覆盖——经真进程无法
// 再驱动它们，这正是应有的状态：子进程不能决定自己的脱敏裁决。
func TestPigLifecycleDriverTerminalIsAlwaysSanitized(t *testing.T) {
	db := newPigTestDB(t)
	artifact, digest := writeFakePiGArtifact(t, "")
	asm, err := buildPigRuntime(db, &fakePigAuditSink{}, pigEnvMap(artifact, digest))
	if err != nil {
		t.Fatalf("buildPigRuntime() error = %v", err)
	}
	t.Cleanup(func() { _ = asm.Close() })

	descriptor := asm.Driver.Descriptor()
	request := pigruntime.LaunchRequest{
		Semantics: pigruntime.FromChatRuntimeSemantics(
			"tenant-1", "incident-1", "investigator", "conversation-1", "pig-task-2", true,
		),
		Execution: pigruntime.ExecutionSnapshot{
			RuntimeID:        descriptor.RuntimeID,
			Release:          validPigReleaseForAssembly(digest),
			CapabilityDigest: descriptor.CapabilityDigest,
			PinnedArtifact:   artifact,
		},
		Deadline:        time.Now().Add(30 * time.Second),
		MaxEvents:       16,
		AllowedTools:    []string{"opskeeper.host.status"},
		HeartbeatWindow: time.Second,
		Prompt:          "summarise the incident",
	}
	events, err := asm.Driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	done := make(chan struct{})
	go func() {
		asm.ConsumePigEvents(context.Background(), events, slog.Default())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("event consumption did not finish")
	}

	var result runtimemgmtmodel.TaskResult
	if err := db.Where("task_id = ?", "pig-task-2").First(&result).Error; err != nil {
		t.Fatalf("task result missing: %v", err)
	}
	if result.SanitizerStatus != runtimemgmtmodel.SanitizerStatusApplied {
		t.Fatalf("sanitizer status = %q, want applied (driver never skips)", result.SanitizerStatus)
	}
}

// TestPigCapabilityAdmissionEndToEnd 是 issue 2.3 的集成断言在切片 A 之后
// 的形态。PiG 的 RPC 协议不发能力观察，registered 由驱动在探针响应上
// 合成且不带 Capabilities——所以经进程的 observed 侧恒为空，对账只能
// 由 Manager 侧事实（清单 ∩ 放行）决定暴露集，且干净观察不降级健康。
// 「未声明工具」那类 drift 的进程内覆盖在 lifecycle_sink_test.go /
// admission_sink_test.go；经真进程不可能再观察到它，这正是应有的状态。
func TestPigCapabilityAdmissionEndToEnd(t *testing.T) {
	db := newPigTestDB(t)
	artifact, digest := writeFakePiGArtifactWithCapabilities(t, "", "")
	asm, err := buildPigRuntime(db, &fakePigAuditSink{}, pigEnvMap(artifact, digest))
	if err != nil {
		t.Fatalf("buildPigRuntime() error = %v", err)
	}
	t.Cleanup(func() { _ = asm.Close() })

	descriptor := asm.Driver.Descriptor()
	request := pigruntime.LaunchRequest{
		Semantics: pigruntime.FromChatRuntimeSemantics(
			"tenant-1", "incident-1", "investigator", "conversation-1", "pig-task-3", true,
		),
		Execution: pigruntime.ExecutionSnapshot{
			RuntimeID:        descriptor.RuntimeID,
			Release:          validPigReleaseForAssembly(digest),
			CapabilityDigest: descriptor.CapabilityDigest,
			PinnedArtifact:   artifact,
		},
		Deadline:        time.Now().Add(30 * time.Second),
		MaxEvents:       16,
		AllowedTools:    []string{"opskeeper.host.status"},
		HeartbeatWindow: time.Second,
		Prompt:          "summarise the incident",
	}
	events, err := asm.Driver.Launch(t.Context(), request)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	done := make(chan struct{})
	go func() {
		asm.ConsumePigEvents(context.Background(), events, slog.Default())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("event consumption did not finish")
	}

	var rec runtimemgmtmodel.RuntimeRecord
	if err := db.Where("runtime_id = ?", "pig:manager-1").First(&rec).Error; err != nil {
		t.Fatalf("runtime record missing: %v", err)
	}
	// 没有观察到达 → 对账不运行 → 暴露集不写。这是切片 A 之后经真进程
	// 的精确状态；暴露集何时由 Manager 侧事实（清单 ∩ 放行）直接写入，
	// 是切片 B 接网关时要定的事，不在这个测试里假装已经发生。
	if rec.CapabilitiesJSON != "" {
		t.Fatalf("CapabilitiesJSON = %q, want empty (no observation ever arrives from PiG)", rec.CapabilitiesJSON)
	}
	if rec.Health != runtimemgmtmodel.RuntimeHealthOnline || rec.HealthReason != "" {
		t.Fatalf("health = %q reason = %q, want online", rec.Health, rec.HealthReason)
	}
}

// writeFakePiGArtifactWithCapabilities 与 writeFakePiGArtifact 同款。
//
// 切片 A 之后 registered 由驱动在 get_state 探针响应上合成，不再携带
// 子进程自报的 Capabilities——PiG 的 RPC 协议里没有能力观察，身份以
// Manager 的记录为准。所以 capabilitiesJSON 参数不再进入 fake：对账的
// observed 侧在这条路径上恒为空，测试断言随之改为「暴露集 = 清单 ∩ 放行」
// 且不因进程输出而漂移。
func writeFakePiGArtifactWithCapabilities(t *testing.T, terminalJSON, capabilitiesJSON string) (string, string) {
	t.Helper()
	return writeFakePiGArtifact(t, terminalJSON)
}

// validPigReleaseForAssembly 构造一个能过 ExecutionSnapshot.Validate 的
// 发布记录：清单与装配根 pigFirstSliceManifest 同字节（Launch 校验
// snapshot.CapabilityDigest == ComputeCapabilityDigest(manifest)，且
// descriptor 与 snapshot 的能力摘要必须一致）。
func validPigReleaseForAssembly(digest string) pigruntime.ReleaseRecord {
	return pigruntime.ReleaseRecord{
		Source:         "https://packages.example/pig/1.2.3",
		Version:        "1.2.3",
		ArtifactDigest: digest,
		Compatibility:  pigruntime.CompatibilityResult{ManagerVersion: "v2026.11", ProtocolVersion: "1", Passed: true},
		Manifest:       pigFirstSliceManifest(),
		Verification:   pigruntime.VerificationState{Verified: true, ReviewedBy: "sre"},
		Sandbox: pigruntime.SandboxProfile{
			NoAmbientDiscovery:  true,
			NoProviderOverride:  true,
			NoHostWrite:         true,
			NoDirectCredential:  true,
			ReadOnly:            true,
			AllowedNetworkHosts: []string{"localhost"},
		},
	}
}
