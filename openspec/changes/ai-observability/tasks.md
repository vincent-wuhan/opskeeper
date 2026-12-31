# Tasks: ai-observability

按切片排序：账本是一切的地基，先内部流量后网关，观测面与治理随后，关联能力收口。每个切片独立可验证、可停。

## 1. 用量账本核心（内部流量先落账）

- [x] 1.1 新增 `ai_usage_records` 表迁移与 model（字段契约见 design D1），含 route_id/attempt/source/身份链/三级模型身份/token 细分/耗时分解/成本双值/span_id
- [x] 1.2 实现账本写入端口：内存缓冲 + 异步批量 flush + 失败降级写日志，配置开关默认关
- [x] 1.3 扩展 otelgenai 装饰器为 span + 账本双写，token/耗时读 PiG 真实 reply 口径，携带 span_id
- [x] 1.4 从调用 context 透传身份链（session_id/task_id/user_id/agent_role），缺失 session 归入 `unattributed`
- [x] 1.5 账本查询 API：按时间窗 + 身份链/供应商/模型/会话过滤与聚合
- [x] 1.6 账本对账任务：span 有账无 / 账有 span 无的差异检测

## 2. 会话运营视图

- [x] 2.1 会话聚合投影 API（token 细分/成本/轮次/模型分布/时长，实时计算不落表）
- [x] 2.2 控制台 AI 观测区新增会话列表与详情页（含 `unattributed` 分组占比）

## 3. 供应商与路由观测

- [x] 3.1 供应商健康聚合（滑动窗口错误率/P95 延迟/failover 率 → healthy/degraded/unreachable，状态转换留痕）
- [x] 3.2 route_id 生成与 failover 尝试链记录（attempt 序号 + 错误分类），failover 率可聚合
      2026-12-26：route_id 已由账本装饰器从 span trace id 铸（`otelgenai.client.go` 的 `newRouteID`）；补上「重试方为 attempt 定序」——`core/domain/usageroute.go` 新增 ctx 载体（`WithUsageRoute`/`WithUsageAttempt`，1-based ordinal，0=不在链中），`biz/loop/llm_caller.go` 的重试环每次调用前铸一次 route id 并盖 attempt（1、2…），`otelgenai` 装饰器优先读 ctx 上的 route/attempt、缺省回落 span trace id / 0。错误分类已有（`classifyError` → 五类）；failover 率聚合已有（`service/aiops/provider_health.go` 按 route 的 attempt 数算 `FailoverRate`）。测试：`TestUsageRouteRoundTrip` 等、`TestLedgerAttemptChainComesFromTheCallerThatRetries`、`TestCall_RetryStampsOneRouteAndOneBasedAttempts`。候选/选中明细表（`ai_routing_decisions`）按 D5 归 v2，不在本项。
- [x] 3.3 供应商观测页：耗时分解（ttft/own/queued/retried）、健康、限额水位
- [x] 3.4 供应商注册表读 llmpig 目录；目录删除/重命名后历史账本归属保持可读

## 4. 成本治理

