# Design: PiG Runtime Adapter and Pi/PiG Ecosystem Adoption

## Context

OpsKeeper already has an in-process ChatRuntime, AgentTeams/TeamHarness integration, and an MCP tool boundary. PiG provides a Pi-compatible Go harness with subprocess extensions, multi-language SDKs, packages, Piglets, package installation, and lifecycle primitives. PiG is useful as an ecosystem host, but it is not an OpsKeeper control plane and its subprocess boundary is not a permission sandbox.

The separate active `runtime-management-gap` change defines the future common runtime inventory, durable task lifecycle, credential broker, immutable plugin releases, and event timeline. This change integrates PiG with those target semantics without duplicating them.

## Goals / Non-Goals

**Goals**

- Make PiG an opt-in agent runtime behind an `AgentRuntimeAdapter` port.
- Support a read-only investigator-style PiG execution slice first.
- Make Pi/PiG capabilities explicit, versioned, allowlisted, and auditable.
- Reuse OpsKeeper approval, incident, recovery, and audit authority.
- Define a staged adoption path and measurable promotion gates.
- Leave ChatRuntime and AgentTeams operational and selectable.

**Non-Goals**

- No wholesale replacement of the current agent engine.
- No direct PiG extension access to production databases, cloud credentials, Kubernetes, nodes, or repair execution.
- No ambient PiG extension discovery from user or project directories.
- No public marketplace hosting or unreviewed third-party plugin execution.
- No new generic runtime inventory, task lease, credential broker, or plugin rollout system; those belong to `runtime-management-gap`.
- No mutating PiG tool execution in the first implementation slice.

## Target Architecture

```text
Web Console / API
  └─ Manager incident, proposal, approval, audit, knowledge
      └─ Agent Runtime Orchestrator
          ├─ OpsKeeper ChatRuntime adapter
          ├─ AgentTeams/TeamHarness adapter
          └─ PiG Runtime Adapter
                ├─ pinned PiG executable or Piglet release
                ├─ isolated extension/Piglet process
                ├─ normalized lifecycle and capability events
                └─ Governed Tool Gateway
                     ├─ read-only diagnostic tools
                     ├─ proposal-only repair tools
                     └─ approved execution tools
```

The Manager remains the only authority for incident state, admission, tool capability, credentials, approval, recovery, verification, and audit. PiG hosts code and extension protocol behavior; it does not own security policy.

## Key Decisions

### 1. Adapter before replacement

The first boundary is an `AgentRuntimeAdapter` port, not a rewrite. Existing runtimes keep their behavior while PiG becomes an opt-in implementation. This avoids coupling OpsKeeper's governance to PiG's pre-stable evolution.

### 2. PiG processes are ecosystem hosts, not security boundaries

Every PiG extension or Piglet runs in an isolated worker or constrained OS/container environment. It receives a task token and narrow tool access, not durable host secrets. Subprocess isolation is used for crash containment and cancellation only.

### 3. Capability visibility is server-authoritative

Manager stores an allowlisted capability manifest per immutable PiG release. PiG runtime registration is evidence, not authority. A tool is exposed only if its release, identity, compatibility, capability class, tenant policy, incident scope, and role policy permit it.

### 4. All side-effect-capable calls pass through the Governed Tool Gateway

Read-only diagnostic tools can execute after allowlist checks. Repair or destructive actions can only create proposals through OpsKeeper APIs. Actual execution remains bound to approved incident, resource, command, and payload identities. PiG extensions cannot bypass the approval ledger or direct execution API.

### 5. Packages are immutable and reproducible

Pi/PiG packages and Piglets are represented by immutable source identity, version, digest, compatibility matrix, capability manifest, and verification result. Running work records the exact release snapshot. Mutable package replacement is forbidden once a task is admitted.

### 6. Adoption advances only through promotion gates

Each phase has explicit security and reliability evidence. Missing evidence blocks promotion rather than narrowing policy automatically.

## Data Flow

