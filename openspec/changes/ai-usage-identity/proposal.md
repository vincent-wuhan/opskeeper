# Proposal: ai-usage-identity

## Why

`ai_usage_records` 账本（#162）上线后，**账本里几乎没有任何一行能归属到具体的会话、事件或用户**。这不是账本写入的问题，是三处接线缺口叠加的结果。预算切片（#172）要挂载 `Allow` 拦截检查时核实出来，四条事实都已在 main 上逐条验证：

| # | 事实 | 位置 |
|---|---|---|
| 1 | 全仓库只有 **chat** 一条路径给调用盖身份（session/user/persona） | `chatruntime/kernelpath.go:123` |
| 2 | **chat 主路径不经过账本装饰器**——kernel 用裸 `modelRegistry`，装饰器包的是另一份 `llmClient` | `main.go` 的 kernel 装配 vs `ledger_completer.go:65` |
| 3 | 经装饰器的 investigator / loop / RCA / flow **都不盖章**。investigator 的 ctx 从 `context.Background()` 派生；loop 的 `CallInput` 连 incident 字段都没有 | `investigator.go` 的 `runOne`；`loop/llm_caller.go` |
| 4 | 装饰器的 `source` 标签**硬编码为 `"chat"`**，所以非 chat 的行被错标成 chat 来源 | `ledger_completer.go:65` |

四条叠加的效果：

- chat 的调用量（流量最大的一类）**完全不进账本**；
- 进账本的行 session 全是 `unattributed`、incident/user/role 全空、source 错标；
- 因此会话运营视图、供应商按身份的统计、成本看板、预算按 scope 查用量——在**生产数据**上都得不到有意义的结果。

这些功能在各自测试里是对的：测试用构造的身份验证了"盖章后能正确读出"，但没有覆盖"各调用方是否真的盖了章"。缺口从 #162 起就存在，前几个切片没有暴露它，是因为它们都用构造的账本行验证。

`basetool/usage_identity.go` 文件头的注释写了"investigator 带 incident、loop 带 incident 和 phase 名"——那是设计意图，对应的调用**从未接线**。本 change 就是把它接上，并补上 chat 这条当初没覆盖的路径。

## 一个更靠前的条件：账本开关默认关闭

核实过程中确认了另一件事，它比身份链更靠前：账本捕获受管理开关 `ai_usage_ledger_enabled`
控制，**默认关闭**（`core/domains/biz/setting/agent.go`、`core/domains/model/setting/model.go:80`；
`ledger_completer.go` 在开关关闭时构造的是不带账本的装饰器）。

也就是说，生产账本为空可能有**两层**原因，而不是一层：

1. 开关没开 → 一行都不写（**本 change 之外的操作项**，需要在管理后台确认并打开）；
2. 开关开了但身份链没接全 → 写了但归属不上（本 change 修的）。

在开关状态确认之前，不能断言生产上是哪一种；两种都要处理。开关打开后、本 change 合并前
写入的行同样不可归属（存量不回填），所以**顺序应是先合并本 change，再打开开关**，或者
接受开关打开到合并之间的行归属不上。

## What Changes

三件事，按依赖顺序：

### A. 非聊天路径盖章（最小、无设计争议）

- **investigator**：`runOne` 调模型前，把 `incident.ID` + `AgentRole="investigator"` 盖到 ctx（值就在手边）。
- **loop**：`CallInput` 增加一个 incident 字段（由持有 incident 的编排方填），`LLMCaller.Call` 调模型前把它和 phase 名盖到 ctx。
- **RCA / flow**：同上，按各自持有的身份盖章。
- `source` 标签改为按调用方传入：装饰器构造时不再写死 `"chat"`，而是由 ctx 上的身份或显式参数决定。

### B. chat 主路径接入账本（最大的一块，需要设计）

chat 的模型调用走 kernel → `model.Provider`，当初刻意不经过装饰器（凭据与 prompt cache 的原因，具体约束在 design 里回核）。要让 chat 进账本，需要在 kernel 的模型解析路径上有一个**与装饰器共用同一套写入逻辑**的观测点，而不是把 chat 硬塞进为 completer 设计的装饰器。

**这一项的范围在 design 阶段定，proposal 阶段不预设方案。** 需要回答的问题：

1. chat 的哪些调用要记账（主模型、标题生成、压缩摘要、工具路由…）——哪些算用户用量、哪些算平台开销；
2. 流式调用的用量在哪里结算（kernel 已有 `Spender`/`chargeBudget` 给日上限记账，usage 就在那一刻可得）；
3. 记账失败时 chat 的行为（账本写失败不能让对话失败）。

### C. 挂载 `Allow`，让预算真正生效

A、B 完成后，调用方在调用点带有 scope 身份，`usagebudget.Allow` 才有地方挂。挂载点、未接线时的行为、以及哪些 scope 类型可拦截（incident 可、team 目前账本无 team 列——已知缺口）在 design 里定。

**#172 的 PR 描述里写明了 `Allow` 尚未挂载**；本 change 是那个说明的兑现。

## 不做什么

- 不改账本的表结构（除非 B 的设计需要新列——届时单独评估）；
- 不给账本身份链加"从内容猜测归属"的规则（现有注释明确反对，本 change 遵守）；
- 不在本 change 里做预算的 team scope（账本没有 team 列，是独立缺口）。

## Capabilities

### New Capabilities

无。本 change 是 `ai-observability` 既有能力的**接线补全**，不新增面向用户的能力。

### Modified Capabilities

- `ai-usage-ledger`（#162 建立）：身份链的**覆盖范围**从"仅 chat（且 chat 不经装饰器，实际为空)"变为"chat + investigator + loop + RCA + flow"；`source` 标签按调用方正确标注。

## Impact

- 代码：`chatruntime`、`investigator`、`loop`、RCA/flow 的调用点；`otelgenai` 装饰器的 source 参数；chat 路径的账本接入点（待 design）。
- 数据：上线后新写入的行可归属；**存量行不回填**（没有可据以归属的信息）。
- 运行时：chat 路径新增一次账本写入（异步，`usagewriter` 已有的批量通道），对延迟的影响在 design 里量化。
- 下游：会话运营视图、供应商观测、成本看板、预算——在生产数据上从"空结果"变为可用。

## 顺序与优先级

用户已确认（2026-12-11）：本 change 排在 ai-observability 剩余切片（4.6 异常检测、4.7 成本看板、8.x）**之前**——后面每个切片都建在账本数据上，数据归属不上，做出来的都是空页面。
