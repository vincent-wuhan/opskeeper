# Proposal: context-compaction

## Why

opskeeper 的会话历史组装目前只有 `HistoryLimit = 50` 条**硬截断**（chatruntime/runtime.go:329，"0 → 50"）：超长会话最老的信息直接丢失、无摘要、无恢复——对一个定位"多步诊断、根因分析"的运维 Agent，长会话正是核心场景（一次 RCA 可能几十轮工具调用），硬截断在轮数浅但单轮 payload 大时甚至截掉关键证据。

对标 open-webui 的 `context_compaction.py`（605 行，业界最大自托管 AI 对话产品的成熟实现）发现完整可迁移的设计：

1. **触发**：请求前按 token 估算判定（非事后）——真实 usage 优先（最近一条带 usage 的回复），退化 len/4 估算；阈值 per-request metadata > 全局默认，被 token_cap 封顶。
2. **切分**：轮次边界切分（有 tool 消息以 assistant tool_calls 为界，否则 user 轮为界），尾部按保留比例（钳制 10–50%，默认 40%，最少 2 条）保留最近消息。
3. **摘要**：LLM 生成**增量摘要**（prompt 含 PREVIOUS_SUMMARY + COMPACTED_MESSAGES），且有 **prompt-cache 重放优化**（boundary 前缀唯一时重放原请求 + 附加指令以命中 provider cache）；失败时降级为确定性拼接（旧摘要 + 每条被压缩消息 content[:500]，总长 4k 字符）——会话仍可用。
4. **持久化**：摘要写回 checkpoint 消息的字段（不建新表），原始消息不删（"软"压缩：请求时从 checkpoint 起组装）；前端经 socket 事件知晓并渲染压缩标签行。
5. **opskeeper 的独有优势**：chat_messages 刚上了 usage 六列（PR #159）——token 估算可以用**真实 reported tokens** 而非 open-webui 的启发式，比原实现更准。

## What Changes

1. **token 估算阶段**：chatruntime 历史组装（planHistory 后）增加 token 维度判定——复用 chat_messages usage 六列的真实 reported tokens（新消息无 usage 时退化 len/4），阈值默认 80k（可配 `compact_token_threshold`，per-session metadata 优先）。
2. **边界切分 + 轮次保留**：按 open-webui 的轮次边界算法切分（tool 消息以 assistant tool_calls 为界），尾部保留比例默认 40%、最少 2 条。
3. **摘要生成**：一期先做**确定性拼接式**（旧摘要 + 被压缩消息的 role: content[:500] 列表，4k 字符封顶，一天级可上线）；二期 LLM 增量摘要（经既有 reporter persona 或专用模型，含 prompt-cache 重放优化）。
4. **持久化**：`chat_messages` 增 `context_summary` 可空列（挂 checkpoint 消息）；组装时 `_apply_checkpoint` 语义——从最新带 summary 的消息起组装，原始消息不动（append-only 不破）。
5. **前端配合**：压缩发生时 ChatThread 时间线渲染压缩标签行（参照 open-webui ContextCompactionLabel：in_progress spinner + summary 可展开）。
6. ** pigagent kernel 内**（单 turn tool-loop）的压缩**不在本 change 范围**（pigagent 是上游模块，改动成本高；先落 chatruntime 层，观察效果再评估）。

## Capabilities

### New Capabilities

- `context-compaction`: 会话历史压缩契约——触发阈值与估算口径（真实 usage 优先）、轮次边界切分与尾部保留、摘要持久化形态（checkpoint 消息字段，append-only 不破）、组装起点切换、前端压缩标签、失败降级（确定性拼接）。

### Modified Capabilities

- `chat-conversation`：时间线新增压缩标签行的呈现要求（渲染层面）。

## Impact

- core/manager/biz/aiops/chatruntime/（历史组装层：估算器 + 切分 + checkpoint 应用；`chatruntime/history.go` 的 planHistory 附近新增阶段）
- core/manager/model/aiops/model.go（chat_messages 增 context_summary 列）+ data 层迁移
- 摘要生成接入既有 LLM client（二期）
- web/src/pages/ChatThread.tsx（压缩标签行）+ i18n 两语言
- 测试：估算器/切分边界/checkpoint 组装/前端标签

## 依赖与排期

**优先级 3**。规模：核心 3–5 天 + 前端与 cache 优化 2–3 天。独立 change，不依赖其他在途；建议在 #162 合并后、且 usage 六列在真实会话中积累了一些数据后再开工（估算器的真实 usage 口径需要数据验证）。

## Open Questions

- 压缩摘要的 LLM 用哪个模型档位（复用 reporter persona / 专用 compact persona / 会话当前模型）？
- `context_summary` 挂 user checkpoint 消息 vs 独立 checkpoint 行（open-webui 是挂 user 消息字段；opskeeper 的 chat_messages 有 role 检查约束，挂 assistant 或独立行需权衡）。
- HistoryLimit=50 与 token 阈值的先后关系（先条数后 token？还是 token 主导、条数为兜底）？
