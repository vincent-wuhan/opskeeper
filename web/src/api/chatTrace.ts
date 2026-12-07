// chatTrace.ts — ai-session-audit trace API client（design D4 wire shapes）。
//
// 两个端点（request 注入 /api/v1 前缀；服务器路由 /v1/chat/sessions/...）：
//   GET /chat/sessions/:id/trace
//       一次返回整条时间线（逐轮 turns + 聚合 aggregates + 一层子代理
//       children + capabilities），前端无需逐轮补查（spec："一次请求渲染
//       整条时间线"）。
//   GET /chat/sessions/:id/trace/dumps/:message_id
//       单次 LLM 调用的原始线上请求。仅 admin + flag 开可读；开关关闭时
//       404（不暴露存在性），且每次读取服务端写审计日志。
//
// DTO 与 design D4 逐字段对应。所有审计数值列都可能缺省（旧行 NULL /
// provider 未报该段），因此除 seq / message_id / role 外全部 optional ——
// 前端把缺省渲染成"无数据"，绝不补 0（spec："无缓存数据不造假"）。
import { request } from './client';

// tokens 五段口径（ai-session-audit D1）：
//   input/output 为本轮直接计费段，cache_read/cache_write 为缓存段，
//   reported_total 是 provider 自己上报的 total（可能与四段之和不一致，
//   仅展示不参与计算）。缓存命中率 = cache_read / (input + cache_read
//   + cache_write)，由后端在 aggregates 里给出。
export type TraceTokens = {
  input?: number | null;
  output?: number | null;
  cache_read?: number | null;
  cache_write?: number | null;
  reported_total?: number | null;
};

// 一轮 = 一次 LLM 调用（chat_messages 的 assistant 行）及其直接挂载的
// 工具调用（chat_tool_calls 行）。tool_calls 内联在轮次上，一次请求即可
// 渲染"LLM 轮次行 + 其工具调用行"的瀑布。
export type TraceTurnToolCall = {
  id: string;
  name: string;
  // 期望值 pending | success | error | timeout；按 string 处理以容忍
  // 后端新增状态而不破坏前端渲染（未知值走中性 Chip）。
  status: string;
  duration_ms?: number | null;
  error?: string | null;
};

export type TraceTurn = {
  seq: number;
  message_id: string;
  role: string;
  model?: string | null;
  tokens?: TraceTokens | null;
  cost_usd?: number | null;
  duration_ms?: number | null;
  started_at?: string | null;
  request_id?: string | null;
  tool_calls?: TraceTurnToolCall[] | null;
  // 失败轮次标记（D2：失败轮次也有耗时）。D4 的字段表未列 status/error；
  // 后端按"打点覆盖 err 返回分支"落错误状态后，这两个可选字段即点亮
  // 前端的失败标记。缺省时前端不标记（不猜测）。
  status?: string | null;
  error?: string | null;
  // 上下文压缩摘要（context-compaction）：落在 checkpoint 消息上的
  // context_summary 列。仅被压缩轮的起点行有值；旧行 / 未压缩会话缺省
  // （NULL / 字段不出现），前端据此渲染压缩标签行——无值时不渲染、
  // 不补空摘要（"不造假"口径与 token 列一致）。
  context_summary?: string | null;
};

// 聚合在查询时计算（不持久化投影表）。cache_hit_ratio 在无缓存数据时
// 缺省（整个字段不出现），前端据此显示"无数据"而不是 0%。
export type TraceAggregates = {
  turns?: number;
  llm_calls?: number;
  tool_calls?: number;
  tokens_total?: TraceTokens | null;
  cache_hit_ratio?: number;
  cost_total?: number | null;
  wall_ms?: number | null;
};

// 直接子代理会话（parent_session_id = 当前会话，嵌套仅一层）。更深层级
// 由前端以子代理 session_id 重新请求本端点逐层下钻，服务端不回全树。
export type TraceChild = {
  session_id: string;
  agent?: string | null;
  title?: string | null;
  status?: string | null;
};

// capabilities 让前端不猜权限/开关：dump 抽屉入口只在 can_read_dump=true
// 时渲染（spec："开关关闭时入口隐藏"，不是置灰）。
export type TraceCapabilities = {
  dump_enabled?: boolean;
  can_read_dump?: boolean;
};

export type SessionTraceData = {
  session_id: string;
  turns: TraceTurn[];
  aggregates: TraceAggregates;
  children: TraceChild[];
  capabilities: TraceCapabilities;
};

// dump 的传输元数据（design D3：provider/model/URL/状态码/耗时/错误）。
export type DumpTransportMeta = {
  method?: string;
  url?: string;
  status_code?: number | null;
  duration_ms?: number | null;
  error?: string | null;
};

// 单次 LLM 调用的原始线上请求。payload ≤1MB 完整内联；truncated=true 时
// 只保留元数据与 sha256（超限事实可审计，不回放全文）。
export type SessionCallDump = {
  dump_id?: string;
  session_id?: string;
  message_id?: string | null;
  ts?: string | null;
  provider?: string | null;
  model?: string | null;
  transport_meta?: DumpTransportMeta | null;
  payload?: string | null;
  payload_sha256?: string | null;
  truncated?: boolean;
};

export function getTrace(sessionId: string | number): Promise<SessionTraceData> {
  return request<SessionTraceData>(
    'GET',
    `/chat/sessions/${encodeURIComponent(String(sessionId))}/trace`,
  );
}

export function getDump(
  sessionId: string | number,
  messageId: string,
): Promise<SessionCallDump> {
  return request<SessionCallDump>(
    'GET',
    `/chat/sessions/${encodeURIComponent(String(sessionId))}/trace/dumps/${encodeURIComponent(messageId)}`,
  );
}
