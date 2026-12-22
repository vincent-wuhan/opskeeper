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
