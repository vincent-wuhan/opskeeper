// pigruntime_wiring.go — PiG ProcessDriver 的首个生产装配
// （pig-runtime-adapter 任务 2.2）。
//
// 装配条件刻意双闸：OPSKEEPER_PIG_RUNTIME_ENABLED=true 且工件钉住
// （路径 + SHA-256 摘要 + RuntimeID 三件齐备）才构造驱动与归一层；默认
// （零环境变量）assemblePigRuntime 返回 (nil, nil) 零行为——不建进程、
// 不写注册表、不挂任何路由。摘要不匹配是启动错误（fail closed），与
// NewProcessDriver 的工件漂移校验同一立场。
//
// 归一层经 RuntimeMgmtStore 端口进程内直写（决策理由见
// biz/pigruntime/lifecycle_sink.go 头注与 change 注记）：PiG 是 Manager
// 子进程，HTTP 自注册留给真远端 runtime。
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"gorm.io/gorm"

	"github.com/vincent-wuhan/opskeeper/core/base/pkg/audit"
	"github.com/vincent-wuhan/opskeeper/core/manager/biz/aiops/tools/decorators"
	pigruntime "github.com/vincent-wuhan/opskeeper/core/manager/biz/pigruntime"
	pigruntimedata "github.com/vincent-wuhan/opskeeper/core/manager/data/pigruntime"
	runtimemgmtmodel "github.com/vincent-wuhan/opskeeper/core/manager/model/runtimemgmt"
)

// 启用 PiG 运行时装配的环境变量名。
const (
	envPigRuntimeEnabled = "OPSKEEPER_PIG_RUNTIME_ENABLED"
	envPigRuntimePath    = "OPSKEEPER_PIG_RUNTIME_ARTIFACT"
	envPigRuntimeDigest  = "OPSKEEPER_PIG_RUNTIME_ARTIFACT_DIGEST"
	envPigRuntimeID      = "OPSKEEPER_PIG_RUNTIME_ID"
	// envPigHeartbeatIntervalMS 覆盖驱动合成心跳的间隔（毫秒）。真 PiG
	// 不发心跳，注册表的心跳时戳全靠驱动合成；默认取包内
	// DefaultHeartbeatIntervalMS（5000），只在需要更快看到健康推进的
	// 环境（测试、低延迟健康探针）才需要设。非数字或负数是装配错误。
	envPigHeartbeatIntervalMS = "OPSKEEPER_PIG_HEARTBEAT_INTERVAL_MS"
	// envPigGateExtension / envPigHostToolsExtension 是 PiG 以 `-e` 显式
	// 加载的两个扩展的**源码目录**（切片 B）。PiG 对 Go 扩展是从源码
	// 构建的（builder.go：目录里有 go.mod 就 `go build`，产物缓存在
	// PIG_HOME 下），所以这里给的是目录，不是二进制；仓库里没有、也
	// 不该有构建产物。
	//
	// 两个都必须给，缺一个就是装配错误：没有 opskeeper-gate，「能不能
	// 跑」的检查在子进程里就不存在；没有 opskeeper-host-tools，模型看
	// 不到 pig.host.status，调用无从发起。「只加载存在的那个」不是选项
	// ——那是一个自认启用了治理却缺一半的部署。
	envPigGateExtension      = "OPSKEEPER_PIG_GATE_EXTENSION"
	envPigHostToolsExtension = "OPSKEEPER_PIG_HOST_TOOLS_EXTENSION"
)

// PigRuntimeAssembly 是一次成功装配的句柄。nil 字段全部合法；Close 幂等。
type PigRuntimeAssembly struct {
	Driver *pigruntime.ProcessDriver
	Sink   *pigruntime.LifecycleSink
	// Gate 是裁决服务的接缝（切片 B）。它挂在驱动上：驱动在每次 Launch
	// 时为这次执行开一个只属于它的 socket，并把路径写进子进程环境。
	Gate pigruntime.TaskGateProvider
	// LaunchArguments 是驱动启动 PiG 时的额外参数（不含 `--mode rpc`）：
	// 切片 B 起是 `--no-extensions` 加两个 `-e <dir>`。放在句柄上是为了
	// 装配测试能断言「加载的恰好是这两个、没有环境发现」。
	LaunchArguments []string
}

