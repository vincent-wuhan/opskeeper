# Tasks: pig-runtime-adapter

## 重新规划（2026-12-22）——先让驱动能驱动 PiG，再谈它上面的每一层

**为什么重排。** 2.1 / 2.2 / 2.5 此前记为已交付，实际只对 fake-PiG 验证过。用 PiG v0.4.0 源码构建真二进制实测：

- 驱动传的 `--pig-runtime-id` / `--pig-task-id`：PiG 源码零命中。PiG 对未知的 `--xxx` 参数不报错，收进 `flags.UnknownFlags` 留给扩展读（`cmd/pig/args.go`）；驱动启动时没有加载扩展，所以这两个参数被静默丢弃。
- 驱动解析的 JSONL 事件是首字母大写、无 json 标签的 `{"Sequence":1,"Type":"registered"}`；真 PiG `--mode rpc` 的输出是小驼峰的 `{"id":…,"type":"response",…}`、`{"type":"tool_execution_start",…}`、`{"type":"message_end",…}`。把真输出喂给驱动的解码路径，每行都解出一个 `Type` 不在六个合法值里的事件。
- fake 固件复刻的是驱动的期望，不是 PiG 的协议。它证明「驱动能驱动一个按该格式输出的子进程」，不证明「驱动能驱动 PiG」。

**已有的、可以直接用的**（调查中确认，不是新发现的需求）：

- PiG 在每次工具运行前发出 `tool_call` 事件，监听方返回 `{"block": true, "reason": …}` 即可阻止执行。
- `core/pig/extensions/opskeeper-gate` 已经在用这个事件：把调用经 unix socket 送到宿主裁决，连不上宿主即拒绝（失败闭合）。它现在挂的宿主是 **edge** 节点进程。
- `core/wire` 的 `GateRequest` / `GateVerdict` 是两平面共享的协议类型，Manager 可以直接用。
- `ToolGateway`（3.x）本体已写完并有失败闭合矩阵，它缺的只是一个把调用送进来的上游。

**新的顺序。** 三个切片，后者依赖前者；4.x–8.x 全部排在它们之后，原文保留。

### 切片 A — 对齐真 PiG 的进程协议（替代原 2.1 / 2.2 / 2.5）

- [x] A.1 启动参数改为 PiG 认识的形式：去掉 `--pig-runtime-id` / `--pig-task-id`；治理事实只经环境变量传（`PIG_RUNTIME_ID` / `PIG_TENANT_ID` / `PIG_INCIDENT_ID` / `PIG_TASK_ID` / `PIG_ROLE`，驱动已在传），由 Manager 侧加载的扩展读取。
       落地（#183）：启动参数只有 `--mode rpc` + `Config.LaunchArguments`；治理事实只经 `PIG_*` 环境变量。
- [x] A.2 事件流改用 PiG `--mode rpc` 的真实输出：解析小驼峰 JSONL，把 `message_end` / `tool_execution_*` / `turn_end` / `usage` 映射到现有的 `LifecycleEvent` 六类。
       落地（#183）：`rpc_events.go` 纯函数翻译层，不 import PiG、不碰身份字段。
- [x] A.3 注册与心跳：真 PiG 不发 `registered` / `heartbeat`。注册由 Manager 在启动前完成（描述符与摘要是 Manager 钉的，不需要进程自报）；心跳由「进程存活 + 最近一条事件的到达时间」推导。
       落地（#183）：`get_state` 成功响应 → `registered`；心跳按 `HeartbeatIntervalMS`（默认 5s，env `OPSKEEPER_PIG_HEARTBEAT_INTERVAL_MS`）合成。
- [x] A.4 终态：由 `turn_end` 的结果与进程退出码合成 `completed` / `failed` / `cancelled`。
       落地（#183）：终态在 `agent_settled` 发（不在 `turn_end`——PiG 在 error 后自动重试，提前发会把最终成功的执行记成 failed）；进程在 `agent_settled` 前被 kill 时退出兜底取 `turn_end` 已定的 pending。
