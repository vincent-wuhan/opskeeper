# ai-incident-correlation Specification

## ADDED Requirements

### Requirement: AI 观测事件进入事件闭环
供应商不可达、成本异常、会话失败率异常等 AI 观测事件 SHALL 能作为告警源进入现有事件闭环（降噪、调查、审批、恢复），MUST NOT 建立平行的 AI 事件处理通道。

#### Scenario: 供应商故障生成事件
- **WHEN** 某供应商健康状态转为 unreachable 且持续超过阈值时长
- **THEN** 产生一条 AI 供应商故障告警，按现有闭环流程分派处理

### Requirement: Incident 详情可下钻 AI 影响
事件详情 SHALL 提供按时间窗与身份链（session / task / consumer）对账本的关联查询，展示该事件期间受影响的会话、调用量与成本变化。

#### Scenario: 事件期间成本影响评估
- **WHEN** 调查员在事件详情打开 AI 影响视图
- **THEN** 能看到事件时间窗内相关调用的失败率、延迟与成本对比基线的变化

### Requirement: 双维度事件统一时间线
AI 观测事件与主机维度事件 SHALL 能以统一时间线呈现，支持按时间窗与关联对象（节点、供应商、会话）对齐排查。

#### Scenario: 跨维度根因对齐
- **WHEN** 调查员在统一时间线上同时开启主机事件与 AI 观测事件
- **THEN** GPU 节点告警与同时段会话延迟飙升在同一时间轴上对齐可见
