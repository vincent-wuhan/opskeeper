# role-model-routing Specification

## ADDED Requirements

### Requirement: persona 模型绑定的声明与校验

persona SHALL 支持在 frontmatter（`agents/*.md`）与自定义 persona（`UserAgent`）中声明可选的 `provider` 与 `model` 字段。两个字段均可独立为空；`model` 值 SHALL 为 provider 目录中已知的 slug 或 `provider/model` 复合形式。加载 persona 时，绑定值 MUST 经 ModelCatalog 校验：provider 未知或 model 不被该 provider 提供时，加载 SHALL 降级为「无绑定」（跟随默认）并产出 LoadWarning，MUST NOT 导致 persona 加载失败或 spawn 时才报错。

#### Scenario: frontmatter 声明 provider+model
- **WHEN** 一个 `agents/*.md` 的 frontmatter 含 `provider: deepseek` 与 `model: deepseek-chat`
- **THEN** 该 persona 加载后携带完整绑定，spawn 该 persona 的 worker 使用 deepseek/deepseek-chat

#### Scenario: 绑定未知 provider 降级
- **WHEN** persona frontmatter 声明了 `provider: nonexistent`
- **THEN** 该 persona 以「无绑定」加载并记录 LoadWarning（含 path 与原因），后续 spawn 跟随继承选择或全局默认，不产生 spawn 失败

#### Scenario: 自定义 persona CRUD 携带绑定
- **WHEN** 用户经 `/v1/agents/custom` 创建或编辑 persona 并填写 provider/model
- **THEN** 值持久化并在 registry Replace 后立即对后续 spawn 生效

### Requirement: spawn 路径的模型覆盖语义

worker spawn 时模型选择 SHALL 按「persona 显式绑定（provider+model）> 继承自 coordinator 的选择 > 全局默认」三级回落。persona 绑定了 provider+model 时 MUST 完整覆盖两者；仅绑定 model 时 provider 按现有 Resolve 规则解析。coordinator 直聊（用户在场）路径 MUST NOT 被 persona 绑定覆盖——会话级选择是用户在场时的意图表达。

#### Scenario: persona 绑定完整覆盖
- **WHEN** coordinator 以继承选择 `openai/gpt-4o` spawn 一个绑定 `deepseek/deepseek-chat` 的 persona
- **THEN** worker 使用 deepseek/deepseek-chat

#### Scenario: persona 无绑定时维持继承
- **WHEN** persona 未绑定模型，coordinator 继承选择为 `openai/gpt-4o`
- **THEN** worker 使用 openai/gpt-4o（现状行为不变）

#### Scenario: 直聊路径不受影响
- **WHEN** 用户在会话中选择模型 X 并直接与 persona Y 对话（非 spawn）
- **THEN** 该会话使用模型 X，即使 persona Y 有自己的绑定

### Requirement: 后台诊断角色的模型决策接缝

告警驱动的后台诊断（investigator）SHALL 在装配点（composition root）读取 `incident-investigator` persona 的模型绑定并注入其配置。persona 不存在或无绑定时 MUST 保持现状（空 = 全局默认）。investigator 域本身 SHALL 维持其窄端口依赖，MUST NOT 引入对 AgentRegistry 的编译期依赖。

#### Scenario: investigator 跟随 persona 绑定
- **WHEN** `incident-investigator` persona 绑定了 `deepseek/deepseek-chat` 且 investigator 装配时读取该绑定
- **THEN** 后台诊断的 LLM 调用使用 deepseek/deepseek-chat

#### Scenario: investigator 无绑定回落默认
- **WHEN** persona 不存在或无绑定
- **THEN** investigator 的模型配置为空，LLM 调用跟随全局默认（现状行为不变）

### Requirement: TeamHarness per-worker 模型覆盖

TeamHarness 插件 SHALL 支持可选的 per-worker 模型覆盖映射（角色名 → provider/model），Manager 派发 Worker 时校验并透传。宿主环境拒绝或无法解析覆盖值时，Worker MUST 回落宿主默认模型并记录一条事件（含角色名与覆盖值），MUST NOT 因覆盖失败而中断派发。未配置映射时行为 MUST 与现状一致。

#### Scenario: 配置覆盖后派发生效
- **WHEN** 插件配置了 `incident-investigator → deepseek/deepseek-chat` 且 Manager 派发该角色
- **THEN** 该 Worker 以 deepseek/deepseek-chat 运行

#### Scenario: 覆盖值不被宿主识别时回落
- **WHEN** 宿主环境无法解析覆盖的模型名
- **THEN** Worker 以宿主默认模型运行，并产出一条回落事件（不中断任务）

#### Scenario: 未配置时行为不变
- **WHEN** 插件未配置任何覆盖映射
- **THEN** Worker 模型由宿主环境决定，与现状一致

### Requirement: 模型决策来源的可观测性接缝

spawn 与后台装配点 SHALL 产出模型决策来源标识（`routing source`）：`persona-bound`（persona 显式绑定生效）、`inherited`（继承 coordinator 选择）、`default`（全局默认回落）。标识 MUST 随调用的身份信息一并产出，供 usage ledger（ai-observability）接入；ledger 未落地时标识 MUST 至少出现在结构化日志中。

#### Scenario: persona 绑定生效时产出标识
- **WHEN** 一个 worker 调用因 persona 绑定而使用 deepseek/deepseek-chat
- **THEN** 该次调用产出 `persona-bound` 标识及实际 provider/model

#### Scenario: 默认回落时产出标识
- **WHEN** persona 无绑定且无继承选择，调用使用全局默认
- **THEN** 该次调用产出 `default` 标识及实际 provider/model
