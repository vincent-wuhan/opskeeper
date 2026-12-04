# Proposal: ai-session-audit

## Why

会话级 AI 调用审计目前做不到"逐步时间线"粒度。对照目标形态（一次会话 = 一条瀑布时间线：每次 LLM 轮次与工具调用各占一行，逐轮 token/耗时/缓存命中可见，原始线上请求可展开，子代理可下钻），现状的数据缺口有四块：

1. **逐轮 usage 只有半张脸**。`chat_messages` 每条 assistant 行只落 `prompt_tokens`/`completion_tokens`（core/manager/biz/aiops/agent/agent.go:431-432），PiG 实际观察到的 `CacheRead/CacheWrite/ReportedTotal/CostUSD`（ports.TranscriptUsage，ports/agent.go:141-158）在落库时丢弃——历史会话无法回答"缓存省了多少"。
2. **LLM 轮次没有延迟与请求标识**。工具调用有 StartedAt/EndedAt（chat_tool_calls），assistant 行只有 CreatedAt；provider 的 request id 不透出不落盘，故障排查无法与供应商侧日志对齐。
3. **原始线上请求没有捕获**。发到 provider 的最终 wire payload（消息 + 工具 schema + 参数）不可回放；`LLMContextSnapshot` 只存 sha256 + counts（chatdiagnose/service.go:1082，Day-5 schema 欠账）。转写可从库重建，但"当时真正发了什么字节"没有真相。
4. **没有审计视图**。后端有 ListMessages，前端 ChatThread.tsx 是消息流不是时间线；子代理树（chat_sessions.parent_session_id，model/aiops/model.go:55）有数据无 UI。

与 `ai-observability` 的分工：那是一个**计费账本**（Completer 级、全调用方、成本真相），回答"花了多少钱、供应商健康如何"；本 change 是**会话审计面**（session 级、逐轮转写 + 请求保真），回答"这一轮到底发生了什么"。两层数字同源（同一个 `ObserveUsage` 观察点），语义不同不合并。ai-observability design.md 明确把请求内容审计列为 Non-Goal——本 change 在审计域补位，不与账本重叠。

## What Changes

1. **逐轮 usage 细分落库**：`chat_messages` assistant 行新增 `cache_read_tokens` / `cache_write_tokens` / `reported_total_tokens` / `cost_usd` / `duration_ms` / `request_id` 列；写入点在 agent.go 既有 turnUsage 处（数据已在手，纯加列）。现有的 `usageDTOOf` 折叠语义（http.go:902，给上下文用量条用）不变——审计视图读未折叠列。
2. **原始请求捕获（默认关）**：pigai 客户层加可选 dump hook，把每次 LLM 调用的最终 wire payload 落 `ai_call_dumps` 表：≤64KB 内联 JSONB、超限 OSS offload（复用 loop_contract 既有模式，model/loop/event_log.go:187-194），TTL 默认 7 天，feature flag 默认关、开启需 admin。dump 含 prompt 内容，属审计域，读取权限与审计日志同级。
3. **Trace 查询 API**：`GET /v1/aiops/chat/sessions/:id/trace` 一次返回时间线全量（逐轮 usage/延迟/模型 + 工具调用 + 聚合 + 子代理列表）；`GET .../trace/dumps/:message_id` 取回原始请求。
4. **控制台 Trace 视图**：会话详情新增时间线（瀑布 + 逐轮 token 曲线 + 缓存命中率头部 + 原始请求抽屉 + 子代理下钻链接）。

不做的事：计费账本 / 价目 / 预算（ai-observability 管）；跨会话 prompt 全文检索；转写内容修改回放； investigator / loop 路径的 dump（一期只覆盖 chat 会话，表结构预留 source 字段）。

## Capabilities

### New Capabilities

- `ai-session-audit`: 会话级调用审计——逐轮 usage 细分与 LLM 轮次元数据的持久化契约、原始请求捕获的开关/存储/TTL 契约、时间线查询 API 契约、控制台审计视图呈现要求、子代理树下钻。

### Modified Capabilities

（无——chat 消息/工具调用既有查询面的行为不变，新增列均为可空加法。）

## Impact

- **core/manager/model/aiops**：Message 结构加列（可空，向后兼容）。
- **core/manager/data/aiops/store**：AutoMigrate 覆盖新列；新增 ai_call_dumps 迁移。
- **core/manager/biz/aiops/agent**：assistant 行写入路径补 usage 细分 + 调用前后打点。
- **core/pig/pigai**：可选 dump hook（序列化点挂钩，本仓库内模块，无外部依赖风险）。
- **core/manager/model + data**（新表）：ai_call_dumps model + store + TTL 清理。
- **core/manager/server/aiops/http.go**：trace 两个只读端点 + admin/flag 门禁。
- **web/src**：新增 Trace 视图组件与 ChatThread 入口链接。

依赖关系：无对其他 change 的阻塞依赖。`ai-observability` 落地 ai_usage_records 后，trace API 的 aggregates 可切换为账本投影（design D7 预留），一期不等待。
