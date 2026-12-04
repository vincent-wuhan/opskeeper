# ai-gateway-observability Specification

## ADDED Requirements

### Requirement: 网关 AI 流量按 consumer 维度入账
经 Higress 网关转发的 AI 流量 SHALL 进入统一账本（source=higress），并携带 consumer / key 维度，使网关侧用量可按 consumer 聚合。

#### Scenario: 网关流量出现在用量视图
- **WHEN** 运营人员按 consumer 维度过滤用量
- **THEN** 能看到该 consumer 经网关转发的调用量、token 与成本

### Requirement: 限流事件与配额水位可见
网关限流命中事件与各 consumer 的配额水位（RPM / 配额上限 / 已用）SHALL 在观测面可见。

#### Scenario: 限流命中可见
- **WHEN** 某 consumer 的请求被网关限流拦截
- **THEN** 观测面出现该 consumer 的限流事件记录，可按时间与 consumer 聚合

#### Scenario: 配额水位预警
- **WHEN** 某 consumer 用量接近其配额上限
- **THEN** 其水位状态在观测面呈现为预警态
