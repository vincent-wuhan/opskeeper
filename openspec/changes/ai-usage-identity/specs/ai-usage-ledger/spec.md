# ai-usage-ledger Specification (ai-usage-identity)

## ADDED Requirements

### Requirement: 身份链覆盖每个内置调用方

每个内置的 AI 模型调用方（chat、investigator、loop 各 phase、RCA、flow）SHALL 在
发起模型调用前，把其已知的身份链显式盖到调用的 context 上；调用方持有而未传递的
身份 MUST NOT 以 `unattributed` 或空值落账。调用方确实不具备的身份（如 investigator
与 loop 没有 chat session）仍按原规则记为 `unattributed` / 空。

身份链 MUST 只由调用方显式传递；系统 MUST NOT 从 prompt、回复或任何请求内容推断归属。

本 requirement 取代 `ai-observability` change 中「账本身份链强制且禁止猜测归属」一条：
那条写的是"SHALL 尽力携带"，没有调用方盖章时记为 `unattributed` 也合规，身份链因此
无法保证；本条把它收紧为"持有即必须传递"。两份 change 归档时 MUST 合并为同一条
requirement，以本条措辞为准。

#### Scenario: investigator 调用携带事件身份

- **WHEN** investigator 为事件 I 发起一次模型调用
- **THEN** 账本行的 `incident_id` 为 I、`agent_role` 为 investigator、`session_id` 为 `unattributed`（它没有 chat session）

#### Scenario: loop 各 phase 调用携带事件与 phase

- **WHEN** loop 的某个 phase 为事件 I 发起一次模型调用
- **THEN** 账本行的 `incident_id` 为 I、`agent_role` 为该 phase 名

#### Scenario: 调用方身份确实缺失

- **WHEN** 某调用方的 context 上没有任何身份
- **THEN** 账本行按原规则记录（`session_id` 为 `unattributed`，其余身份字段为空），系统不从内容补全

### Requirement: 账本来源标记反映真实调用方

账本行的 `source` SHALL 反映发起调用的真实来源；MUST NOT 把一类调用方记在另一类
调用方的名下。新增一类调用方时，其 `source` 取值 MUST 先登记到集中的来源词表，
未登记的取值 MUST 在测试期被发现，而不是等到账本数据已经写错之后。

#### Scenario: 非聊天调用不被标成聊天

- **WHEN** investigator、loop、RCA 或 flow 发起一次模型调用并落账
- **THEN** 账本行的 `source` 不是 chat

#### Scenario: 新调用方未登记来源

- **WHEN** 有代码试图以来源词表之外的取值构造账本行
- **THEN** 该取值在词表守卫测试中失败，不能进入生产写入路径

### Requirement: 聊天主路径的调用量进入账本

chat 主路径的模型调用 SHALL 写入账本，与其它调用方走同一套写入逻辑与同一份身份链；
记账 MUST NOT 改变对话的结果，记账失败 MUST NOT 使对话失败。

本 requirement 的具体范围（哪些调用计入、流式用量在何处结算）在 change 的 design
定稿后以补充 scenario 明确；在 design 定稿前，本 requirement 不构成已实现的声明。

#### Scenario: 记账失败不影响对话

- **WHEN** chat 的一次模型调用成功，而账本写入失败
- **THEN** 对话照常返回结果，失败被记录到日志与指标，不向用户报错
