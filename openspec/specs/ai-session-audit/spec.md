# ai-session-audit Specification

## Purpose

会话级 AI 调用审计：把一次 chat 会话里发生的每一次 LLM 轮次与工具调用，按逐步时间线持久化并可查询——逐轮 usage 细分（input / output / cache_read / cache_write / reported_total）、成本、耗时、provider request_id，以及受控开启的原始线上请求捕获与特权读取。

回答的是"这一轮到底发生了什么"。它与 `ai-observability` 的计费账本（`ai-usage-ledger`）分工明确：账本是 Completer 级、覆盖全部调用方的成本真相，回答"花了多少钱、供应商健康如何"；本 capability 是 session 级的转写与请求保真。两层数字同源（同一个用量观察点），语义不同，不合并。

不在本 capability 内：计费账本 / 价目 / 预算；跨会话 prompt 全文检索；转写内容的修改回放。一期只覆盖 chat 会话，investigator / loop 路径的请求捕获未覆盖（表结构预留了 source 字段）。

（来源：change `ai-session-audit` 的 proposal「与 ai-observability 的分工」「不做的事」；2026-12-17 归档时据其原文补写。）

## Requirements

### Requirement: 逐轮 usage 细分持久化
每条 assistant 消息行 SHALL 持久化该次 LLM 调用的 token 细分（input / output / cache_read / cache_write / reported_total）、成本（cost_usd）、耗时（duration_ms）与 provider request_id（provider 未提供时为 NULL）。字段值 MUST 来自 PiG 对真实 reply 的观察（ObserveUsage），MUST NOT 由调用方估算。

#### Scenario: 缓存命中可回溯
- **WHEN** 一轮 LLM 调用完成且 provider 报告了 cache_read_tokens
- **THEN** 该 assistant 行的 cache_read_tokens 列等于 provider 报告值，且与同一时刻 SSE done 帧的 UsageFrame.cache_read_tokens 一致

#### Scenario: 旧行保持诚实空值
- **WHEN** 查询升级前产生的 assistant 行
- **THEN** 新列为 NULL（而非 0），前端据此显示"无数据"而非"零消耗"

#### Scenario: 失败轮次也有耗时
- **WHEN** 一次 LLM 调用返回错误
- **THEN** 该轮次仍记录 duration_ms 与错误状态，不因失败而丢失审计信息

### Requirement: 原始请求捕获受控开启
系统 SHALL 提供默认关闭的原始请求捕获开关（admin 可开）；开启后每次 LLM 调用的最终线上 payload（消息 + 工具 schema + 参数 + 传输元数据）SHALL 在发送点捕获落库；单条 payload 上限 1MB，完整内联存储；超过上限的调用 MUST 只保留传输元数据与 payload sha256 并标记 truncated（不回放全文，但超限事实可审计）；捕获数据 SHALL 带 TTL（默认 7 天）自动清理。

#### Scenario: 默认不捕获
- **WHEN** 部署使用默认配置运行
- **THEN** 不产生任何 ai_call_dumps 行，LLM 调用路径行为与字节与升级前完全一致

#### Scenario: 超限标记不落全文
- **WHEN** 一次调用的 payload 序列化后超过 1MB
- **THEN** 该行只含传输元数据、payload sha256 与 truncated 标记，不含 payload 全文

#### Scenario: TTL 到期清理
- **WHEN** 一条 dump 行的 expires_at 早于当前时间
- **THEN** 清理任务删除该行，且不再可查询

### Requirement: dump 读取需要特权与审计
原始请求 dump 的读取端点 SHALL 仅限 admin 角色，且 MUST 在每次读取时写入审计日志（读者、目标 dump id、时间）。读取端点 SHALL 受同一开关控制：开关关闭时已落数据 MUST NOT 可经 API 读取。

#### Scenario: 非 admin 拒绝
- **WHEN** 非 admin 用户请求 dump 内容
- **THEN** 返回 403，且不产生内容泄露

#### Scenario: 读取留痕
- **WHEN** admin 成功读取一条 dump
- **THEN** 审计日志新增一条记录，含 admin 身份与目标 dump 标识

### Requirement: 会话时间线查询
系统 SHALL 提供单会话时间线查询端点，一次返回：逐轮列表（序号、模型、token 细分、成本、耗时、request_id、关联工具调用）、会话聚合（轮次数、LLM 调用数、工具调用数、token 总量、缓存命中率、总成本、墙钟时长）与直接子代理会话列表。聚合 MUST 查询时计算，MUST NOT 持久化投影表。缓存命中率在无缓存数据时 MUST 缺省而非报告 0。

#### Scenario: 一次请求渲染整条时间线
- **WHEN** 前端打开某会话的审计视图
- **THEN** 单次 trace 查询即可渲染瀑布时间线、逐轮 token 分布与头部聚合，无需逐轮补查

#### Scenario: 无缓存数据不造假
- **WHEN** 会话的所有轮次均无 cache 拆分（旧行）
- **THEN** 聚合中缓存命中率字段缺省，前端显示"无数据"

### Requirement: 子代理下钻
时间线聚合中的子代理条目 SHALL 含其 session_id、agent 名、状态与标题；子代理自身的时间线 MUST 可用同一端点查询（按其 session_id）。嵌套超过一层的树由客户端逐层下钻，服务端 MUST NOT 一次性返回全树。

#### Scenario: 从父会话进入 worker 内部
- **WHEN** 操作者在父会话时间线点击一个子代理条目
- **THEN** 前端以该子代理 session_id 调用同一 trace 端点，渲染其内部时间线

### Requirement: 控制台审计视图
控制台 SHALL 在会话详情提供审计视图：头部聚合条（轮次/调用数/token/缓存命中率/成本/时长）、逐步时间线（每步显示角色、名称、token 细分、耗时、状态）、单步展开的原始请求抽屉（仅 admin 且开关开启时可见入口）、子代理下钻链接。视图 MUST 区分"审计数值"（未折叠计费口径）与既有用量条的折叠口径。

#### Scenario: 缓存命中率与账单口径一致
- **WHEN** 操作者查看头部缓存命中率
- **THEN** 该比率由未折叠的 cache_read 与各段 token 计算，与逐轮明细可对账

#### Scenario: 开关关闭时入口隐藏
- **WHEN** dump 开关为关
- **THEN** 时间线上不出现原始请求抽屉入口（非仅置灰）
