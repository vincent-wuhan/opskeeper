# Design: ai-observability

## Context

当前观测面全部面向主机维度（Prometheus / Loki / Tempo / Grafana + Monitor/Logs/Traces 页面）。AI 调用唯一的遥测点是 `core/manager/observability/otelgenai`：它装饰 `pigmodel.Completer`，把 provider/model、token 用量、cost_usd、消息/工具数写入 `gen_ai.chat` span——设计上只进 Tempo，采样与保留期都不受控，无法作为用量与成本的真相源。

其他既有资产：`core/domains/llmpig` 的供应商目录（settings 表，管理员编辑，发布进 PiG 运行时）；`core/manager/higress` 的网关控制面（consumer、限流、审计）；`runtimemgmt_*` 表族（task/attempt/checkpoint/lease 任务生命周期）；插件化六扩展点（tool/adapter/datasource/collector/provider/notifier，其中 collector 通道就绪尚无贡献）。

参考对象 magpie（Go，本地 AI Agent 网关）的可借鉴设计：每次调用一行的用量账本；requested→served→upstream 三级模型身份；`route_id` 串联 failover 多次尝试；耗时分解（ttft/own/queued/retried）；缓存 token 细分计价；会话身份显式传递、投影不持久化；供应商重命名保留历史归属。不照搬的部分：magpie 是单用户本地网关（JSONL 存储、极简鉴权），OpsKeeper 是多租户控制面（PostgreSQL、IAM、事件闭环）。

## Goals / Non-Goals

**Goals:**

- AI 用量与成本有持久化、可聚合、可关联的账本作为唯一真相源。
- 供应商、路由、会话、网关、算力成为一等观测对象，深度达到运营层（成本、预算、会话健康）。
- AI 观测与主机观测、事件闭环可双向关联（GPU 节点故障 → 会话影响；成本异常 → 告警/事件）。
- 不记录 prompt/completion 内容，与 otelgenai 的非敏感元数据原则一致。

**Non-Goals:**

- 不做 AI 网关本体（转发/协议转换仍归 Higress 与 PiG 运行时）。
- 不做请求内容审计、prompt 脱敏回放（属 DataGuard 与审计域——该域由 `ai-session-audit` change 承载：会话级逐轮转写 + 原始线上请求捕获（默认关、admin 开、TTL 清理），与本账本互补不重叠；两层数字同源（同一 ObserveUsage 观察点），口径分工见两 change 的 design 互引）。
- 不自建时序数据库；指标仍投给 Prometheus。
- 不迁移或重写 llmpig 目录与 PiG 运行时的模型配置。

## Decisions

### D1 账本存 PostgreSQL，不照搬 JSONL

新表 `ai_usage_records`（核心字段：ts、route_id、attempt、source、身份链 session_id/task_id/incident_id/user_id/agent_role/consumer_key、供应商链 provider_id/key 指纹/model_served、三级模型身份 model_requested/model_served/model_upstream、token 细分 input/output/cache_read/cache_write/reasoning、耗时分解 ttft_ms/total_ms/own_ms/queued_ms/retried、cost_reported_usd/cost_computed_usd/currency、status/error_class）。理由：需要与 runtimemgmt、incident、IAM 做 join 关联，JSONL 无权限模型也无事务。备选（事件表/时序库）被否：现有告警与查询面都长在 PostgreSQL 上。

写入放大用"内存缓冲 + 异步批量 flush + 失败降级到日志"控制；写入路径与 span 同点产生，保证两者可对齐（span_id 一并入账）。

### D2 双写入路径，PiG 内部流量先行

- **路径 A（内部）**：扩展 otelgenai 装饰器为"span + 账本"双写。理由：它已挂在 `pigmodel.Completer` 上，且读的是 PiG 真实产出的 reply（usage 不会与计费口径漂移）。不从 Tempo/Collector 抽 span 做账：span 面向诊断，有采样与短保留，账本要求完整可靠。
- **路径 B（网关）**：Higress 流量经 console 统计面或插件推送进入同一账本写入端口，source=`higress`，带 consumer/key 维度。具体协议（拉 vs 推）二期验证后定；一期以 source 字段预留。

### D3 会话投影不持久化，身份显式传递

