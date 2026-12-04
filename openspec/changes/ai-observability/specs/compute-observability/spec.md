# compute-observability Specification

## ADDED Requirements

### Requirement: GPU 节点指标按节点采集
系统 SHALL 经 collector 扩展点采集 GPU 节点指标（利用率、显存、温度、功耗），指标按节点标识写入现有 Prometheus 栈，MUST NOT 引入独立时序存储。

#### Scenario: GPU 指标可查询
- **WHEN** 某带 GPU 的节点完成纳管且采集器就绪
- **THEN** 其 GPU 利用率与显存指标可在现有指标查询面按节点检索

### Requirement: 算力节点进入设备拓扑
GPU 节点 SHALL 在设备拓扑中以算力标签呈现，与主机维度观测共用同一节点身份。

#### Scenario: 拓扑识别算力节点
- **WHEN** 某节点上报 GPU 能力
- **THEN** 设备拓扑中该节点带算力标识，可从拓扑下钻其 GPU 指标

### Requirement: 算力水位与 workload 关联
系统 SHALL 支持算力水位告警（利用率/显存/温度阈值），并 SHALL 能经 runtimemgmt 的 task → runtime → node 映射回答"该节点上受影响的 AI 任务与会话"。

#### Scenario: GPU 显存告警并下钻
- **WHEN** 某 GPU 节点显存水位越过告警阈值
- **THEN** 产生算力告警，且能从该告警下钻列出当时调度在该节点的任务与关联会话

#### Scenario: 节点退化影响会话可见
- **WHEN** 某 GPU 节点发生故障事件
- **THEN** 在统一时间线上可对齐该时段内相关会话的延迟与失败率变化