// Close 收拢驱动终态；装配未启用时是 no-op。
func (a *PigRuntimeAssembly) Close() error {
	if a == nil || a.Driver == nil {
		return nil
	}
	return a.Driver.Close()
}

var (
	pigAsmOnce sync.Once
	pigAsm     *PigRuntimeAssembly
	pigAsmErr  error
)

// assemblePigRuntime 按环境变量装配 PiG 驱动与生命周期归一层。默认关闭
// 返回 (nil, nil)；显式启用但工件缺失/漂移返回错误（启动失败，不降级
// 静默——一个自认启用了 PiG 却悄悄没有它的部署比启动失败更危险）。
// sync.Once 保证 main 路径只装配一次；测试直接调 buildPigRuntime。
//
// auditSink 是治理网关的审计链端口（切片 B）：它必须在装配时就位，所以
// main 路径把 PiG 装配放在审计用例之后。
func assemblePigRuntime(db *gorm.DB, auditSink audit.Sink) (*PigRuntimeAssembly, error) {
	pigAsmOnce.Do(func() {
		pigAsm, pigAsmErr = buildPigRuntime(db, auditSink, environ())
	})
	return pigAsm, pigAsmErr
}

// environ 抽出环境读取，测试注入 fake。
func environ() func(string) string { return os.Getenv }