- [x] 4.1 `ai_price_tables` 表 + 管理界面（provider/model/币种/各类 token 单价/费率窗口/生效区间）
- [x] 4.2 写入时价目快照计算 cost_computed_usd；展示与聚合取 reported 优先、computed 回退并标记来源
- [x] 4.3 `ai_budgets` 表 + 预算管理（scope × 周期 × token/成本上限）——#172
- [x] 4.4 预算超限 alert 动作接入现有告警闭环——#172
- [x] 4.5 预算 block 动作生成 proposal 走 HITL 审批——#172。~~拦截检查 `Allow` 尚未挂载~~ **已由 `ai-usage-identity` C 组挂载（#203，2026-12-24）**：`agentkernel.Budget.Gate` 在 kernel 每轮模型调用前查 `usagebudget.Allow`（scope 取自调用 ctx 的身份链），评估器 tick / 告警 / 提案 / 审批执行器 / 管理路由同步接线；端到端链（超限 → 提案 → 批准 → 拒绝）有真库测试钉住
- [x] 4.6 成本环比异常检测与异常告警（含突增倍数与主要贡献维度）
      2026-12-26：`biz/aiops/usageanomaly`——滚动窗口（默认 24h）成本 vs 前 7 日日均基线；基线>0、当前 ≥ 最小金额（默认 $1）、比值 ≥ 阈值（默认 2.0×）→ 经 `alert.Usecase.RecordFiring` 记 `ai_cost_anomaly`（按 UTC 日期去重；详情含突增倍数 + 主要贡献 model/session）。存储读侧 `UsageRecordRepo.CostWindow` / `TopCostContributors`（reported 优先/computed 回退，ModelServed 回落 ModelRequested）；`cmd/opskeeper/cost_anomaly_wiring.go` 装配循环（`OPSKEEPER_AI_COST_ANOMALY_INTERVAL`，默认 1h），挂在 main 的 budget 环旁。测试：detector 5 条 + store 2 条。
- [x] 4.7 成本看板：按团队/用户/任务/事件/供应商/模型/时间段聚合
      2026-12-26：后端——`UsageReport` 增 by_user / by_task / by_incident / by_consumer / by_time 五组（同一 `usageAcc` fold，key 空落 `unknown` 桶；`by_time` 按 UTC 小时、时序返回）；`GET /v1/aiops/usage` 响应直接携带（admin-only，查询时聚合 D3 无投影表）。团队不是账本列（见 model/aiops/budget.go），无团队维度。前端——`/admin/observability/cost`（CostDashboard：headline 四卡 + 七个维度表 + UTC 小时表 + truncated 提示；"无数据"口径同观测区），SPA 客户端 `getUsageCostReport`。测试：`TestBuildUsageReport_CostDimensions`。

## 5. 网关流量观测

- [x] 5.1 验证 Higress AI 用量数据面（console 统计 API 或插件），确定拉/推协议
      结论（2026-12-28 仓内实测）：**没有可拉的数据面，只有推**。证据三条——① 仓内 `cmd/higress-console` 是我们自研的 consumer-resolver 控制面（`GET /v1/consumers?apikey=`），不是 AI 网关的用量数据面，生产也未部署该容器；② `plugins/opskeeper-teamharness/examples/higress-setup.sh` 是向 AgentTeams 的 `setup-mcp-proxy.sh` 注册 MCP proxy 的 out-of-band 脚本，不经手用量；③ 全仓无 `source=higress` 的账本生产者（`UsageSourceHigress` 只是 model/service 的常量）。因此协议定为**推**：网关把每次结算的调用 POST 回 manager（5.2 落端点）。
- [x] 5.2 网关记录入账（source=higress，consumer/key 维度）
      2026-12-28：`POST /v1/aiops/usage/report`——网关侧上报端点。鉴权用独立服务 token `OPSKEEPER_GATEWAY_USAGE_TOKEN`（与 paperclip 只读 token 分开：那个买读、这个买写，泄露影响面不同），路径精确 + 恒时比较 + 仅 POST（core/base/pkg/auth/gateway.go）。写侧 `biz/aiops/usagereport`：校验（consumer 必填、无 token 不算花销、status 限 ok/error）、映射成账本行（**source 固定 higress，不让上报方自选**；无 session 落 unattributed；时间戳取上报方给的结算时间，缺失才用到达时间），经**同一条 usagewriter 队列**落库（一个 flush 路径、一份价目快照）。装配：ledger_completer 造 reporter → service.SetUsageReporter → handler 自动识别。测试：usagereport 6 条 + auth 2 条 + handler 3 条。
