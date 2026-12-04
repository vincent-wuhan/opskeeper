# ai-session-observability Specification

## ADDED Requirements

### Requirement: 会话视图从账本实时投影
会话列表与会话详情 SHALL 从 `ai_usage_records` 按 session_id 实时聚合计算，系统 MUST NOT 持久化会话投影表。

#### Scenario: 账本更新后视图即时反映
- **WHEN** 某会话产生一次新的模型调用并落账
- **THEN** 会话视图随后的查询能包含该调用的 token 与成本，无需任何投影同步动作

### Requirement: 按会话聚合运营指标
会话详情 SHALL 展示按会话聚合的 token 总量（含缓存细分）、成本（reported 优先、computed 回退）、轮次数、模型分布与活跃时长。

#### Scenario: 运营查看单会话成本
- **WHEN** 运营人员打开一个会话的详情视图
- **THEN** 能看到该会话累计成本、token 细分、按模型的调用分布与时间跨度

### Requirement: 会话身份由调用方显式传递
会话身份 SHALL 由调用方经 context 或请求头显式携带；`unattributed` 会话 MUST 作为独立分组可见，用于度量身份传递覆盖率。

#### Scenario: 未归属调用量可见
- **WHEN** 运营人员查看会话总览
- **THEN** `unattributed` 分组的调用量与占比单独可见，可用于发现未接身份传递的调用方