// buildPigRuntime 是无状态装配体：从 env 读启用开关与工件三元组并构造
// 驱动 + 归一层 + 裁决服务接缝。默认关闭返回 (nil, nil)。
func buildPigRuntime(db *gorm.DB, auditSink audit.Sink, env func(string) string) (*PigRuntimeAssembly, error) {
	if strings.TrimSpace(env(envPigRuntimeEnabled)) != "true" {
		return nil, nil
	}
	artifact := strings.TrimSpace(env(envPigRuntimePath))
	digest := strings.TrimSpace(env(envPigRuntimeDigest))
	runtimeID := strings.TrimSpace(env(envPigRuntimeID))
	if artifact == "" || !pigruntime.IsDigest(digest) || runtimeID == "" {
		return nil, fmt.Errorf("pig runtime enabled but %s / %s / %s are incomplete",
			envPigRuntimePath, envPigRuntimeDigest, envPigRuntimeID)
	}
	heartbeatInterval := 0
	if raw := strings.TrimSpace(env(envPigHeartbeatIntervalMS)); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			return nil, fmt.Errorf("pig runtime: %s must be a non-negative integer, got %q",
				envPigHeartbeatIntervalMS, raw)
		}
		heartbeatInterval = parsed
	}
	// 治理网关的证据面（切片 B）。审计链是硬要求：没有审计面的网关与
	// 静默放行不可区分，所以装配期就拒绝，而不是等到第一次工具调用。
	if auditSink == nil {
		return nil, errors.New("pig runtime enabled but no audit sink is wired for the tool gateway")
	}
	manifest := pigFirstSliceManifest()
	roles := []pigruntime.RoleAllowlist{{
		Role:  "investigator",
		Tools: []string{"opskeeper.host.status"},
	}}
	// 裁决服务接缝（切片 B）：网关的证据面（台账、审计、限流、清单、角色
	// 准入表、工具实现）只有装配根知道，驱动只知道「这次执行是谁、钉死
	// 了什么」，两者在这里相遇。
	dispatcher, err := pigruntime.NewHostStatusDispatcher(&pigRuntimeStoreAdapter{db: db}, runtimeID)
	if err != nil {
		return nil, fmt.Errorf("pig tool dispatcher: %w", err)
	}
	gate := &pigGateProvider{
		manifest:   manifest,
		roles:      roles,
		ledger:     pigruntimedata.NewBizToolCallLedger(db),
		auditSink:  auditSink,
		limiter:    decorators.NewTokenBucketLimiter(decorators.DefaultRateLimit),
		dispatcher: dispatcher,
	}
	launchArguments, err := pigExtensionLaunchArguments(env)
	if err != nil {
		return nil, err
	}
	config := pigruntime.Config{
		Enabled:             true,
		Mode:                pigruntime.ModeExecutable,
		PinnedArtifact:      artifact,
		ArtifactDigest:      digest,
		HeartbeatWindow:     30,
		LaunchTimeoutMS:     30_000,
		HeartbeatIntervalMS: heartbeatInterval,
		GateProvider:        gate,
		// 启动参数（切片 B）：`--no-extensions` 关掉一切环境发现
		// （~/.pig/agent/extensions、<cwd>/.pig/extensions、settings），
		// 只保留 -e 显式点名的两个——与沙箱的 NoAmbientDiscovery 同一
		// 立场：一个掉进 agent 目录的文件不能变成模型可调的工具。
		LaunchArguments: append([]string{"--no-extensions"}, launchArguments...),
	}
	// 首切片身份策略：工件摘要即发布身份——版本取摘要前 12 位；能力
	// 摘要取首切片固定只读清单（pig.host.status → opskeeper.host.status）
	// 的 ComputeCapabilityDigest，与 Launch 侧 ExecutionSnapshot 的清单
	// 校验同源。2.3 起清单同时是对账的 declared 侧，经
	// NewLifecycleSinkWithAdmission 进入归一层；4.x 发布工件自带 manifest
	// 替换本函数。
	descriptor := pigruntime.RuntimeDescriptor{
		RuntimeID:        runtimeID,
		Kind:             pigruntime.RuntimeKindPiG,
		Version:          digest[:12],
		ReleaseDigest:    digest,
		CapabilityDigest: pigruntime.ComputeCapabilityDigest(manifest),
		MaxConcurrency:   2,
		SandboxProfile: pigruntime.SandboxProfile{
			NoAmbientDiscovery:  true,
			NoProviderOverride:  true,
			NoHostWrite:         true,
			NoDirectCredential:  true,
			ReadOnly:            true,
			AllowedNetworkHosts: []string{"localhost"},
		},
	}
	driver, err := pigruntime.NewProcessDriver(config, descriptor)
	if err != nil {
		return nil, fmt.Errorf("pig process driver: %w", err)
	}
	// 对账配置（2.3）：declared 侧 = 首切片钉死清单；allowlisted 侧 =
	// investigator 角色放行同一稳定身份（首切片单角色单工具，准入表
	// 与清单同源是刻意的：3.x 网关引入真正的多角色策略时两者分叉）。
	// 观察侧不配置——它来自 PiG 注册/心跳事件自带的 Capabilities。
	sink, err := pigruntime.NewLifecycleSinkWithAdmission(
		&pigRuntimeStoreAdapter{db: db}, descriptor, pigruntime.AdmissionConfig{
			Manifest: manifest,
			Roles:    roles,
		})
	if err != nil {
		_ = driver.Close()
		return nil, fmt.Errorf("pig lifecycle sink: %w", err)
	}
	// 事件流（6.2）：每条归一事件先落 runtimemgmt_pig_events 再写派生行。
	// run 是 Launch 的执行标识（驱动重启后 Sequence 从头计，run 区分两次
	// 执行的同序号事件）——取自 Launch 的任务身份，装配处能拿到的是
	// descriptor + task 上下文，此处用 runtimeID+任务侧的消费端补齐。
	sink = sink.WithEventStream(&pigRuntimeEventAppend{db: db}, descriptor.RuntimeID)
	return &PigRuntimeAssembly{Driver: driver, Sink: sink, Gate: gate, LaunchArguments: config.LaunchArguments}, nil
}