- [x] 5.3 限流命中事件与 consumer 配额水位接入观测面
      2026-12-26（分两半，各有着落）：**限流命中事件**——网关上报协议已能表达：`status=error` + `error_class=rate_limited` 即一条限流命中记录，账本按 error_class 聚合即是「按时间与 consumer 聚合的限流事件」。本次补两条校验规则让协议自洽：错误行必须带 error_class（观测面按它聚合，缺了就不可见）；rate_limited 行不得声明 tokens（被拒的调用没有花销，D4 的「无 token 无成本」规则）。**consumer 配额水位**——已由预算机制承载：`ai_budgets` scope=consumer 就是「配额上限 + 当前窗口已用」，Budgets 页已展示 used/limit 水位条与预警态（超限走 4.4 的 alert/block 闭环），无需第二套配额表。测试：usagereport 新增 2 条（限流行落账形状、错误行必须带 class、带 token 的限流行被拒）。

## 6. 算力观测

> **2026-12-30 显式延后（同 adapter-host-slice-s0 8.x 的处理方式）：6.1–6.4
> 全部依赖 NVIDIA GPU 硬件 / DCGM exporter / NVML——开发机（Apple Silicon）
> 与生产（8.130.126.29，lspci 无 NVIDIA 设备）均无 GPU，无法真实验证。
> Grafana 看板的算力水位面板已预留（8.2 的 DCGM 四面板）；接入条件 =
> 出现带 GPU 的节点。6.3 的告警闭环与 6.4 的 task→runtime→node 映射
> 本身已在库（告警走 7.1 的 metric_raw 闭环；三级映射 D7 注记在库），
> 缺的只是 GPU 指标源。

- [ ] 6.1 collector 扩展点接入 GPU 采集（DCGM 或 NVML：利用率/显存/温度/功耗，按节点）——**延后：需 GPU 硬件**
- [ ] 6.2 设备拓扑 GPU 节点标识与下钻——**延后：依赖 6.1 的 GPU 指标**
- [ ] 6.3 算力水位告警（阈值可配）接入告警闭环——**延后：依赖 6.1 的 GPU 指标**（闭环本身 7.1 已接，metric_raw 阈值规则机制在库）
- [ ] 6.4 task → runtime → node 映射查询：从算力告警下钻受影响任务与会话——**延后：依赖 6.3 的算力告警**（三级映射 runtimemgmt 表族已在库，D7）

## 7. 双维度关联与统一时间线

- [x] 7.1 AI 观测事件（供应商不可达/成本异常/会话失败率）作为新告警源接入事件闭环
      2026-12-26：三个源都经现有 alert 闭环（`alert.Usecase.RecordFiring` / `SystemResolveIncident`，无平行通道）——① 成本异常（4.6，`ai_cost_anomaly`）；② 供应商不可达（`biz/aiops/usagealert`：复用 service/aiops 的 ProviderHealth 分类与 StateSince 锚，unreachable 持续 ≥ 10m → `ai_provider_unreachable`，恢复时 SystemResolve）；③ 会话失败率（同包，30m 窗口 attempts ≥ 5 且失败率 ≥ 50% → `ai_session_failure_rate`，恢复即 resolve；`UsageRecordRepo.SessionFailures` 按 session 聚合、排除 unattributed）。装配：`cmd/opskeeper/ai_alert_wiring.go`（`OPSKEEPER_AI_ALERT_INTERVAL` 默认 5m），main 里 provider registry 接线后启动。测试：usagealert 4 条 + store 1 条。
- [x] 7.2 事件详情 AI 影响视图：时间窗 × 身份链查账本，失败率/延迟/成本对比基线
      2026-12-30：`AIImpactPanel`（web/src/pages/observability/）内嵌事件详情页 detail tab（AIInitialDiagnosisPanel 之后）——窗口口径 incident.fired_at → resolved_at（未解决则到当前）；数据 `GET /v1/aiops/usage?incident_id=&from=&to=`（后端零改动，1.5 读面已支持）；基线对比 = 等长前置窗（失败率差 pp、成本倍数；前置窗无用量显示"无基线数据"不造 0）；按模型分解 chips。延迟对比（延迟字段 7.2 提到）暂未入——账本 ttft/total 已有，如需"延迟对比基线"可在同面板加一行，非阻塞。