会话列表与聚合（token/成本/轮次/模型分布/时长）从账本按 session_id 实时聚合，不建投影表——账本是唯一真相，投影会漂移。会话身份由调用方经 context/header 显式携带（内部流量从 chat session 上下文，网关流量从请求头或 consumer 归属），账本记录 session_id 缺失时归入 `unattributed`，**禁止**从 prompt 内容猜测归属（magpie 同款原则）。

### D4 成本双值并存：reported 为准，computed 补缺

账本同时存 `cost_reported_usd`（PiG `usage.Cost` / 网关上报）与 `cost_computed_usd`（OpsKeeper 价目表按 token 细分 × 单价 × 费率窗口倍率计算）。展示与预算聚合取 reported 优先、缺失回退 computed。价目表（`ai_price_tables`：provider/model/币种/各类 token 单价/分时段费率窗口/生效区间）支持手工维护与外部源导入；成本在写入时按**当时价目快照**算定，价目修订不重写历史。

### D5 供应商健康从账本聚合，v1 不做主动拨测

供应商健康（healthy/degraded/unreachable）= 账本滑动窗口内的错误率、P95 延迟、failover 率聚合，而非独立拨测链路。理由：账本流量即真实负载，拨测是第二套要维护的真相。路由观测复用 magpie 的 `route_id` 概念：一次逻辑请求的多次尝试共享 route_id，账本上可直接算出 failover 率与每次尝试的候选/选中/原因（`ai_routing_decisions`，v2 落表，v1 先记 attempt 序号）。

### D6 预算挂现有告警与审批闭环，不另起执行器

预算（`ai_budgets`：scope user/team/task/incident/consumer × 周期 daily/weekly/monthly × token/成本上限 × 动作 alert|block）。超限动作不新建拦截执行器：`alert` 直接作为新告警源进现有告警闭环；`block` 生成 proposal 走 HITL 审批（是否断流由人决定），与平台"变更必须审批"原则一致。

### D7 算力采集走 collector 扩展点，GPU 节点入设备拓扑

GPU 指标（利用率/显存/温度/功耗）由 Edge agent 经 collector 扩展点采集（DCGM exporter 或 NVML），按节点写入现有 Prometheus 栈，节点在设备拓扑上打 gpu 标签。workload 映射：runtimemgmt task → runtime → node 三级已在库，账本身份链里带 task_id，因此"GPU 节点 ↔ 受影响会话/任务"可在查询面 join 出来，不需要新存储。

### D8 指标是账本的投影，label 白名单控基数

写入账本的同时更新内存指标族（`ai_usage_tokens_total`、`ai_request_duration_seconds` 直方图、`ai_provider_health` 等），label 白名单：provider、model、source、consumer、status——**session_id/user_id 不进 label**（高基数），按会话/用户的查询走账本 API 而非 PromQL。

## Risks / Trade-offs

- [账本写入放大] → 异步批量、失败降级写日志不阻塞调用；账本设保留窗口与降采样归档策略（保留期数值见 Open Questions）。
- [Higress 统计能力依赖外部插件] → 一期只落内部 PiG 流量，网关路径二期以 source 字段预留，账本 schema 先行兼容。
- [价目表维护成本] → 支持外部源批量导入 + 手工覆盖；reported 值缺失才依赖 computed，降低价目不全的影响面。
- [高基数把 Prometheus 打爆] → label 白名单 + 账本 API 承担高基数查询。
- [双写不一致（span 有账无 / 账有 span 无）] → 同点双写 + span_id 入账，对账任务可检测。

## Migration Plan

1. 迁移只加新表（ai_usage_records / ai_price_tables / ai_budgets），无破坏性变更。
2. otelgenai 双写加配置开关（默认关），灰度开后观察写入量与查询面。
3. 回滚 = 关开关 + 停用新页面路由，账本表数据保留。

## Open Questions

- 账本热数据保留期（30/90 天？）与归档目标（对象存储 or 降采样表）。
- Higress AI 用量数据的具体接入协议：console API 拉取 vs 插件推送。
- `block` 级预算的动作语义：预审批模板（预算提案）还是每次超限即时提案。
- 费率窗口是否一期就做（magpie 的 Peak/分时段倍率对国内供应商场景是否常见）。