// pigExtensionLaunchArguments 把两个扩展目录拼成 PiG 的 `-e <dir>` 参数。
//
// 目录得真的存在且带 go.mod：PiG 对不存在的 -e 路径是「报一个缺失、其余
// 照常加载」（configured_resources.go 的 missing 列表），也就是说一个写错
// 的路径不会让 PiG 启动失败，只会让治理悄悄缺席。装配期检查目录是为了把
// 这个错误从「运行时静默」提前到「启动失败」。
func pigExtensionLaunchArguments(env func(string) string) ([]string, error) {
	var args []string
	for _, item := range []struct{ env, what string }{
		{envPigGateExtension, "gate courier"},
		{envPigHostToolsExtension, "host tools"},
	} {
		dir := strings.TrimSpace(env(item.env))
		if dir == "" {
			return nil, fmt.Errorf("pig runtime enabled but %s (%s extension source) is unset", item.env, item.what)
		}
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
			return nil, fmt.Errorf("pig runtime: %s must point at the %s extension's source directory (with go.mod): %w",
				item.env, item.what, err)
		}
		args = append(args, "--extension", dir)
	}
	return args, nil
}

// pigGateProvider 是 Manager 侧裁决服务的装配根实现（切片 B.1/B.2）。
//
// 它握着网关的全部证据面依赖——台账、审计、限流、清单、角色准入表、工具
// 实现——因为这些住在别的域里，只有装配根同时看得见它们。
type pigGateProvider struct {
	manifest   pigruntime.CapabilityManifest
	roles      []pigruntime.RoleAllowlist
	ledger     pigruntime.ToolCallLedger
	auditSink  audit.Sink
	limiter    decorators.Limiter
	dispatcher pigruntime.ToolDispatcher
}

// OpenTaskGate 为一次执行开一个只属于它的裁决服务。
//
// 身份来自 LaunchRequest.Semantics——那是驱动在 Launch 时钉下的东西，
// 不是子进程自报的。暴露集在这里按角色对账出来（清单 ∩ 角色准入表），
// 因为对账需要发布清单与准入表，而它们是 Manager 侧的事实。
func (p *pigGateProvider) OpenTaskGate(
	_ context.Context,
	request pigruntime.LaunchRequest,
) (pigruntime.TaskGate, error) {
	exposed, err := p.exposedFor(request.Semantics.Role)
	if err != nil {
		return nil, err
	}
	scope := pigruntime.TaskScope{
		TaskID:    request.Semantics.TaskID,
		Semantics: request.Semantics,
		Snapshot:  request.Execution,
		Manifest:  p.manifest,
		Exposed:   exposed,
	}
	gateway, err := pigruntime.NewToolGateway(pigruntime.GatewayConfig{
		Snapshot: request.Execution,
		// 租户来自任务钉住的作用域。RuntimeRecord 没有租户维度（runtime
		// 是平台级资产），任务才是租户内的工作——所以这次执行的租户事实
		// 在语义里，不在注册行里。
		TenantID:   request.Semantics.TenantID,
		Manifest:   p.manifest,
		Exposed:    exposed,
		Roles:      p.roles,
		ReadOnly:   request.Execution.Release.Sandbox.ReadOnly,
		Limiter:    p.limiter,
		Ledger:     p.ledger,
		AuditSink:  p.auditSink,
		Dispatcher: p.dispatcher,
	})
	if err != nil {
		return nil, err
	}
	// 两条通道（gate + broker）在同一个私有目录里，共用这一个网关：
	// 一次调用会被裁决两次，两次都过同一个网关的七道闸、落同一张台账。
	return pigruntime.NewTaskChannels(scope, gateway, pigruntime.ChannelOptions{})
}

// exposedFor 按角色算出此刻的暴露集。
//
// 角色不在准入表里 → 暴露集为空 → 这个角色的任何调用都是 undeclared。
// 观察侧不参与：真 PiG 不发能力观察（切片 A 的既定事实），暴露集只能
// 来自 Manager 自己的清单与准入表。
func (p *pigGateProvider) exposedFor(role string) ([]pigruntime.ExposedTool, error) {
	var allowlist pigruntime.RoleAllowlist
	found := false
	for _, entry := range p.roles {
		if entry.Role == role {
			allowlist = entry
			found = true
			break
		}
	}
	if !found {
		return nil, nil
	}
	result, err := pigruntime.ReconcileCapabilities(
		p.manifest, nil, allowlist, pigruntime.AdmissionPolicy{})
	if err != nil {
		return nil, err
	}
	return result.Exposed, nil
}

