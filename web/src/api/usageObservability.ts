// usageObservability.ts — AI 观测区查询 API 客户端（ai-observability
// tasks 2.2 / 3.3 前端部分）。
//
// 三个端点（request 注入 /api/v1 前缀；服务器路由 /v1/aiops/usage|providers/...）：
//   GET /aiops/usage/sessions       会话聚合投影列表（tasks 2.1 的读面）
//   GET /aiops/providers/health     供应商健康列表（滑动窗口聚合）
//   GET /aiops/providers/:id/stats  单供应商耗时分解 + 错误分类分布
//
// 约定（与 BACKEND 组对齐，字段出入只改本文件）：
//   - 空窗 / 无数据的字段 optional：前端显示"无数据"占位，绝不补 0
//     （与 chatTrace 同一"不造假"口径）。
//   - 枚举（state / cost_source / error_class）按 string 处理，未知值走
//     中性渲染，后端新增枚举不破坏前端。
import { request } from './client';

// token 五段口径（同 chatTrace TraceTokens；观测面聚合行同样可能整段缺省）。
export type UsageTokens = {
  input?: number | null;
  output?: number | null;
  cache_read?: number | null;
  cache_write?: number | null;
  reported_total?: number | null;
};

// 一行 = 一个会话的聚合投影（实时计算，不落表）。
export type SessionUsageRow = {
  session_id: string;
  first_seen?: string | null;
  last_seen?: string | null;
  tokens?: UsageTokens | null;
  // 成本双值：cost_usd 是展示值（reported 优先、computed 回退），
  // cost_source 标明来源（reported | computed | null=无价目）。
  cost_usd?: number | null;
  cost_source?: string | null;
  turns?: number | null;
  models?: string[] | null;
  attributed?: boolean | null;
};

// unattributed 分组占比：count = 归不进身份链的会话数，ratio = 占比 0-1。
export type UnattributedGroup = {
  count?: number;
  ratio?: number;
};

export type UsageSessionsResponse = {
  sessions?: SessionUsageRow[];
  unattributed?: UnattributedGroup | null;
  // filters 回显（服务端归一后的实际过滤条件），仅透传展示。
  filters?: Record<string, unknown> | null;
};

// 过滤条件：时间窗 + provider/model/source。null/空串表示不过滤。
export type UsageSessionsQuery = {
  window_start?: string | null;
  window_end?: string | null;
  provider?: string | null;
  model?: string | null;
  source?: string | null;
};

export function getUsageSessions(
  query: UsageSessionsQuery = {},
): Promise<UsageSessionsResponse> {
  const params = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) {
    if (v != null && v !== '') params.set(k, v);
  }
  const qs = params.toString();
  return request<UsageSessionsResponse>(
    'GET',
    `/aiops/usage/sessions${qs ? `?${qs}` : ''}`,
  );
}

// 供应商健康状态：healthy / degraded / unreachable（tasks 3.1 的三态）。
// 按 string 处理以容忍后端新增状态（未知值走中性 Chip）。
export type ProviderHealthState = string;

export type ProviderHealthRow = {
  provider_id: string;
  state: ProviderHealthState;
  error_rate?: number | null;
  p95_ms?: number | null;
  failover_rate?: number | null;
  requests?: number | null;
  // archived：供应商已从 llmpig 目录删除/重命名，历史账本仍可读但不在
  // 当前目录中——前端打"已归档"标记（tasks 3.4）。
  archived?: boolean | null;
};

export type ProviderHealthResponse = {
  window?: string | null;
  providers?: ProviderHealthRow[];
};

export function getProviderHealth(): Promise<ProviderHealthResponse> {
  return request<ProviderHealthResponse>('GET', '/aiops/providers/health');
}

// 耗时分解（P50/P95/平均）+ 错误分类分布。限额水位（quota）design 预留：
// 一期恒为 null，前端显示"暂无数据"占位。
export type ProviderLatency = {
  p50_ms?: number | null;
  p95_ms?: number | null;
  avg_ms?: number | null;
};

export type ProviderErrorClass = {
  error_class: string;
  count?: number | null;
};

export type ProviderStats = {
  latency?: ProviderLatency | null;
  errors?: ProviderErrorClass[] | null;
  quota?: null;
};

export function getProviderStats(providerId: string): Promise<ProviderStats> {
  return request<ProviderStats>(
    'GET',
    `/aiops/providers/${encodeURIComponent(providerId)}/stats`,
  );
}

// ---------------------------------------------------------------------------
// 成本看板（ai-observability task 4.7）：GET /aiops/usage 的聚合读面。
// 后端在查询时聚合（design D3，无投影表）；本文件只声明前端消费的字段。
// ---------------------------------------------------------------------------

// UsageReport 单桶的 totals（与服务端 UsageTotals 同形；optional 字段 =
// 窗口内无人观测，前端显示"—"）。
export type UsageTotals = {
  requests?: number | null;
  errors?: number | null;
  error_rate?: number | null;
  tokens?: UsageTokens | null;
  cost_usd?: number | null;
  cost_reported_usd?: number | null;
  cost_computed_usd?: number | null;
};

export type UsageGroup = {
  key: string;
  totals: UsageTotals;
};

export type TimeBucket = {
  hour_start: string;
  totals: UsageTotals;
};

export type UsageCostReport = {
  from?: string | null;
  to?: string | null;
  totals?: UsageTotals | null;
  by_user?: UsageGroup[] | null;
  by_task?: UsageGroup[] | null;
  by_incident?: UsageGroup[] | null;
  by_consumer?: UsageGroup[] | null;
  by_provider?: UsageGroup[] | null;
  by_model?: UsageGroup[] | null;
  by_source?: UsageGroup[] | null;
  by_time?: TimeBucket[] | null;
  truncated?: boolean | null;
};

export type UsageCostQuery = {
  from?: string | null;
  to?: string | null;
  user_id?: string | null;
  task_id?: string | null;
  incident_id?: string | null;
  consumer_key?: string | null;
  provider?: string | null;
  model?: string | null;
  source?: string | null;
  status?: string | null;
};

export function getUsageCostReport(query: UsageCostQuery = {}): Promise<UsageCostReport> {
  const params = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) {
    if (v != null && v !== '') params.set(k, v);
  }
  const qs = params.toString();
  return request<UsageCostReport>('GET', `/aiops/usage${qs ? `?${qs}` : ''}`);
}
