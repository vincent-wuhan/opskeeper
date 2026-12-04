# Proposal: ai-observability

## Why

OpsKeeper 的观测能力目前只有主机维度：Prometheus 指标、Loki 日志、Tempo 链路与 Grafana 看板全部面向设备与进程；AI 调用遥测（otelgenai）只写入 trace，用完即弃，无法聚合。随着 AI 运行环境成为被运维的对象，算力、路由等 IaaS 设施与供应商、会话、成本等运营层维度必须成为一等观测对象，否则"GPU 节点退化导致会话成本突增"这类跨维度根因在当前平台上不可见。

## What Changes

1. **建立持久化 AI 用量账本（usage ledger）**。每次 AI 调用落一行记录：身份链（session / task / incident / user / gateway consumer）、三级模型身份（requested → served → upstream）、token 细分（input / output / cache_read / cache_write / reasoning）、耗时分解（ttft / total / own / queued / retried）与成本。账本为用量真相源，指标与面板是它的投影。借鉴 magpie：`route_id` 串联一次逻辑请求的多次 failover 尝试；记录 prompt 内容本身被 DataGuard 排除。
2. **供应商与路由观测**。供应商健康状态（基于账本聚合而非独立拨测）、延迟分解、failover 率、限额水位（RPM / 并发 / 额度）、路由决策 trail（路由组、亲和命中、降级原因）。
3. **会话运营视图**。会话从账本实时投影（不持久化投影表），会话身份由调用方显式传递、拒绝从 prompt 猜测；按会话聚合 token、成本、轮次、模型分布、时长。
4. **成本治理**。价目表（按供应商/模型，含分时段费率窗口）、预算与限额（按用户/团队/任务/事件多档周期）、成本异常告警接入现有告警闭环。
5. **网关流量观测**。Higress 网关的 AI 流量按 consumer / key 维度入账，限流事件与配额水位可见。
6. **算力观测**。GPU/算力节点成为一等观测对象：利用率、显存、温度、功耗按节点采集，并与运行时 workload（PiG 进程、任务）建立映射。
7. **双维度关联**。AI 观测事件（供应商故障、成本异常、会话失败率）可生成事件进入现有 incident 闭环；incident 详情可下钻受影响的会话与成本；GPU 节点事件与会话延迟/成本指标在同一条时间线上对齐。

## Capabilities

### New Capabilities

- `ai-usage-ledger`: AI 用量账本——每次调用一行的持久化记录模型、写入路径（otelgenai 装饰器与网关接入）、字段契约与查询面。
- `ai-provider-observability`: 供应商与路由观测——健康状态、延迟分解、failover、限额水位、路由决策 trail。
- `ai-session-observability`: 会话运营视图——会话身份契约、账本实时投影、按会话聚合的 token/成本/轮次。
- `ai-cost-governance`: 成本治理——价目表与费率窗口、预算限额、成本异常告警。
- `ai-gateway-observability`: 网关流量观测——Higress 流量入账、consumer/key 维度用量与限流事件。
- `compute-observability`: 算力观测——GPU 节点指标采集、workload 映射、算力水位告警。
- `ai-incident-correlation`: 双维度关联——AI 观测事件进 incident 闭环、incident 下钻 AI 影响、统一时间线。

### Modified Capabilities

（无——现有 specs 的需求不变；本变更全部为新增能力。）

## Impact

- **core/manager/observability**：otelgenai 装饰器从"只写 span"扩展为"span + 账本写入"。
- **core/manager/higress**：网关流量接入账本，consumer/限流数据进入观测面。
- **core/domains/llmpig**：供应商目录作为 provider 观测的注册表读取源（不改写路径）。
- **core/manager/model**：新增 ai_usage_records、ai_price_tables、ai_budgets 等表与迁移。
- **core/floor/prom**：新增 ai_gateway_* / compute_* 指标族。
- **web/**：控制台新增 AI 观测区（会话、供应商、用量成本、算力）。
- **deploy/**：GPU 指标采集（DCGM 或 node-exporter 扩展）部署资产。
- **既有告警闭环**：成本异常、供应商故障作为新告警源接入。