// ConsumePigEvents 把一次 Launch 的事件流归一到注册表与任务终态。
// 放在装配根而非 biz：消费循环属于「谁启动谁消费」的装配职责，biz 侧
// 保持零 goroutine（与 LifecycleSink 头注同一取舍）。单条事件失败只记
// 日志不中断——归一层对单条事件已 fail closed，消费循环挂掉会让注册表
// 失去全部后续观察，比跳过一条坏事件更糟。
func (a *PigRuntimeAssembly) ConsumePigEvents(
	ctx context.Context,
	events <-chan pigruntime.LifecycleEvent,
	log interface{ Warn(msg string, args ...any) },
) {
	if a == nil || a.Sink == nil || events == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-events:
			if !ok {
				return
			}
			if _, err := a.Sink.ApplyEvent(event); err != nil {
				log.Warn("pig lifecycle event rejected",
					"err", err.Error(),
					"runtime_id", event.RuntimeID,
					"task_id", event.TaskID,
					"type", string(event.Type))
			}
		}
	}
}

// pigRuntimeEventAppend 把 gorm.DB 适配成 pigruntime.EventAppend（6.2）。
// 一行一个 thin 包装：AppendEvent 的幂等/冲突语义都在
// pigruntimedata.RuntimeEventStore 里，这里只把 store 挂成 sink 可见的
// 窄接口——biz 侧不 import data（域规则），适配在装配根。
type pigRuntimeEventAppend struct {
	db *gorm.DB
}

func (a *pigRuntimeEventAppend) AppendEvent(event pigruntime.LifecycleEvent, run string) (int64, error) {
	return pigruntimedata.NewRuntimeEventStore(a.db).Append(context.Background(), event, run)
}

// pigRuntimeStoreAdapter 把 gorm.DB 适配成 pigruntime.RuntimeMgmtStore。
// 与 runtimeStoreAdapter 同一张 runtimemgmt_runtimes 表；终态写
// runtimemgmt_task_results（表随 §2.1 任务模型迁移落地），同
// (task_id, attempt_number) 重放不产生第二行——Save 语义主键幂等。
type pigRuntimeStoreAdapter struct {
	db *gorm.DB
}

func (a *pigRuntimeStoreAdapter) GetRuntime(runtimeID string) (runtimemgmtmodel.RuntimeRecord, error) {
	var rec runtimemgmtmodel.RuntimeRecord
	if err := a.db.Where("runtime_id = ?", runtimeID).First(&rec).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return runtimemgmtmodel.RuntimeRecord{}, pigruntime.ErrRuntimeRecordMissing
		}
		return runtimemgmtmodel.RuntimeRecord{}, err
	}
	return rec, nil
}

func (a *pigRuntimeStoreAdapter) UpsertRuntime(rec runtimemgmtmodel.RuntimeRecord) error {
	return a.db.Save(&rec).Error
}

func (a *pigRuntimeStoreAdapter) SaveTerminalResult(result runtimemgmtmodel.TaskResult) error {
	return a.db.Create(&result).Error
}

// pigFirstSliceManifest 是首切片钉死的只读能力清单：一个 host.status
// 工具。Launch 侧 ExecutionSnapshot 的 manifest 必须与之同字节，能力
// 摘要才一致；清单内容对账（declared vs observed vs allowlisted）是
// 任务 2.3，届时由发布工件自带 manifest 替换本函数。
func pigFirstSliceManifest() pigruntime.CapabilityManifest {
	return pigruntime.CapabilityManifest{Tools: []pigruntime.ManifestTool{{
		RuntimeToolID: "pig.host.status",
		StableToolID:  "opskeeper.host.status",
		Name:          "Host Status",
		Class:         pigruntime.ToolClassReadOnly,
		ResourceScope: "host",
	}}}
}