- [x] A.5 fake 固件重做：以录制的真 PiG v0.4.0 输出为基准（每个场景一段真实录制的 JSONL），不再复刻驱动的期望。
       落地（#183）：`testdata/pig-rpc/`，README 逐个标明来源。录制件只有 `turn-auth-error.jsonl`（真二进制、假 key、完整一轮）；其余三个按 `rpc_mode_runtime.go` 的翻译规则构造。
- [x] A.6 真 PiG 冒烟：用 `go build` 出的 PiG v0.4.0 跑通「启动 → 一个只读提示 → turn_end → 退出」，作为 CI 里可选的集成测试（需要网络拉依赖，不进必过闸门）。
       落地（#183）：`real_pig_smoke_integration_test.go`（`//go:build integration`）+ `make pig-rpc-smoke-check`。实测：`real PiG v0.4.0: 7 events (3 heartbeat, 2 progress), terminal=failed reason="pig turn error: anthropic: HTTP 403…"`。不进 CI 必过闸门（需要网络与代理，没代理会 Skip），登记在 `gatename.NotRun`。

完成标准：A.6 通过。**在这一条通过之前，2.x 不记为完成，Phase 2 不算达成。**

**切片 A 落地后暴露的三个下游事实**（记在这里，切片 B 要面对；均已由 #183 的测试钉住当前状态）：

- **能力观察恒为空**：PiG 不发能力观察事件，`applyCapabilityDrift` 只在 `len(observed)>0` 时运行，所以 `CapabilitiesJSON` 现在恒为空——暴露集不再能从进程观察推导，只能来自 Manager 自己的清单与角色准入表。
- **`Terminal.OutputRef` 恒为空**：PiG 的 RPC 协议没有「工件引用」这个概念，驱动不编造。终态的产出在 PiG 的消息里，不在一个可引用的文件里。
- **终态的 `Sanitized` 恒为 true**：子进程不能决定脱敏裁决；进程内的「跳过」分支再也无法经真进程驱动到达（原 `TestPigLifecycleSinkWritesSkippedTerminal` 改名为 `…DriverTerminalIsAlwaysSanitized`，skipped 分支的覆盖留在 `lifecycle_sink_test.go`）。

### 切片 B — 把 `opskeeper-gate` 接到 Manager 的网关上

- [ ] B.1 Manager 侧起裁决服务，监听 unix socket，收 `wire.GateRequest`、回 `wire.GateVerdict`；把 PiG 子进程的 `OPSKEEPER_GATE_SOCKET` 指向它。（实现取「Manager 复用 policygate」还是「新写适配器接 `ToolGateway`」两个方案之一，见下「待定」。）
- [ ] B.2 裁决服务内调用 `ToolGateway.Admit`：把 `GateRequest` 投影成 `ToolCallRequest`（身份来自 Manager 自己的记录——任务 Launch 时钉死的 `RuntimeSemantics`，不信任进程自报）。
- [ ] B.3 拒绝留痕：`Admit` 已经写 denied 调用行与审计行；确认 socket 断开、超时、裁决服务未起三种情况在 PiG 侧都表现为拒绝（扩展已是失败闭合，Manager 侧补测试）。
- [ ] B.4 `ToolDispatcher` 的生产实现（原切片 C，并入此处）：放行后由谁执行工具。**需要先定「钉死的工具实现」是哪些、从哪取**——见「待定」。

完成标准：一个 PiG 子进程发起的只读工具调用，经 socket → 网关七道闸 → 执行 → 结果回到 PiG；一个被策略拒绝的调用在台账里有 denied 行且 PiG 侧执行次数为零。

### 切片 C — 4.x 及之后的任务重排（本切片不含新实现）

- [ ] C.1 A、B 完成后，按 design.md 的 Phase 晋级门重排 4.x–8.x：Phase 2 的达成证据改为「A.6 + B 的完成标准」，再排 Phase 3。

### 待定（需要维护者决定，决定后回填到 B.1 / B.4）

- **裁决实现二选一**：(a) Manager 直接复用 `core/edge/policygate`——但 manager 的 go.mod 明文规定「不链接 core/edge，非测试文件 import 它是边界违规」；(b) 新写一个薄适配器把 `GateRequest` 接到 Manager 已有的 `ToolGateway`。两者裁决的输入不同（见 design.md 的对比记录）。
- **钉死的工具实现**：放行后执行工具的那一层是哪些、从哪取。


