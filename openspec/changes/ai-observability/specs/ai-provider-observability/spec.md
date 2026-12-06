# ai-provider-observability Specification

## ADDED Requirements

### Requirement: 供应商健康从账本聚合
系统 SHALL 基于账本滑动窗口聚合每个供应商的健康状态（healthy / degraded / unreachable），聚合维度 MUST 至少包含错误率、P95 延迟与 failover 率；健康视图 MUST NOT 依赖独立拨测作为唯一来源。

#### Scenario: 供应商错误率飙升
- **WHEN** 某供应商在滑动窗口内的失败请求占比超过降级阈值
- **THEN** 其健康状态展示为 degraded，并可见错误分类分布

#### Scenario: 供应商恢复
- **WHEN** 某供应商在滑动窗口内的错误率回落到健康阈值以下
- **THEN** 其健康状态回到 healthy，且状态转换留有时间记录

### Requirement: 耗时分解定位慢点
供应商观测面 SHALL 展示每次调用与聚合层面的耗时分解（ttft_ms / total_ms / own_ms / queued_ms / retried），使"慢在网关/排队/上游"可区分。

#### Scenario: 延迟突增定位
- **WHEN** 某供应商的 P95 total_ms 相比基线突增
- **THEN** 观测面能展示该时段 ttft 与 own、queued 分量的对比，指示延迟来源

### Requirement: 路由尝试以 route_id 串联
一次逻辑请求的多次 failover 尝试 SHALL 共享同一 route_id 并以 attempt 序号区分；系统 MUST 能按 route_id 还原完整尝试链（候选、选中、失败原因分类）。

#### Scenario: 故障转移发生
- **WHEN** 一次请求在供应商 A 失败后切换到供应商 B 成功
- **THEN** 两条账本记录共享同一 route_id，attempt 分别为 1 和 2，供应商 failover 率可聚合

### Requirement: 供应商注册表以现有目录为准且历史归属稳定
供应商观测的注册表 SHALL 读取 llmpig 供应商目录作为唯一权威来源，MUST NOT 建立第二套可写的供应商注册表；供应商在目录中被重命名或删除后，历史账本行的归属 MUST 保持可读。

#### Scenario: 目录中供应商被删除
- **WHEN** 管理员删除一个已有历史用量的供应商
- **THEN** 历史账本记录仍按原 provider_id 聚合展示，不丢失、不重写
