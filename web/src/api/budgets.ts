// budgets.ts — AI 预算管理 API 客户端（ai-observability task 4.3 前端部分）。
//
// 四个端点（request 注入 /api/v1 前缀）：
//   GET    /aiops/budgets          预算列表 → { items }
//   POST   /aiops/budgets          新建     → Budget
//   PUT    /aiops/budgets/{id}     编辑     → { ok, id }
//   DELETE /aiops/budgets/{id}     删除     → { ok, id }
//
// wire 已与后端逐字段核对（server/aiops/budget.go + model/aiops/budget.go）。
// 页面（Budgets.tsx）只依赖本文件的导出，字段名、枚举值、请求路径都只在
// 这里出现。
//
// 约定：
//   - 字段名 snake_case；可空上限输出 null 而不是省略键。
//   - token_limit / cost_limit_usd：null = 不设该项上限。表单留空 → null，
//     绝不能把空串转成 0。两者至少一个 >0 由后端校验（400），前端在
//     buildBudgetInput 里先拦一次。
//   - token_limit 是整数（后端 *int64）。
//   - **PUT 是整体替换，不是 patch**：漏发 enabled 服务端会默认 true，
//     所以编辑时回传整张表单，所有键显式出现。
//   - blocked / block_state 由审批结果决定，只读；客户端送了会被忽略。
//   - usage 是当前窗口的用量，键可能整体不出现（未测量 / 测量失败 /
//     该预算的周期不合法）。不出现 ≠ 用量为 0。
//   - usage.cost_known=false 表示窗口内没有任何带成本的账本行——
//     这时 cost_usd 没有意义，不能当成"花了 0"。
//   - 窗口按 UTC 切（日=UTC 自然日、周=周一起、月=UTC 自然月），
//     window_start / window_end 是 UTC 的 RFC3339。
//   - 前端只展示百分比，**不判定是否超限**：后端是严格大于才算超，
//     恰好 100% 没有超。
import { ApiError, request } from './client';

export type BudgetScopeType = 'user' | 'team' | 'task' | 'incident' | 'consumer';
export type BudgetPeriod = 'daily' | 'weekly' | 'monthly';
// alert = 仅告警；block = 可断流（proposal 被人批准后才真正阻断）。
export type BudgetAction = 'alert' | 'block';

export type BudgetUsage = {
  // 当前窗口的 token 总数；恒已知（0 = 窗口内没有调用）
  tokens: number;
  // 仅在 cost_known 为 true 时有意义
  cost_usd: number;
  // false = 窗口内没有任何账本行带成本（"没有价格数据" ≠ "花了 0"）。
  // 成本是逐行 reported 优先、缺失回退 computed 之后的合计，所以没有
  // 单一的来源可报——不标"估算"。
  cost_known: boolean;
  // RFC3339（UTC），当前窗口边界，左闭右开
  window_start: string;
  window_end: string;
};

export type Budget = {
  id: number;
  name: string;
  scope_type: BudgetScopeType;
  scope_id: string;
  period: BudgetPeriod;
  // null = 不设上限
  token_limit: number | null;
  cost_limit_usd: number | null;
  action: BudgetAction;
  enabled: boolean;
  // action=block 且 proposal 被批准后为 true
  blocked: boolean;
  usage?: BudgetUsage | null;
  created_at: string;
  updated_at: string;
};

// 新建 / 编辑提交体：不含 id / blocked / usage / 服务端时间戳。
// blocked 不在提交体里——它由审批结果决定，不是操作者直接填的字段。
export type BudgetInput = {
  name: string;
  scope_type: BudgetScopeType;
  scope_id: string;
  period: BudgetPeriod;
  token_limit: number | null;
  cost_limit_usd: number | null;
  action: BudgetAction;
  enabled: boolean;
};

export type BudgetListResponse = {
  items?: Budget[] | null;
  total?: number;
};

export type BudgetMutationResponse = {
  ok?: boolean;
  id?: number;
};