- [x] 7.3 统一时间线：主机事件与 AI 观测事件同轴对齐，支持按节点/供应商/会话关联
      2026-12-30：数据面零 schema 改动——7.1 起三个 AI 规则的告警就落在 alert_incidents 表，统一时间线 = 同一张表的 rule 维度（spec 的「不建平行通道」由结构保证）。service/alert 的 IncidentFilter 增 RuleKey（精确匹配），server GET /v1/alerts/incidents 增 rule_key 查询参数；前端 AIEventsTimeline 组件按 ai_ 前缀客户端过滤（新 AI 规则自动入列）。节点/供应商/会话关联：按节点走既有 alert 聚合组，供应商/会话经 UsageReport by_provider/by_consumer + incident_id 过滤（4.7/7.2 已落）。

## 8. 指标投影与收尾

- [x] 8.1 账本写入同步更新内存指标族（ai_usage_tokens_total / ai_request_duration_seconds / ai_provider_health），label 白名单控基数
      2026-12-26：`core/floor/prom/ai_metrics.go` 注册三族（`ai_usage_tokens_total{provider,model,source,consumer,status,direction}`、`ai_request_duration_seconds{provider,model,source,status}` 直方图、`ai_provider_health{provider,state}` 单状态 gauge——Set 前按 provider 清旧态）；`usagewriter.Config.Metrics` 回调在批次落库后逐行调用（`cmd/opskeeper/ledger_completer.go` 装配接 `prom.ObserveAIUsage`，model 取 ModelServed 回落 ModelRequested）；`service/aiops/provider_health.go` 在每次分类后 `prom.SetAIProviderHealth`。session_id/user_id/task_id 不进 label（D8）。测试：`ai_metrics_test.go` 3 条 + usagewriter `metrics_test.go` 2 条。
- [x] 8.2 Grafana 看板模板（供应商健康、用量成本、算力水位）
      2026-12-26：`ai-observability.json`（uid `opskeeper-ai-observability`）——用量与成本（tokens/cost 按 provider/source/direction、时长与请求）、供应商健康（`ai_provider_health` 状态、错误率、P95、按 provider/status 请求）、算力水位（DCGM `DCGM_FI_DEV_GPU_UTIL/FB_USED/GPU_TEMP/POWER_USAGE`，待 6.1 接 GPU collector）。落三处：deploy/grafana、deploy/install/grafana 的 provisioning/dashboards/json 与 `core/domains/biz/grafana/dashboards/`（内嵌、Grafana sync 推送）；dashboards_test 的 knownMetrics/ownedPrefixes 增 `ai_` 族。同时补 `ai_usage_cost_usd_total{provider,model,source,consumer,status}` 指标（reported 优先/computed 回退）供成本面板。
- [x] 8.3 账本保留窗口与降采样归档策略落地（依 Open Questions 结论）
      2026-12-30：决策——热数据保留 90 天（`OPSKEEPER_AI_USAGE_RETENTION_DAYS`，<=0 关闭），归档走**降采样日表** `ai_usage_daily`（day × provider × model × source × status：requests/errors/input/output/cost），不引对象存储（无需新基建、跟 aiops 表一起备份）。`UsageRecordRepo.RollupAndPrune`：只归档 cutoff 之前的**完整 UTC 日**，按日事务（聚合 upsert + 删热行同事务，重跑幂等）；`cmd/opskeeper/ledger_retention_wiring.go` 启动+每小时 sweep（与 dump sweeper 同形）。测试：`usage_retention_test.go` 2 条（完整日归档+幂等、未完整日保留）。
- [ ] 8.4 端到端验证：合成一次"GPU 节点退化 → 会话延迟/成本变化 → 告警与事件关联"的演示数据链路——**延后：依赖 6.x 的 GPU 指标源**（其余链路——账本、告警源、统一时间线、AI 影响视图——已分别在 4.6/7.1/7.2/7.3 落地，接入后即可串联）
