// priceTables.ts — AI 价目管理 API 客户端（ai-observability task 4.1 前端部分）。
//
// 四个端点（request 注入 /api/v1 前缀）：
//   GET    /aiops/prices?provider=&model=   价目列表 → { items, total }
//   POST   /aiops/prices                    新建     → Price
//   PUT    /aiops/prices/{id}               编辑     → { ok, id }
//   DELETE /aiops/prices/{id}               删除     → { ok, id }
//
// 字段名以后端 server/aiops/price.go 的 wire 为准（snake_case）。可空字段
// 后端输出 null 而不是省略键，所以这里的类型用 `| null` 而不是可选。
//
// 约定：
//   - 四类单价单位是「每百万 token」，以该行 currency 计。null = 不计价
//     （与 0 是两回事，0 是免费）。表单留空 → null，绝不能把空串转成 0。
//   - effective_to 为 null = 至今。
//   - 折扣：discount_multiplier 为 null = 无折扣；给了倍率就必须同时给
//     时间窗（window_days / window_start_hour / window_end_hour）。
//   - window_days 是位掩码，bit0=周日 … bit6=周六（不是数组）。
//   - window_start_hour > window_end_hour 表示跨午夜；区间是 [start, end)。
//   - **PUT 是整体替换，不是 patch**：四个单价可空，服务端无法区分
//     「不改」和「清空」，所以漏发某个单价 = 把它清成 null。编辑时回传
//     整张表单。
//   - enabled 省略时服务端默认 true；要停用必须显式发 false。
import { ApiError, request } from './client';

// 周日的位掩码位。后端 bit0=周日，与 JS Date.getDay() 的 0=周日 一致，
// 所以表单里可以直接用 1 << day 转换。
export const SUNDAY_BIT = 1 << 0;

export type Price = {
  id: number;
  provider_id: string;
  model: string;
  // 费率窗口标识，一期恒为 "standard"（标准价）。
  window_key: string;
  // 每百万 token 单价，以 currency 计；null = 不计价
  input_price: number | null;
  output_price: number | null;
  cache_read_price: number | null;
  cache_write_price: number | null;
  // 币种，如 "USD"。一期只有 USD 行会被用于计算成本。
  currency: string;
  // 可选折扣倍率，如 0.5 = 半价；null = 无折扣
  discount_multiplier: number | null;
  // 折扣时间窗。倍率为 null 时这三项也为 null。
  // window_days 是位掩码（bit0=周日）；start > end 表示跨午夜。
  window_days: number | null;
  window_start_hour: number | null;
  window_end_hour: number | null;
  // 时间窗所用时区（IANA），如 "UTC"
  window_tz: string | null;
  // RFC3339，服务端转 UTC
  effective_from: string;
  // null = 至今
  effective_to: string | null;
  enabled: boolean;
  created_at: string;
  updated_at: string;
};

// 新建 / 编辑提交体：不含 id 与服务端时间戳。
//
// 是 Price 的子集而不是 Omit<Price>：提交体里 enabled 是可选的（省略 =
// 服务端默认 true），而响应里它恒存在。用 Omit 会让「编辑时漏发
// enabled」在类型上合法且语义是"保持原样"，而服务端的实际语义是
// "改回 true"——那是一个静默改数据的类型谎言。
export type PriceInput = {
  provider_id: string;
  model: string;
  window_key?: string;
  input_price: number | null;
  output_price: number | null;
  cache_read_price: number | null;
  cache_write_price: number | null;
  currency: string;
  discount_multiplier: number | null;
  window_days: number | null;
  window_start_hour: number | null;
  window_end_hour: number | null;
  window_tz?: string | null;
  effective_from: string;
  effective_to: string | null;
  enabled?: boolean;
};

export type PriceListQuery = {
  provider?: string | null;
  model?: string | null;
};

export type PriceListResponse = {
  items?: Price[] | null;
  total?: number;
};

// PUT / DELETE 的响应体：只回 ok 与 id，不回整行。
export type PriceMutationResponse = {
  ok?: boolean;
  id?: number;
};

export function listPrices(query: PriceListQuery = {}): Promise<PriceListResponse> {
  const params = new URLSearchParams();
  if (query.provider) params.set('provider', query.provider);
  if (query.model) params.set('model', query.model);
  const qs = params.toString();
  return request<PriceListResponse>('GET', `/aiops/prices${qs ? `?${qs}` : ''}`);
}

export function createPrice(input: PriceInput): Promise<Price> {
  return request<Price>('POST', '/aiops/prices', input);
}

// 整体替换：调用方必须回传完整的表单，见文件头。
export function updatePrice(id: number, input: PriceInput): Promise<PriceMutationResponse> {
  return request<PriceMutationResponse>('PUT', `/aiops/prices/${id}`, input);
}

export async function deletePrice(id: number): Promise<void> {
  await request<PriceMutationResponse>('DELETE', `/aiops/prices/${id}`);
}

// 「生效区间与已有价目重叠」是操作者要改输入来解决的错误（改区间或先
// 删旧价目），页面把它展示在表单上而不是只弹一个泛化失败提示。
//
// 后端对这种情况返回 errs.ErrConflict（409）。保留 code / 消息的兜底
// 匹配，是因为同一个端点上还有别的 409：数据库唯一索引拦下的「完全相同
// 的生效起点」走的是同一条冲突路径，对操作者来说也是"改区间"。
export function isPriceOverlapError(e: unknown): boolean {
  if (!(e instanceof ApiError)) return false;
  if (e.status === 409) return true;
  const code = (e.code ?? '').toLowerCase();
  if (code.includes('overlap') || code.includes('conflict')) return true;
  return /重叠|overlap|conflict|already exists/i.test(e.message);
}
