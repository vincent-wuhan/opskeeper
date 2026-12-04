# agents-gallery Specification (Delta)

## MODIFIED Requirements

### Requirement: Agent 档案墙卡片网格
Agents 页 SHALL 以卡片网格呈现全部可用 persona:每卡包含 AgentAvatar、persona 名称、角色职责一句话说明、可用工具集标签(Chip)、最近关联事件;内置 11 个 persona MUST 全部展示。绑定模型的 persona 卡片 SHALL 额外呈现其 provider/model 标识;未绑定的 SHALL 呈现「跟随会话」中性文案,MUST NOT 编造或留空误导。

#### Scenario: 档案墙渲染
- **WHEN** 用户进入 Agents 页
- **THEN** 看到全部 persona 的卡片网格,每卡含头像、名称、职责说明、工具集与最近事件信息

#### Scenario: 模型绑定呈现
- **WHEN** persona 声明了 provider/model 绑定
- **THEN** 卡片展示该 provider/model;未绑定的 persona 卡片展示「跟随会话」

#### Scenario: 降级绑定如实呈现
- **WHEN** persona 的绑定因校验失败被降级为无绑定
- **THEN** 卡片按「跟随会话」呈现,MUST NOT 显示失效的绑定值