1. Operator registers a reviewed PiG executable or Piglet release.
2. Manager validates manifest, digest, compatibility, resource inventory, capability declarations, and policy mapping.
3. Admission selects PiG only for an allowed tenant, incident scope, and role.
4. Adapter launches an isolated PiG process with exact release, task identity, locale, model policy, and no ambient discovery.
5. Adapter normalizes registration, heartbeat, start, progress, tool call, cancellation, failure, and completion events.
6. Extension tool calls are translated to OpsKeeper tool IDs and sent to the Governed Tool Gateway.
7. Gateway enforces read/write/destructive class, incident scope, resource identity, rate limits, redaction, approval state, and audit.
8. Manager persists terminal output and immutable evidence with the release and capability digests.

## Pi/PiG Adoption Roadmap

### Phase 0 — Ecosystem and dependency inventory

- Inventory Pi/PiG packages relevant to diagnostics, observation, Kubernetes, databases, network, logs, cloud APIs, and runbooks.
- Record license, source, maintainers, dependencies, capabilities, network access, filesystem access, secrets, release cadence, and security posture.
- Produce a shortlist of first read-only candidates and explicit rejected packages.
- Promotion gate: reviewed inventory and at least one useful read-only candidate.

### Phase 1 — Non-executable resource ingestion

- Import allowlisted skills, prompts, themes, and agent declarations from Pi/PiG packages.
- Skip hooks, MCP definitions, and executable extensions by default.
- Preserve source, version, digest, license, and tenant visibility.
- Promotion gate: deterministic import, conflict handling, provenance display, and no implicit execution.

### Phase 2 — Read-only PiG Runtime Adapter

- Implement the runtime port and a PiG driver for one investigator-style role.
- Pin one immutable PiG/Piglet release.
- Expose only read-only diagnostic tools through the gateway.
- Run without ambient discovery, host writes, provider overrides, or production credentials.
- Promotion gate: launch, heartbeat, event normalization, cancellation, isolation, audit completeness, and E2E read-only incident success.

### Phase 3 — Governed executable extensions

- Add private package admission, signature and digest verification, compatibility checks, capability allowlists, sandbox profiles, and rollout readback.
- Permit read-only executable extensions after review.
- Allow proposal generation but not direct repair execution.
- Promotion gate: security review, sandbox escape tests, rollback, drift detection, and no audit bypass.

### Phase 4 — Gradual role migration

- Extend PiG to reporter, critic, reviewer, verifier, and finally repairer.
- Repairer remains proposal-only from PiG; execution stays in the existing approved backend path.
- Use canary tenants and incidents, compare quality and latency with current runtimes, and retain rollback to ChatRuntime or AgentTeams.
- Promotion gate: role-specific benchmark parity or improvement with no safety regression.

### Phase 2 promotion evidence（2026-12-24 记录，7.5）

晋级门的七项逐条对照。**结论：六项目标内证据齐；第七项（E2E read-only
incident）的 fake 半程齐、真 key 半程是外部前提未验——Phase 2 记为
「待真 key 验收」而非「已晋级」。** 不因证据差一项就拔高，也不因外部
前提把已验的六项说成没做。

| 门项 | 证据 | 落地 |
|---|---|---|
| launch | 真 PiG v0.4.0 二进制构建 + 驱动跑通一轮（`make pig-rpc-smoke-check`）；`--mode rpc` + stdin `get_state` 探针 + `prompt` | #183（切片 A.6） |
| heartbeat | 合成心跳（`HeartbeatIntervalMS`，默认 5s，`OPSKEEPER_PIG_HEARTBEAT_INTERVAL_MS` 可调）+ 心跳窗口离线推导 | #183 |
| event normalization | `rpc_events.go` 纯函数翻译层：PiG RPC 小驼峰事件 → 六类 LifecycleEvent；无法识别的行记 progress 不判 failed | #183 |
| cancellation | 非强杀 `Cancel` 写 `abort` 再等宽限期；`agent_settled` 前被 kill 时退出兜底取 `turn_end` 的 pending 终态 | #183 |
| isolation | 沙箱四禁复检（ambient discovery / provider override / host write / direct credential）+ 0700 私有目录两条 0600 socket（gate + broker） | #183 / #187 |
| audit completeness | 调用台账（`runtimemgmt_pig_tool_calls`，含 `admitted` 收尾）+ 审计行（allow/deny 均落）+ append-only 事件流（`runtimemgmt_pig_events`，6.2）| #187 / #206 |
| E2E read-only incident | **fake 半程**：真驱动 + fake-PiG 子进程走完两条 socket（gate 放行 → broker 执行 → 结果回子进程；gate 拒绝 → 台账 denied 行 + 执行零次）；**真 key 半程**：未验——需要真 provider key，`TestRealPiGSmokeTurnAuthError` 只验到上游 401/403 的错误终态 | #187 fake；真 key 属外部前提 |