## 1. Architecture and Contracts

- [x] 1.1 Define the `AgentRuntimeAdapter` port, runtime descriptor, lifecycle event, health, cancellation, capability, and terminal-result contracts.
- [x] 1.2 Map the adapter port to ChatRuntime and AgentTeams semantics without changing their current behavior.
- [x] 1.3 Define PiG release identity, compatibility, capability manifest, sandbox profile, and immutable execution-snapshot records.
- [x] 1.4 Add configuration for an opt-in, pinned PiG executable or Piglet artifact with ambient discovery disabled.

## 2. PiG Runtime Adapter

- [x] 2.1 Implement a PiG runtime driver that starts, probes, streams events, cancels, and terminates an isolated PiG process.
       **已兑现（2026-12-22，#183）**：由切片 A（A.1–A.4、A.6）完成——对真 PiG v0.4.0 验证（`make pig-rpc-smoke-check`）。下面的「改回未勾」保留为当时的记录。
       **改回未勾（2026-12-22，维护者决定）**：只对 fake-PiG 验证过，未对真 PiG 验证。用 PiG v0.4.0 源码构建的二进制实测：
       ① 驱动传的 `--pig-runtime-id` / `--pig-task-id` 在 PiG 源码中零命中——PiG 对未知的 `--xxx` 参数不报错，
       而是收进 `flags.UnknownFlags` 留给扩展读（`cmd/pig/args.go`），驱动启动时没有加载任何扩展，所以这两个参数被静默丢弃。
       ② 驱动期待的 JSONL 事件是首字母大写无 json 标签的 `{"Sequence":1,"Type":"registered"}`；真 PiG 在 `--mode rpc`
       下的输出是小驼峰的 `{"id":…,"type":"response",…}` / `{"type":"tool_execution_start",…}`。把真 PiG 的输出喂给
       驱动的解码路径，每行都解出一个 `Type` 不在六个合法值里的事件（`response` / `tool_execution_start` / `message_end`）。
       代码本身（进程隔离、取消、终态兜底、摘要校验）保留；缺的是与真 PiG 的协议对齐，见下方「重新规划」。
- [x] 2.2 Normalize PiG registration and lifecycle observations into OpsKeeper runtime health and task events.
       **已兑现（2026-12-22，#183）**：由切片 A（A.2–A.4）完成——对真 PiG v0.4.0 验证（`make pig-rpc-smoke-check`）。下面的「改回未勾」保留为当时的记录。
       **改回未勾（2026-12-22）**：归一逻辑对 fake 事件成立，但 fake 事件不是 PiG 会发出的东西——上游 2.1 拿不到真 PiG 的事件，本条就没有输入。
  交付（#127，执行任务见对应 OPC 线程）：`biz/pigruntime/lifecycle_sink.go` 把六类事件归一为
  注册/心跳写（`RuntimeRecord`，第六类 `pig` 加入 Kind 闭集）与 `TaskResult`
  终态写（脱敏三态保守映射：applied / skipped+notes / 拒绝持久化，双闸不
  互信）。关键决策：PiG 注册走进程内直写 Store 端口，不走 `POST /v1/runtimes`
  ——PiG 是 Manager 子进程而非远端执行面，注册事实（digest/并发额度）全部
  来自 Manager 侧钉住的 descriptor，HTTP 自注册只会把进程内事实降级为网络
  声明并为子进程铸造不必要凭据；HTTP 路径保留给真远端 runtime。首个生产
  装配在 `cmd/opskeeper/pigruntime_wiring.go`：默认零环境变量零行为，
  显式启用但工件三元组缺失/摘要漂移 fail closed。deadcode 棘轮
  910/604/306 → 909/603/306（ProcessDriver 首次进入生产调用图）。
