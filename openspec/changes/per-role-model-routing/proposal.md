# Proposal: per-role-model-routing

## Why

OpsKeeper 的角色级模型路由在 **worker spawn 路径已端到端存在**：`container.Agent.Model`（core/extension/biz/container/types.go:282）→ frontmatter 解析 → worker.go:642 「persona 绑定优先于继承选择」→ report runner 等经 SpawnWorker 的调用同样生效。但覆盖面有四个真实缺口，导致成本错配与解析不确定性：

1. **persona 只能绑 model 不能绑 provider**。`Registry.Resolve` 对「model 无 provider」按 KnownProviders 顺序扫描（pigmodel/registry.go:107 注释 3），多个 provider 提供同名 slug 时解析结果依赖扫描顺序而非配置意图。
2. **investigator 后台诊断不走 persona**。告警驱动的批量诊断（core/manager/biz/aiops/investigator）是独立轻量服务，直调 LLM，不经 AgentRegistry——`Config.Model` 为空时固定跟随全局默认（investigator.go:92-95，有测试锁定）。高频后台任务与交互会话共用一档模型，是成本错配的大头。
3. **TeamHarness Worker 无 per-worker 模型注入点**。Worker 模型由宿主环境决定，Manager 无法按角色指定。
4. **模型决策不可归因**。没有任何记录说明一次调用用了哪个模型、为什么（persona 绑定 / 会话选择 / 默认回落）。ai-observability 的 usage ledger 落地后，没有「决策来源」字段就无法解释成本构成。

## What Changes

- **`container.Agent` 增加可选 `provider` 字段**：frontmatter 与 UserAgent CRUD 链路同步；worker spawn 的覆盖逻辑从「仅覆盖 Model」扩展为「覆盖 Provider+Model」。空值行为不变。
- **investigator 模型决策接缝**：装配时（composition root）从 `incident-investigator` persona 的绑定读取 provider/model 注入 investigator 配置；persona 未绑定或不存在时保持现状（空 = 全局默认）。investigator 域本身不依赖 AgentRegistry（维持决策 253 的窄端口设计）。
- **TeamHarness per-worker model override**：插件配置层新增可选映射（角色名 → provider/model），Manager 派发时校验后透传；未配置或宿主不认时回落宿主默认并记录事件。
- **模型决策来源入账接缝**：定义 `routing source` 枚举（persona-bound / inherited / default），在 spawn 与直聊装配点产出；ai-observability ledger 落地时接入，本 change 只保证接缝存在，不建账本。
- **agents-gallery 档案卡呈现模型绑定**：persona 卡片展示 provider/model（未绑定时显示「跟随会话」），编辑表单补 model 输入（若缺失）。

不做的事：**直聊（coordinator）路径不改**——用户在场显式选择模型是用户意图，会话级选择优先于 persona 绑定（与 spawn 路径「更具体的声明胜出」互补：spawn 时人不在场，persona 绑定是更具体的一方）；不做按 RiskClass 自动分档路由（后续 change）；不改审批/审计治理面；不建模型网关（归 Higress）；不改 `AgentRuntimeAdapter` seam 契约。

## Capabilities

### New Capabilities

- `role-model-routing`: 角色级模型路由契约——persona provider/model 绑定的声明方式与校验、spawn 路径的覆盖语义（含 provider 维度）、后台角色（investigator）的模型决策接缝、TeamHarness per-worker override 的作用域与失败回落、routing source 可观测性接缝。

### Modified Capabilities

- `agents-gallery`: persona 卡片与编辑表单新增模型绑定的呈现要求（展示 provider/model 或「跟随会话」降级态）。

## Impact

- **核心代码**：`core/extension/biz/container`（Agent 结构 + agent_parser）、`core/manager/biz/aiops/chatruntime/worker.go`（覆盖逻辑）、`core/manager/service/aiops/user_agent.go`（转换函数）、`cmd/opskeeper/main.go`（investigator 装配接缝）、`core/manager/biz/aiops/investigator`（配置注释与测试更新）。
- **插件层**：`plugins/opskeeper-teamharness`（per-worker override 配置解析与注入）。
- **API**：`/v1/agents` 与 `/v1/agents/custom` DTO 增加 provider 字段（向后兼容，缺省为空）。
- **前端**：`web/src/pages/Agents.tsx`（档案卡与编辑表单）。
- **依赖关系**：routing source 入账的消费者是 `ai-observability` 的 usage ledger（在途）；本 change 只产出枚举与装配点埋点，ledger 未落地时不阻塞。
- **风险面**：persona 绑定了未配置的 provider/model → spawn 时 `Resolve` 报错（ErrUnknownProvider/ErrModelNotOffered）——需要在绑定校验与降级策略上明确（design 决策）；弱模型误诊 → 文档给出角色推荐档位；TeamHarness 宿主不认 override → 校验后透传 + 失败事件。