**待真 key 的验收步骤**（7.2 的 runbook 半程）：在能访问真 provider 的环境设
`ANTHROPIC_API_KEY`（或对应 provider 的 key）+ `OPSKEEPER_PIG_GATE_EXTENSION`
/ `OPSKEEPER_PIG_HOST_TOOLS_EXTENSION` 指向两个扩展源码目录，跑
`make pig-rpc-smoke-check HTTPS_PROXY=…`（当前该冒烟用假 key 断言 4xx 终态；
换真 key 后它应走到 `completed` 且 `pig.host.status` 的结果出现在模型
消息里——这一步没有自动化断言，是人工确认项）。确认后把 7.2 勾上、
Phase 2 记为已晋级。

### Phase 3 可执行扩展的验收标准（7.5 后半）

Phase 3 的晋级门原文（上文）是「security review、sandbox escape tests、
rollback、drift detection、no audit bypass」。落成本仓可核的具体标准：

- **安全审查**：每个可执行扩展过 review（`pluginmanifest.Policy` 的既有机
  制）；扩展的审批与签名验证是准入前置。
- **沙箱逃逸测试**：对应的测试面已有先例（`core/edge/autonomy/escape_test.go`
  一类）；PiG 侧要补的是「扩展在 PiG 进程内能做什么、不能做什么」的守卫。
- **回滚**：共享发布模型（5.2）落地后由它承载；Phase 3 前不新建。
- **drift detection**：能力对账（切片 A 的 `applyCapabilityDrift` 现为空，
  PiG 不发能力观察——见 tasks 的切片 A 注记）；Phase 3 解这个约束时要先
  定「能力观察从哪来」。
- **no audit bypass**：已验——替换 gate 扩展也绕不过 broker 的二次裁决（#187
  的两次裁决测试）；Phase 3 不削弱这个结构。

**Phase 3 开头要先解的事实**：能力观察恒为空（切片 A 注记）、`Terminal.OutputRef`
恒为空、发布模型与共享发布模型的迁移缝（5.2）。这三条记在 tasks 的切片 A /
B 注记里，Phase 3 开工前重读。

## OPC Squad Execution Model

- **Architecture owner:** runtime port, target-state contracts, and dependency boundary with `runtime-management-gap`.
- **Runtime engineer:** PiG process lifecycle, driver, health, cancellation, and event normalization.
- **Plugin/ecosystem engineer:** package parsing, immutable release inventory, resource import, compatibility validation, and Phase 0 catalog.
- **Security engineer:** capability policy, tool gateway, sandbox profile, secrets, redaction, audit, and abuse tests.
- **Verification engineer:** unit, integration, E2E, recovery, rollout, rollback, and role-parity suites.
- **Product/operator representative:** tenant policy, migration gates, dashboard inventory, and operational runbooks.

Implementation tasks remain independently reviewable so the squad can progress in parallel without changing the safety contract.

## Risks / Trade-offs

- **PiG is pre-stable** → isolate behind the adapter port and pin exact releases.
- **Ecosystem quality varies** → private allowlist and Phase 0 review precede execution.
- **Generic runtime management is not complete yet** → implement a read-only self-contained slice and migrate to shared models later.
- **Extension capability can be underdeclared** → runtime behavior tests and sandbox constraints are mandatory; declarations alone do not grant trust.
- **Dual runtime paths add complexity** → adapter metrics and promotion gates decide when older paths are retired.

## Migration Plan

1. Add the runtime port and policy-neutral event and capability models.
2. Implement PiG adapter lifecycle with a test driver and a pinned real PiG release.
3. Connect only read-only tools to the governed gateway.
4. Add immutable Pi/PiG release inventory and non-executable resource import.
5. Add E2E investigator validation and operational runbooks.
6. Use the runtime-management plugin and task models when available; do not fork a second control-plane implementation.

## Open Questions

- **2026-12-22 更正。** 此前这里写的是「None blocking the read-only first slice. The … subprocess protocol are implementation details to be pinned during build.」这句不成立：子进程协议**就是**阻塞项——已交付的进程驱动对的是一套假想的协议，与真 PiG v0.4.0 对不上（实测记录与重新规划见 tasks.md 顶部）。下面三条在切片 A / B 开工前需要先定。

