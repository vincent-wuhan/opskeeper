# ai-cost-governance Specification

## ADDED Requirements

### Requirement: 成本按写入时价目快照计算
系统 SHALL 在账本写入时按当时生效的价目快照计算 cost_computed_usd；价目表后续修订 MUST NOT 重写已落账的历史成本。

#### Scenario: 价目调整不影响历史
- **WHEN** 管理员修改某模型的单价后查看历史账单
- **THEN** 历史记录的 computed 成本保持写入时快照值，仅新记录采用新价

### Requirement: 成本取值 reported 优先、computed 回退
面向展示与预算聚合的成本 SHALL 优先取 cost_reported_usd（运行时或网关上报），缺失时回退 cost_computed_usd；两种取值来源 MUST 可区分。

#### Scenario: 自部署模型无上报成本
- **WHEN** 一次调用来自无成本上报能力的自部署模型
- **THEN** 该记录成本取价目表 computed 值，且标记取值来源为 computed

### Requirement: 预算超限接入现有闭环
预算（scope × 周期 × 上限）超限时，`alert` 动作 SHALL 作为新告警源进入现有告警闭环；`block` 动作 SHALL 生成 proposal 走 HITL 审批，MUST NOT 由观测层直接断流。

#### Scenario: 预算告警触发
- **WHEN** 某团队当月累计成本超过其月度预算阈值
- **THEN** 产生一条成本超限告警并进入现有告警处理流程

#### Scenario: 预算 block 动作走审批
- **WHEN** 某 scope 的 block 级预算被突破
- **THEN** 系统创建待审批 proposal 由人决定后续动作，而非自动拦截调用

### Requirement: 成本异常可检测
系统 SHALL 提供成本环比异常检测（如时段环比突增），异常结果 MUST 能作为告警进入闭环。

#### Scenario: 成本突增告警
- **WHEN** 某 scope 的日成本相对基线出现超阈值突增
- **THEN** 产生成本异常告警，详情含突增倍数与主要贡献模型/会话