- [x] 2.3 Add capability admission that reconciles declared, observed, and allowlisted tools before exposing them to a role.
  交付（执行任务见对应 OPC 线程，基线 main@720797ef）：`biz/pigruntime/admission.go` 的
  `ReconcileCapabilities(manifest, observed, allowlist, policy)` 三方对账：
  三方交集才暴露，输出只出 StableToolID（RuntimeToolID 不出对账层）。
  规则：不在 manifest → 永不暴露 + `undeclared` drift；在 manifest 不在
  角色 allowlist → 不暴露 + `not_allowlisted`；declared 未 observed → 照常
  暴露 + `unobserved` 证据（声明优先于观察）；观察类别比声明更危险 →
  `class_mismatch`，进入副作用类即拒；同一稳定身份不一致观察 →
  `ErrDuplicateObservation` 整体拒绝。漂移裁决按 11-21 评论区默认裁决：
  未声明 write/destructive 见一即 `Rejected`（暴露集清空 + 后续准入
  fail closed），未声明 read_only → `Degraded`；`AdmissionPolicy.
  RejectAtUndeclaredReadOnly` 是只收紧不放行的绊线。**并入健康的落点**
  是 `LifecycleSink` 的注册/心跳写路径（`NewLifecycleSinkWithAdmission`
  构造，暴露集写 `CapabilitiesJSON`，drift 写 `HealthReason`），不开第二条
  健康写路径；心跳恢复逻辑同时修正为只清心跳类理由——drift 是持续性
  异常，只能由干净观察重算清除，不能被一次健康心跳抹掉。生产装配在
  `cmd/opskeeper/pigruntime_wiring.go`（declared=首切片清单，allowlisted=
  investigator 放行 host.status）。ToolClass 双拼写映射
  `toDomainToolClass`/`fromDomainToolClass` 双向钉住，闭集外 ClassUnknown
  fail closed。**裁决：allowlist 持久化本切片不建表**——无生产写入方，
  建无人写的表只会在棘轮欠债；入参是纯值，3.x 网关落地时再定表族。
  棘轮 904/610/294 → 906/610/296：`ReconcileCapabilities` 经 sink 进入
  生产调用图；+2 test-only 是 `fromDomainToolClass`（双向表交付物）与
  `NewLifecycleSink`（2.2 构造函数，wiring 改用 WithAdmission 变体后
  失去生产调用方）——两者都是切片边界，不是欠债。
- [x] 2.4 Enforce no ambient extension discovery, no provider override, no host write, and no direct production credential access in the first slice.
  交付（执行任务见对应 OPC 线程）：`Config.Validate`/`SandboxProfile.Validate` 已存在，
  本切片补验证闭环——(a) `ProcessDriver.Launch` 每次复检 Config 与
  descriptor.SandboxProfile（此前只在 NewProcessDriver 校验一次）；
  (b) `processEnvironment` 的宿主 env 注入拒绝测试（PATH/DB_*/KUBECONFIG/
  AWS/阿里云/VAULT_TOKEN/HOME 注入后仍只有 PIG_*）+ 真子进程端到端版
  （fake-PiG `/usr/bin/env > file` 回传，实证 `/bin/sh` 自设 PWD/SHLVL/_
  三个 shell 变量之外只有 PIG_*）；(c) `AllowedNetworkHosts` 从声明性死
  字段改为以 `PIG_ALLOWED_HOSTS` 逗号拼接下发，空列表不下发（「无边界
  声明」= 无网络，不解释成不受限）。
- [x] 2.5 Add deterministic fake-PiG integration fixtures for launch, registration, heartbeat, progress, cancellation, crash, and completion.
       **已兑现（2026-12-22，#183）**：由切片 A（A.5）完成——对真 PiG v0.4.0 验证（`make pig-rpc-smoke-check`）。下面的「改回未勾」保留为当时的记录。
       **改回未勾（2026-12-22）**：fake 固件模拟的是驱动假想的协议，不是 PiG 的协议（见 2.1 的实测）。
       它证明了「驱动能驱动一个按该格式输出的子进程」，不能证明「驱动能驱动 PiG」。重做时要让 fake 复刻真 PiG
       `--mode rpc` 的实际输出（以录制的真二进制输出为基准），而不是复刻驱动的期望。

## 3. Governed Tool Gateway Integration