export const SCOPE_TYPE_OPTIONS: ReadonlyArray<{ value: BudgetScopeType; zh: string; en: string }> = [
  { value: 'user', zh: '用户', en: 'user' },
  { value: 'team', zh: '团队', en: 'team' },
  { value: 'task', zh: '任务', en: 'task' },
  { value: 'incident', zh: '事件', en: 'incident' },
  { value: 'consumer', zh: '调用方', en: 'consumer' },
];

export const PERIOD_OPTIONS: ReadonlyArray<{ value: BudgetPeriod; zh: string; en: string }> = [
  { value: 'daily', zh: '每日（daily）', en: 'daily' },
  { value: 'weekly', zh: '每周（weekly）', en: 'weekly' },
  { value: 'monthly', zh: '每月（monthly）', en: 'monthly' },
];

export const ACTION_OPTIONS: ReadonlyArray<{ value: BudgetAction; zh: string; en: string }> = [
  { value: 'alert', zh: '仅告警（alert）', en: 'Alert only (alert)' },
  { value: 'block', zh: '可断流（block）', en: 'Can block (block)' },
];

export function listBudgets(): Promise<BudgetListResponse> {
  return request<BudgetListResponse>('GET', '/aiops/budgets');
}

export function createBudget(input: BudgetInput): Promise<Budget> {
  return request<Budget>('POST', '/aiops/budgets', input);
}

// 整体替换：调用方必须回传完整的表单，见文件头。
export function updateBudget(id: number, input: BudgetInput): Promise<BudgetMutationResponse> {
  return request<BudgetMutationResponse>('PUT', `/aiops/budgets/${id}`, input);
}

export async function deleteBudget(id: number): Promise<void> {
  await request<BudgetMutationResponse>('DELETE', `/aiops/budgets/${id}`);
}

// ------------------------------------------------------------- 展示辅助

// 列表 / toast 里指代一条预算：有名字用名字，否则用 scope。
export function budgetLabel(b: Pick<Budget, 'name' | 'scope_type' | 'scope_id'>): string {
  return b.name || `${b.scope_type}/${b.scope_id}`;
}

export function scopeTypeLabel(
  type: BudgetScopeType,
  tr: (zh: string, en: string) => string,
): string {
  const opt = SCOPE_TYPE_OPTIONS.find((o) => o.value === type);
  return opt ? tr(opt.zh, opt.en) : type;
}

export function periodLabel(period: BudgetPeriod, tr: (zh: string, en: string) => string): string {
  const opt = PERIOD_OPTIONS.find((o) => o.value === period);
  return opt ? tr(opt.zh, opt.en) : period;
}

export function actionLabel(action: BudgetAction, tr: (zh: string, en: string) => string): string {
  const opt = ACTION_OPTIONS.find((o) => o.value === action);
  return opt ? tr(opt.zh, opt.en) : action;
}

// --------------------------------------------------------------- 表单态

// 表单态全部用字符串持有，避免把空串误转成 0；提交时才解析。
export type BudgetFormState = {
  name: string;
  scope_type: BudgetScopeType;
  scope_id: string;
  period: BudgetPeriod;
  token_limit: string;
  cost_limit_usd: string;
  action: BudgetAction;
  enabled: boolean;
};

export function emptyBudgetForm(): BudgetFormState {
  return {
    name: '',
    scope_type: 'user',
    scope_id: '',
    period: 'monthly',
    token_limit: '',
    cost_limit_usd: '',
    action: 'alert',
    enabled: true,
  };
}

export function budgetToForm(b: Budget): BudgetFormState {
  return {
    name: b.name,
    scope_type: b.scope_type,
    scope_id: b.scope_id,
    period: b.period,
    token_limit: b.token_limit == null ? '' : String(b.token_limit),
    cost_limit_usd: b.cost_limit_usd == null ? '' : String(b.cost_limit_usd),
    action: b.action,
    enabled: b.enabled,
  };
}

