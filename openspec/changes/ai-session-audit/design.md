# Design: ai-session-audit

## Context

目标形态（对照参考截图）：一次会话可展开为逐步时间线——每步显示角色（LLM 轮次 / 工具调用）、名称、逐项 token 消耗、耗时；头部显示会话聚合（轮次数、调用次数、总 token、缓存命中率、总耗时）；右侧抽屉可查看某次调用的原始线上请求（方法、URL、请求体）；子代理任务可点开下钻其内部时间线。

已有资产（调查确认）：
- `chat_tool_calls`：每工具一行，StartedAt/EndedAt/Status/Error/ArgsJSON/ResultJSON/LLMCallID（model/aiops/model.go:143-163）——工具侧粒度已够。
- `chat_messages` assistant 行：PromptTokens/CompletionTokens/Model 已落（agent/agent.go:426-434）；PiG 的 `ObserveUsage()` 返回 Input/Output/CacheRead/CacheWrite/TotalTokens/Cost（pigmodel/chat.go:389-397），`ports.TranscriptUsage` 六字段 + `Billed()` 语义齐备（ports/agent.go:141-206）。
- 线上帧 `wire.UsageFrame` 已带 cache 拆分与 CostUSD（core/wire/events.go:118-133）——线上已展示，历史没有。
- `chat_sessions.ParentSessionID`（model/aiops/model.go:55）+ worker 独立 session（chatruntime/worker.go:965）——子代理树数据链已通。
- otelgenai 装饰器（observability/otelgenai/client.go）挂在 `pigmodel.Completer` 上，是"读 PiG 真实 reply"的既有范本。
- loop 侧 `llm_caller.CallOut` 已有 TokensIn/TokensOut/CostUSD/LatencyMs（loop/llm_caller.go:107-124）——chat 侧对齐对象。
- loop_contract 的 64KB 内联 + OSS offload 存储模式（model/loop/event_log.go:187-194）。
- pigai 模块在本仓库（core/pig/pigai），可加 hook 不动上游依赖。
- AutoMigrate 迁移模式（data/aiops/store/migrate.go）；每列可空加法不需数据回填。

## Goals / Non-Goals

**Goals:**
- 历史会话可逐轮回答：这轮用了多少 token（含缓存拆分）、多贵、多慢、什么模型、provider 是否给了 request id。
- 开关开启时，每次 LLM 调用的最终 wire payload 可精确回放。
- 一个 API 拿到整条时间线；前端一次渲染瀑布 + 曲线 + 抽屉。
- 子代理从父会话时间线一键下钻。

**Non-Goals:**
- 计费/预算/价目（ai-observability 域）。
- 跨会话内容检索；dump 内容的全文索引。
- investigator / loop / TeamHarness 路径的 dump（表带 source 预留，二期接入）。
- 修改既有 SSE 帧语义（wire 契约不动）。

## Decisions

### D1 usage 细分落 chat_messages 行，不建新表

assistant 行直接加五列：`cache_read_tokens`、`cache_write_tokens`、`reported_total_tokens`、`cost_usd`（float）、`duration_ms`（int），外加 `request_id`（varchar 128，可空）。理由：usage 是 assistant 行的固有属性（一行 = 一次 LLM 调用），join 新表只会让最简单的查询变两步；列全可空，旧行 NULL = "当时没记"，符合账本"零是诚实的"既有原则（pigmodel/chat.go:366-371 注释）。备选（独立 per-turn 表）被否：没有一行多调用的情况——一轮 ReAct 恰好一次 Completer 调用。

`request_id` 来源：pigai 响应头/响应体里的 provider request id（OpenAI 兼容系 `x-request-id` 或响应体 id 字段），在 pigai 客户端读出后经 AssistantMessage 附加字段透出；provider 未给时留空，不猜测。pigai 是本仓库模块，加可选观察字段无外部依赖影响。

### D2 LLM 轮次耗时在调用点两端打点

`agent.go` 的 Completer 调用区间（现 395-411 行一带）用 `time.Since` 记 duration_ms 与 turnUsage 同行落库。与 loop 的 LatencyMs 口径一致（call start → reply settled）。不做 ttft 拆分（流式首 token 时间一期不做，列不预留——加列是可逆的，先不背空列）。

### D3 原始请求捕获：序列化点 hook + 独立表 + 大额内联 + TTL