> **状态（2026-12-22）**：3.1–3.5 的代码已写完并有失败闭合矩阵，保持已勾。但网关**尚无生产调用方**——`ToolCallRequest` 在生产代码里只出现在 `gateway.go` 自身，没有任何地方构造它交给网关（`NewToolGateway` / `Admit` / `Execute` 目前是 test-only 符号，见 `scripts/deadcode/ratchet_test.go` 的「诚实欠账」注）。上游由切片 B 接上；B 完成前，本节记的是「网关可用」，不是「PiG 的工具调用受网关治理」。

- [x] 3.1 Translate PiG tool identities to stable OpsKeeper tool IDs and read/write/destructive classes.
  交付（执行任务见对应 OPC 线程）：
  `biz/pigruntime/tool_identity.go` 的 `TranslateToolCall(manifest, exposed,
  runtimeToolID, reportedClass)` 只消费两份 Manager 侧事实（清单声明 +
  S2 对账暴露集），不做第二次映射。清单内 RuntimeToolID 撞名 →
  `ErrDuplicateRuntimeToolID`（身份级故障整体拒）；不在清单或不在暴露集 →
  `ErrUndeclaredTool`；上报类别与暴露面类别分叉 → `ErrDriftedClass`（与
  S2 class_mismatch 同向）。输出 `ResolvedTool{StableToolID, Name, Class,
  ResourceScope}`——**RuntimeToolID 到翻译层为止**，不进裁决、不进持久化、
  不进审计行。
- [x] 3.2 Enforce tenant, incident, role, resource, capability, rate-limit, and read-only policy before dispatch.
  交付（同上）：`biz/pigruntime/gateway.go` 的 `ToolGateway.Admit` 七闸顺序
  执行：①身份翻译 ②tenant（调用租户 == 快照租户）③role（准入表命中，
  同角色多条目不短路）④incident（调用事件 == 任务钉死作用域）⑤resource
  （ResourceID 命中工具声明 ResourceScope）⑥read-only 硬闸（ReadOnly=true
  时 write/destructive 直接拒，**不进审批**）⑦限流（复用
  `decorators.Limiter` 端口，subject=tenant/role/worker 三元组）。任何一道
  拒绝都先落 denied 调用行 + denied 审计行再返回；起始行写不进
  （`ErrLedgerWrite`）则不分发——没有证据行的调用与静默放行不可区分。
  A/B 裁决（PR 描述转载）：Manager decorators 面而非 edge policygate 线
  协议（零新模块边、暴露集内存直消费）；不做第三套自研网关。落地是
  「复用 + 增补」而非「挂链」：PiG 输入是结构化 ToolCallRequest，硬塞
  decorators.Wrap 需伪造 ctx tenant 解析。
- [x] 3.3 Persist tool start/end, caller identity, release/capability digest, parameters hash, result state, error, and trace correlation.
  交付（同上）：新表 `runtimemgmt_pig_tool_calls`（`model/runtimemgmt/
  tool_call.go`，migrator 26→27）。**不复用 chat_tool_calls**：该表
  message_id NOT NULL 挂 chat 会话、缺 digest/role/incident 治理列、表族
  归属 aiops 会话域而非 runtimemgmt 域。参数与结果只落 SHA-256（与 MCP
  audit sink 同一取舍：可比对，不可重放）。decision 与 status 两列分开
  （裁决事实 vs 分发状态事实），denied 行也落表——失败闭合矩阵的持久化
  断言证据。端口 `biz/pigruntime.ToolCallLedger`（RecordStart/RecordEnd，
  接口由消费方声明，决策 283 同型）；gorm 适配 `data/pigruntime/
  tool_call_ledger.go`（表与模型仍归 runtimemgmt，适配器落在 pigruntime
  侧——落进 data/runtimemgmt 会让 #127 声明的 pigruntime → runtimemgmt
  单向边折成环，domaincheck 实测拦截）；blocked 裁决起始行即终态（status=blocked +
  EndedAt 回填）。审计双写：每次裁决经 `audit.Sink` 发
  `ActionPigToolCall`（ResourceType=`pig_tool`，ResourceID=StableToolID），
  denied → Status=denied + ErrorCode=deny_reason。
