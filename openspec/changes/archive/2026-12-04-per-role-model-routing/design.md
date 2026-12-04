# Design: per-role-model-routing

## Context

核实后的现状（与最初口头讨论不同，以本节为准）：

- **worker spawn 路径的角色级模型覆盖已存在**：`container.Agent.Model`（core/extension/biz/container/types.go:280-282，yaml `model`）→ `ParseAgentMd` 解析 → `worker.go:638-644`「persona Model 覆盖继承选择」→ `Registry.Resolve`（core/pig/pigmodel/registry.go:107）解析为 (provider, model)。report runner（cmd/opskeeper/main.go:4775 reportRunner）与 critic/specialist 等所有经 `SpawnWorker` 的调用同样生效。
- **自定义 persona 已有 Model 字段全链路**：`UserAgent.Model`（model/aiops/user_agent.go:29）→ `userAgentRowToChatruntimeAgent`（service/aiops/user_agent.go:285）→ HTTP DTO `model`（server/aiops/http.go userAgentReq）。
- **缺口**：① persona 无 `provider` 维度，「model 无 provider」依赖 Resolve 的 KnownProviders 扫描顺序（多 provider 同名 slug 时解析不确定）；② investigator 后台诊断不经 AgentRegistry，`Config.Model` 空时固定全局默认（investigator.go:92-95，`TestInvestigateAsyncEmptyModelUsesRouterDefault` 锁定）；③ TeamHarness Worker 无 per-worker 模型注入点；④ 模型决策无归因记录。
- **约束**：决策 253——域间用各自值类型的窄端口，翻译住在 composition root；决策 280——imbridge 不依赖 kernel 类型；`ai-observability`（在途）定义了 usage ledger 的三级模型身份与路由 trail。

## Goals / Non-Goals

**Goals:**
- persona 绑定支持 provider 维度，消除同名 slug 的解析不确定性
- 高频后台诊断（investigator）可路由到指定模型（成本错配大头）
- TeamHarness Worker 可按角色覆盖模型
- 每次模型决策产出可归因的 routing source 标识
- 档案墙如实呈现模型绑定

**Non-Goals:**
- 直聊（coordinator）路径的模型选择——用户在场时显式选择即意图，不改
- 按 RiskClass / 任务复杂度自动分档路由——后续 change
- usage ledger 本体——归 `ai-observability`
- 模型网关、failover、限流——归 Higress AI Gateway 与 pigmodel Registry 现有职责
- PiG 运行时的模型注入——`AgentRuntimeAdapter` seam 契约不动

## Decisions

### D1: persona 绑定用「provider + model 两个独立字段」而非复合字符串

frontmatter 增加 `provider`（yaml），`model` 沿用现状。`Agent` 结构加 `Provider string`。

- 备选 A：单一 `model: deepseek/deepseek-chat` 复合形式——与 Resolve 现有「model 无 provider 则扫描」语义冲突更小，但 split 逻辑要处理 slug 中含 `/` 的模型名（如 `openai/gpt-4o` 本身就带斜杠），歧义大。
- 选 B（两字段）：显式即明确，覆盖逻辑一处赋值；复合形式仍可在 `model` 里写，Resolve 的扫描规则兜底，向后兼容。
- 覆盖语义：persona 的 Provider/Model 各自非空则各自覆盖（与现有 Model-only 覆盖同构，worker.go:642 扩展为两行）。

### D2: 绑定校验在加载时降级，不在 spawn 时失败

Persona 加载/Replace 时经 ModelCatalog 校验 provider/model；未知 provider 或不被提供的 model → 降级为「无绑定」+ LoadWarning（code: `model_binding_unresolved`，含 path/provider/model）。spawn 路径零新增失败分支。

- 备选：spawn 时校验失败报错——把配置错误延迟到运行时（可能是告警进行中），违反「告警链路不被配置错误打断」的产品原则。
- 代价：加载期看不到 catalog 的临时不可用（如 provider 未配 key）会误降级——接受：LoadWarning 保留原值在 UnknownFields/metadata，reload 可恢复；降级只影响"路由到哪"，不影响功能可用性。

### D3: investigator 走 composition-root 接缝，不依赖 AgentRegistry