- **捕获点**：pigai 客户端在"最终 wire payload 组装完成、即将发送"处调用可选 `DumpHook func(ctx, DumpMeta, payload []byte)`。挂在序列化点而非调用方，保证与真实发送字节零漂移（otelgenai 同款"读真实产物"原则）。hook 为 nil 时零开销。已有先例：registry 的 `WithCallObserver`（pigmodel/registry.go:60-68）证明"registry 级观察钩子"是本仓库认可的模式，dump hook 沿同一风格挂在 registry option 上。
- **存储**：新表 `ai_call_dumps`（id、source=`chat`、session_id、message_id FK、ts、provider、model、transport_meta（URL/状态码/耗时/错误）、payload_bytes、payload_sha256、storage 状态、expires_at）。**修正（2026-12-02）**：仓库没有通用对象存储客户端——loop 的 `storage_backend=oss` 只是 model 层预留常量，repo 层并未实现上传。一期改为大额内联：payload 完整内联存储（TEXT/JSONB），上限 1MB；超限只留元数据 + sha256 + `truncated` 标记（可审计"有一条超大调用"但不回放全文）。`storage_backend` 字段预留，待仓库落地对象存储客户端后二阶段切换。
- **开关**：feature flag `ai_call_dump_enabled`，默认**关**；开启是 admin 动作。dump 含 prompt 全文（含脱敏前的工具结果），读取端点要求 admin 角色 + 每次读取写审计日志。
- **TTL**：默认 7 天，后台清理任务复用现有定时任务框架；关闭开关时已落数据按 TTL 自然过期。

备选（dump 内联进 chat_messages）被否：行会膨胀到拖慢 ListMessages 主查询；审计载荷与转写表分表是权限边界（dump 表可单独收紧）。

### D4 Trace API：一个聚合端点 + 一个 dump 端点

- `GET /v1/aiops/chat/sessions/:id/trace` → `{turns:[{seq, message_id, role, model, tokens{input,output,cache_read,cache_write,reported_total}, cost_usd, duration_ms, started_at, request_id, tool_calls:[{id,name,status,duration_ms,error}]}], tools:[...], aggregates:{turns, llm_calls, tool_calls, tokens_total{...}, cache_hit_ratio, cost_total, wall_ms}, children:[{session_id, agent, title, status}], capabilities:{dump_enabled, can_read_dump}}`。`capabilities` 让前端不猜权限/开关：dump 抽屉入口只在 `can_read_dump=true` 时渲染（spec 的"开关关闭时入口隐藏"由此驱动）。
- 聚合在查询时计算（与 ai-observability D3"投影不持久化"同原则）；`cache_hit_ratio = cache_read / (input + cache_read + cache_write)`，无缓存数据（全 NULL）时字段缺省不造 0%。
- 权限沿既有 session 所有权检查（owner 或 admin）；dump 端点额外要求 admin + flag 开 + 写审计日志。
- 子代理 children 直接查 `chat_sessions.parent_session_id = :id`，嵌套一层；更深层级由前端递归下钻（每层一次请求，不一次性回全树）。

### D5 前端：Trace 视图是新组件，不是改造 ChatThread

新 `SessionTrace.tsx`（时间线瀑布 + 逐轮 token 条 + 头部聚合 + dump 抽屉），ChatThread 加"审计视图"入口按钮。理由：ChatThread 是消息流语义（气泡、流式渲染），硬塞时间线会互相拖累；两视图共享同一数据源端点。缓存命中率只在头部聚合展示；逐轮条形按 billed tokens 着色（cache_read/write/input/output 四段堆叠）。

### D6 与 ai-observability 的接缝

一期 trace API 的 aggregates 从 chat_messages 现算。ai_usage_records 落地后（其 tasks 1.5/2.1），aggregates 可切换为账本查询——接口形状不变，实现替换。两者数字同源（同一 ObserveUsage 观察点），不会出现两套真相；口径差异（usageDTOOf 的折叠语义 vs 审计未折叠列）已在两 change 各自 design 中显式声明。