- [x] 3.4 Add tests proving undeclared, duplicate, drifted, write, destructive, cross-incident, and cross-resource tools fail closed.
  交付（同上）：`biz/pigruntime/gateway_fail_closed_test.go` 七类矩阵
  （+tenant/role/rate-limit/ledger-failure/construction 五个补充类），每类
  四重断言：Decision=Blocked + 对应 deny_reason、fake Dispatch 调用次数
  **为零**（拒绝发生在分发之前，不是分发失败后补记）、denied 行落 fake
  ledger（decision=blocked + reason）、denied 审计行落 fake sink（status=
  denied + error_code）。身份翻译失败时行内落 RuntimeToolID 哈希
  （`runtime:` 前缀）保留「调用者想碰什么」的证据。合法只读基线测试
  防止「全拒只是装配坏了」的假阳性。
- [x] 3.5 Add proposal-only behavior for repair candidates while preserving the existing approval and exact-payload execution path.
  交付（同上）：首切片 ReadOnly=true 时 write/destructive 由 ⑥ 硬闸拦截
  **且不产生待审批项**（只读发布里的变更请求本身就是策略违规，测试
  `TestReadOnlyHardGateProducesNoProposal` 断言 proposal sink 零写入）。
  ReadOnly=false 的契约在 `ToolGateway.Execute`：write/destructive →
  `AdmitProposalRequired`，经 `decorators.MutatingProposalSink.Insert` 落
  `chat_mutating_proposals`（DecisionPending）后返回 `ErrProposalRequired`
  ——本轮不分发；审批与执行仍走既有 human-approved exact-payload 路径
  （reviewer 判定 → approve 后执行），网关不内置执行。测试
  `TestProposalOnlyPathForWriteUnderMutableRelease` 用 fake sink 走通
  「write 调用 → proposal 行 → 不执行」全路径；生产写入方在后续切片
  点亮（`SetProposalSink` 接缝，本切片 test-only）。

## 4. Pi/PiG Ecosystem Inventory and Resources

- [ ] 4.1 Produce a Phase 0 inventory template and reviewed candidate list for operations-relevant Pi/PiG packages.
- [ ] 4.2 Implement immutable package/release records with source, version, digest, license, dependencies, capability manifest, and verification state.
- [ ] 4.3 Import allowlisted non-executable skills, prompts, themes, and agent declarations while skipping hooks, MCP, and executable extensions by default.
- [ ] 4.4 Handle duplicate names, provenance visibility, tenant enablement, rollback, and deterministic reload.
- [ ] 4.5 Document rejected packages and required remediation before executable admission.

## 5. Runtime Management Interop

- [ ] 5.1 Keep adapter contracts compatible with the planned runtime inventory, heartbeat, task claim, lease, workspace, credential, and event models.
- [ ] 5.2 Add a migration seam so PiG release snapshots and capability digests can move into the shared plugin rollout model without a schema fork.
- [ ] 5.3 Ensure Manager loss cancels or safely terminates unclaimed work and never retries a side-effect-capable operation without an idempotency contract.

## 6. Operations UI and Observability

- [ ] 6.1 Expose PiG runtime kind, release digest, health, capabilities, active task count, and last heartbeat in runtime inventory.
- [ ] 6.2 Emit append-only registration, capability, drift, tool-call, cancellation, rollback, and terminal events with incident/task/trace correlation.
- [ ] 6.3 Add configuration validation, artifact verification, startup, and rollout failure diagnostics.

## 7. Verification and Promotion Gates

- [ ] 7.1 Add unit and integration tests for adapter lifecycle, capability admission, policy enforcement, and event completeness.
- [ ] 7.2 Add E2E validation for one investigator-style incident using only read-only PiG tools.
- [ ] 7.3 Add process isolation, timeout, heartbeat loss, crash, cancellation, restart, and no-replay tests.
- [ ] 7.4 Add redaction, secret non-disclosure, audit bypass, cross-tenant, and sandbox constraint tests.
- [ ] 7.5 Record Phase 2 promotion evidence and define Phase 3 executable-extension acceptance criteria.

## 8. Documentation and OPC Handoff

- [ ] 8.1 Document target architecture, runtime selection, package admission, and rollback strategy.
- [ ] 8.2 Add operator runbooks for PiG registration, incident execution, drift, cancellation, and rollback.
- [ ] 8.3 Publish the Pi/PiG adoption roadmap, promotion gates, and OPC squad ownership matrix.
