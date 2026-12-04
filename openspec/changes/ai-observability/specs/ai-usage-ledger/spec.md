# ai-usage-ledger Specification

## ADDED Requirements

### Requirement: 每次 AI 调用落一行持久化账本记录
系统 SHALL 为每次 AI 模型调用写入一行 `ai_usage_records` 记录，MUST 包含：时间戳、route_id、attempt 序号、source、模型三级身份（model_requested / model_served / model_upstream）、token 细分（input / output / cache_read / cache_write / reasoning）、耗时分解（ttft_ms / total_ms / own_ms / queued_ms / retried）、成本双值（cost_reported_usd / cost_computed_usd）、状态与错误分类。

#### Scenario: PiG 模型调用完成
- **WHEN** 一次经由 PiG 运行时发起的模型调用完成（成功或失败）
- **THEN** 账本写入一行 source=pig 的记录，token 与耗时字段与实际回复的 usage 口径一致，并携带关联 span 的 span_id

#### Scenario: 上游经聚合器转发
- **WHEN** 一次调用的供应商为聚合器且能识别背后的真实上游
- **THEN** 记录中 model_served 与 model_upstream 分别反映聚合器应答模型与真实上游模型，无法识别时 model_upstream 留空

### Requirement: 账本身份链强制且禁止猜测归属
每条账本记录 SHALL 尽力携带身份链（session_id / task_id / incident_id / user_id / agent_role / consumer_key）；无法确定 session 归属时 MUST 归入 `unattributed`，系统 MUST NOT 从 prompt 或回复内容推断会话归属。

#### Scenario: 缺失会话身份
- **WHEN** 一次调用的 context 中没有显式 session_id
- **THEN** 记录 session 归属为 `unattributed`，而非依据消息内容猜测

#### Scenario: 任务内调用关联
- **WHEN** 调用发生在 runtimemgmt 任务执行过程中
- **THEN** 记录携带该 task_id，可按任务聚合用量

### Requirement: 账本不落敏感内容
账本及其投影 MUST NOT 存储 prompt、completion、工具入参出参等请求内容，仅存计数与元数据；供应商密钥 MUST 以指纹形式记录。

#### Scenario: 账本行内容审查
- **WHEN** 任一账本记录被持久化
- **THEN** 该记录不包含任何请求或回复文本内容，密钥字段为指纹而非明文

### Requirement: 网关流量与内部流量同账本
经网关（Higress）转发的 AI 流量 SHALL 写入同一账本，source 标记为 `higress`，并携带 consumer / key 维度；账本 schema MUST 在一期即兼容两种 source，即使网关接入在后续切片交付。

#### Scenario: 网关记录入账
- **WHEN** 一条经网关转发的 AI 调用记录被接入
- **THEN** 它与内部流量落在同一 `ai_usage_records` 表，且 consumer_key 维度可查询