**分工互引（5.1）**：`ai-observability` 是**计费账本**——Completer 级、全调用方（chat/loop/investigator/网关）、成本真相源，回答"花了多少钱、供应商健康如何"；本 change 是**会话审计面**——session 级、逐轮转写 + 原始请求保真（dump 默认关、admin 开、TTL 清理、读取留痕），回答"这一轮到底发生了什么"。职责边界：账本不碰 prompt 内容（其 Non-Goal 明言）；审计面不做计费聚合与预算。同一调用的 token 数字两处一致（同源），展示语义不同——账本折叠 cache 进计费口径，审计面拆开五段供逐轮对账。

## Risks / Trade-offs

- [dump 表膨胀 / 含敏感内容] → 默认关 + admin 开 + TTL 7 天 + 读取审计；payload 超限 offload 不进主库行。
- [pigai hook 改动波及所有调用方] → hook 为 nil 零分支开销；不传 hook 的路径字节级不变（测试锁定）。
- [逐轮列与线上 UsageFrame 口径漂移] → 同一 TranscriptUsage 结构体两处消费，字段一一对应；测试断言落库值 == 帧值。
- [旧行 NULL 造成的"命中率缺失"] → 前端显式"无数据"态，不显示 0%。
- [LLM 轮次打点遗漏错误路径] → 打点覆盖 err 返回分支（失败轮次也有 duration 与 status）。

## Migration Plan

1. AutoMigrate 加列/加表（全可空/带默认），启动即生效，无回填。
2. usage 细分写入随代码上线立即生效（旧行 NULL）。
3. dump 捕获默认关；开启 = admin 设置 flag。
4. 回滚 = 关 flag + 停用前端路由；新列数据保留无害。

## Open Questions

- request_id 在部分国内供应商（DeepSeek/GLM/MiniMax）响应中的确切字段名，实现时按 pigai 现有 provider 适配层逐个确认。
- dump 是否需要"仅捕获失败调用"的窄模式（成本更低但失去全量回放能力），一期先全量+TTL，看量再定。

## 已验证发现（5.2 进程级演示，2026-12-03）→ 已修复（2026-12-04）

在真实进程（SQLite + Magpie 代理 + glm-5.4）上跑通 trace API/聚合/审计视图链路时发现一个 **dump 覆盖面缺口**，已定位并修复：

- **缺陷**：SDK 会话路径（pig-sdk / SessionKernel，控制台 chat 主路径）的 LLM 调用不产生 dump 行——dump transport 装在 `StreamOptions.Fetch`，而 SDK 循环自建 streamOpts 从不设置 Fetch，`SessionKernel` 又丢弃 resolver 返回的 options。一次性路径（investigator/loop 的 Completer 直调）覆盖正常。演示环境下 flag 开 + 会话调用后 `ai_call_dumps` 0 行是直接证据。
- **根因核实**（上游 PiG v0.4.0 逐行排查）：ProviderConfig 无 client 注入点；OnPayload 有字节漂移（anthropicWireBody 在 hook 后注入 stream:true+betas）；包级 SetDefaultStreamFn 不被 coding 会话采用；`SetStreamFunction` 是完全接管语义。**通道本身是活的**——`ai.Models.stream` 与 `builtinStream` 都原样转发 options 给 provider，`providerHTTPClient(p.client, opts.Fetch)` 认 Fetch——缺的只是注入时机。
- **修复**（全部在本仓库，不动上游 mod）：三层接缝——(1) pigmodel `Registry.StreamOptionsDecorator()`：从已安装 dump hook 组装"注入 Fetch（仅在缺失时，compose-not-replace）"的装饰函数，hook 每次调用时活读（flag 翻转下一轮生效）；(2) pigcoding `Start.StreamOptionsDecorator` + `streamOptionsDecorator` overlay：经 `sess.Agent().SetStreamFunction` 安装，装饰后委托 `model.Provider.Stream`（行为差异：跳过 cache warming 与 settings 级 timeout/retry 覆盖——OpsKeeper 均用默认值，已在代码注释明示）；(3) pigagent `SessionKernelOptions.StreamOptionsDecorator`：kernel 侧只转发 resolver options 里的 Fetch（保持"key 无第二通道"的原丢弃属性），main.go 从 `wiring.Models.StreamOptionsDecorator()` 接线。
- **回归测试**：pigcoding 集成测试（真实 OpenAI 兼容 provider + 计数 transport——decorated options 到达 provider HTTP 调用，0 次即缺陷复现）+ pigcoding 无 decorator stock 路径不变测试 + pigagent helper 三分支（无 hook nil / 装 Fetch / 与宿主 decorator 组合）。