装配点（cmd/opskeeper/main.go investigator 构造处）读 persona 绑定：`AgentRegistry.ByName("incident-investigator")` → 取降级后的 Provider/Model → 注入 `investigator.Config`（新增 `Provider string`；`Model` 现有字段语义注释扩展为「装配时由 persona 绑定预填，空 = 全局默认」）。investigator 包零改动或仅注释/测试更新——决策 253 的窄端口保持。

- 备选：investigator 直接注入 AgentRegistry——引入编译期依赖，破坏 253；否决。
- 直聊会话不受影响（investigator 是独立服务，本就不走会话）。

### D4: TeamHarness override 放插件配置层，校验后透传、失败回落+事件

`plugin.yaml` 配置 schema 增加 `model_overrides: {<role>: provider/model}`（映射）；Manager 派发 Worker 的提示/配置组装点查表透传。宿主拒绝或解析失败 → Worker 以宿主默认运行 + 事件记录（role、override、reason）。不中断派发。

- 备选：把 override 写进 worker persona prompt——模型选择不是 prompt 语义，宿主不认 prompt 里的模型指令；否决。
- TeamHarness 是 Python 插件（adapters/qwenpaw），配置解析与注入在 plugin.py 侧；Go 侧 Manager 不感知。

### D5: routing source 枚举 + 结构化日志先行，ledger 后接

枚举 `persona-bound | inherited | default`。产出点：worker.go 覆盖决策处（spawn）、main.go investigator 装配处。ledger（ai-observability）落地前，标识进 slog 结构化字段（`routing_source`、`provider`、`model`、`persona`）；ledger 落地后同字段接入账本行。本 change 不定义表结构。

- 理由：避免本 change 被 ai-observability 的节奏阻塞；字段语义一次定对，接入是纯消费。

### D6: 直聊路径显式排除

kernelpath.go 的直聊装配（`stampToolContext` → `WithLLMChoice(req.Provider, req.Model)`）不改。spec 中以 Scenario 锁定「直聊用会话级选择」。理由：spawn 时人不在场，persona 绑定是更具体的意图；直聊时用户在场，显式选择是更具体的意图——同一个「更具体胜出」原则在两个场景各得其所。

## Risks / Trade-offs

- [persona 绑错模型导致诊断质量下降] → 文档给出角色推荐档位（investigator/reporter 轻档、critic/repairer 强档）；LoadWarning 与档案墙「跟随会话」让误配可见；D2 降级只处理「不存在」，不拦截「存在但弱」——质量责任在配置者。
- [Resolve 扫描顺序兜底仍可能多 provider 同名] → D1 两字段覆盖后此路径仅剩「只填 model」的旧配置；文档标注建议补 provider。
- [TeamHarness 宿主版本不支持注入] → override 是 opt-in 配置；宿主不认时回落事件可见，不破坏现状。
- [routing source 日志量] → 每次 spawn/后台诊断一条结构化日志，量级与现有 tool 审计同阶，无新增压测项。
- [UserAgent.Model 已有但前端表单可能未暴露] → 实现时核对 Agents 编辑表单，缺失则补 model/provider 输入（tasks 覆盖）。

## Migration Plan

1. 合入后默认行为完全不变（所有新字段空值 = 现状）。
2. 运维按角色逐步绑定：先 investigator（后台高频、成本大头）→ reporter → critic/specialist。
3. 观察结构化日志的 routing_source 分布确认生效。
4. ai-observability ledger 落地后接入 routing source 字段消费。
5. 回滚：清空绑定配置即回到现状；代码回滚无持久化迁移负担（UserAgent.Model 列已存在，Provider 列新增可空）。

## Open Questions

- ~~TeamHarness 宿主（AgentTeams/qwenpaw runtime）是否已有 per-agent 模型配置项可直接映射？~~ **已调研（task 3.1）**：qwenpaw 宿主无 per-agent 模型配置面——插件 API 只有 skill provider / prompt section / middleware，模型由宿主全局设置决定。因此按 D4 实现 `OPSKEEPER_MODEL_OVERRIDES` JSON env 映射 + worker/team prompt 注入 + 失败降级事件。
- `ThinkingLevel` 是否随 persona 绑定一并支持？（ModelSelection 已有该字段，本期不动，留待有真实需求时扩展）