### OQ-1 Manager 侧的裁决实现：复用 `policygate`，还是接 `ToolGateway`

PiG 子进程的工具调用经 `opskeeper-gate` 送到宿主。在 edge 上，应答方是 `core/edge/policygate`。Manager 这边有两种做法。

**(a) Manager 直接复用 `core/edge/policygate`。**

- 优点：只此一套裁决；审批队列、人批、超时拒绝、批准回执都是现成的；edge 上已经过生产验证。
- 障碍：`core/manager/go.mod` 明文规定 manager **不链接** `core/edge`——「节点面通过 tunnel 接受指令，从不被链接进来；非测试文件 import `core/edge` 是边界违规」。`scripts/modulecheck` 强制。要走这条路，得先把 `policygate` 从 edge 模块里搬出来（搬到 `core/floor` 或 `core/wire` 一类的两平面共享位置），这本身是一次带迁移的重构。
- 即便搬出来，它裁决的输入也不够：它不知道「这次调用属于哪个任务、钉死了哪个事件和哪些资源」——那是 Manager 的 `RuntimeSemantics`，policygate 的 `Policy` 接口里没有这些概念。

**(b) Manager 新写一个薄适配器，把 `wire.GateRequest` 接到已有的 `ToolGateway`。**

- 优点：`ToolGateway` 已写完并有失败闭合矩阵，七道闸正是为 Manager 的治理事实（租户、角色、事件作用域、资源作用域、只读发布、限流）设计的；不碰模块边界；协议类型 `wire.GateRequest` / `GateVerdict` 两平面共享，扩展侧不用改。
- 代价：Manager 上有第二套裁决实现。它与 edge 的 policygate **不是重复**——两者回答的问题不同（见下表）——但「批准要等人」这一段 Manager 侧没有现成的：`ToolGateway` 是写 proposal 后返回，走既有的 HITL 审批路径，而那条路径目前与 PiG 子进程没有连接（原 3.5 遗留，见 B.4）。

| | edge `policygate` | Manager `ToolGateway` |
|---|---|---|
| 回答的问题 | 这个工具能不能跑；需要人批准吗 | 这次调用属于谁；在不在任务钉死的授权范围内 |
| 裁决依据 | 清单声明的工具类别、角色上限、影响半径 | 声明对账、租户、角色、事件作用域、资源作用域、只读发布、限流 |
| 审批 | 内置：等人、超时拒绝、批准回执 | 不内置：写 proposal 后返回 |
| 台账 | 审计行（可选） | 专用调用台账表 + 审计行，拒绝也落 |

**建议 (b)。** 理由：(a) 的两个障碍（模块边界、输入不含任务作用域）任何一个都足以否决它，且都不是靠适配能绕过的；(b) 的代价（第二套实现）是真实的，但两套回答的是不同问题，不是同一件事写了两遍。若将来想让 Manager 也有「等人批准」的内置路径，那是在 `ToolGateway` 之上补审批等待，不是换成 policygate。

### OQ-2 「钉死的工具实现」是哪些、从哪取

`ToolGateway` 放行后由 `ToolDispatcher` 执行。`gateway.go` 的接口注释写的是「生产侧由 Manager 装配把调用交给钉死的工具实现」，但没定：PiG 子进程里模型能看见的工具，其实现是 Manager 进程内的函数、是 PiG 进程内扩展注册的 handler、还是节点面上的工具。这决定 B.4 的形状，也决定结果要不要跨进程传回。

### OQ-3 PiG 作为子进程时，治理事实的可信度

`opskeeper-gate` 的设计前提是「agent 进程内没有任何东西能被信任来决定自己的工具能不能跑」，身份由宿主自己解析。PiG 在 Manager 内作为子进程时宿主就是 Manager，`GateRequest` 里的 `SessionID` 要能被 Manager 映射回任务 Launch 时钉死的 `RuntimeSemantics`。环境变量（`PIG_TASK_ID` 等）由 Manager 写进子进程环境，子进程内的扩展能读——但进程自己读到的东西不能当作身份凭据。B.2 需要「以 Manager 记录为准」的测试钉住这一点。