// '' → null（不设上限）；其余必须是有限非负数。
function parseLimit(
  v: string,
  label: string,
  errors: string[],
  tr: (zh: string, en: string) => string,
  integer: boolean,
): number | null {
  const s = v.trim();
  if (s === '') return null;
  const n = Number(s);
  const bad = !Number.isFinite(n) || n < 0 || (integer && !Number.isInteger(n));
  if (bad) {
    errors.push(
      integer
        ? tr(`${label}必须是不小于 0 的整数，留空表示不设上限`, `${label} must be an integer ≥ 0; leave blank for no limit`)
        : tr(`${label}必须是大于等于 0 的数字，留空表示不设上限`, `${label} must be a number ≥ 0; leave blank for no limit`),
    );
    return null;
  }
  return n;
}

// 表单态 → 请求体。返回 errors（空数组 = 可提交）。
export function buildBudgetInput(
  f: BudgetFormState,
  tr: (zh: string, en: string) => string,
): { input: BudgetInput | null; errors: string[] } {
  const errors: string[] = [];
  const scope_id = f.scope_id.trim();
  if (!scope_id) errors.push(tr('请填写范围 ID', 'Scope ID is required'));
  const token_limit = parseLimit(f.token_limit, tr('Token 上限', 'Token limit'), errors, tr, true);
  const cost_limit_usd = parseLimit(f.cost_limit_usd, tr('成本上限', 'Cost limit'), errors, tr, false);
  if (errors.length === 0 && token_limit == null && cost_limit_usd == null) {
    errors.push(tr('Token 上限与成本上限至少填一个', 'Fill in at least one of token limit / cost limit'));
  }
  if (errors.length > 0) return { input: null, errors };
  return {
    input: {
      name: f.name.trim(),
      scope_type: f.scope_type,
      scope_id,
      period: f.period,
      token_limit,
      cost_limit_usd,
      action: f.action,
      // 显式发送：PUT 是整体替换。
      enabled: f.enabled,
    },
    errors,
  };
}

// --------------------------------------------------------------- 用量进度

export type UsageRatio =
  // 已用与上限都有数据：percent 可能 > 100（只展示，不据此判超限）
  | { kind: 'ok'; used: number; limit: number; percent: number }
  // 该项未设上限
  | { kind: 'no_limit' }
  // 没有可算比例的已用值（未测量、缺数据、或上限为 0）
  | { kind: 'no_data'; limit: number }
  // 成本专有：窗口内没有任何带成本的账本行。与 no_data 分开，是因为
  // 这句话对操作者更有信息量——调用是有的，只是没价格。
  | { kind: 'cost_unknown'; limit: number };

// 当前窗口用量占上限的百分比。只做算术，不做"是否超限"的判定。
export function getUsageRatio(b: Budget, kind: 'tokens' | 'cost'): UsageRatio {
  const limit = kind === 'tokens' ? b.token_limit : b.cost_limit_usd;
  if (limit == null) return { kind: 'no_limit' };
  const used = kind === 'tokens' ? b.usage?.tokens : b.usage?.cost_usd;
  if (used == null || !Number.isFinite(used)) return { kind: 'no_data', limit };
  // 成本未知时不算比例：窗口内没有任何带成本的行，cost_usd 是个没有
  // 意义的数。把它除以上限会得到一个看起来很健康的 0%。
  // 这一条在 used == null 之后：usage 整个缺省（未测量）是 no_data，
  // 只有 usage 存在而 cost_known 为 false 才是"有调用但没有价格"。
  if (kind === 'cost' && b.usage?.cost_known !== true) {
    return { kind: 'cost_unknown', limit };
  }
  if (!(limit > 0)) return { kind: 'no_data', limit };
  return { kind: 'ok', used, limit, percent: (used / limit) * 100 };
}

// 后端校验失败（如 scope+period 重复）。页面把全部失败都贴在表单上，
// 这个谓词只用于把"冲突类"错误排到最前并加一行说明——判定不了的
// 状态码/错误码不要往里加，等后端定稿。
export function isBudgetConflictError(e: unknown): boolean {
  if (!(e instanceof ApiError)) return false;
  if (e.status === 409) return true;
  const code = (e.code ?? '').toLowerCase();
  return code.includes('conflict') || code.includes('duplicate') || /重复|already exists|duplicate|conflict/i.test(e.message);
}
