// PriceTables — AI 价目管理（ai-observability task 4.1 的管理界面）。
// 路由 /admin/observability/prices（AdminLayout rail "AI 观测" 下的子项）。
//
// 结构：
//   过滤行  —— provider / model（文本），提交给服务端过滤。
//   列表    —— 每行一条价目：provider / model / 四类单价（每百万 token）/
//              折扣倍率与时间窗 / 生效区间 / enabled / 币种。
//   编辑器  —— Modal 表单，新建与编辑共用。
//
// null 语义（最容易出错的地方，前后端都要守住）：
//   - 四类单价：表单留空 → 提交 null（不计价），不是 0；列表显示"不计价"。
//   - effective_to 留空 → null（至今）。
//   - 折扣：倍率留空 → null，此时时间窗也置 null。
import { useCallback, useEffect, useState, type FormEvent, type ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { Coins, Loader2, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-react';
import { Modal } from '@/components/Modal';
import { cn } from '@/lib/cn';
import { Button, Chip, PageHeader } from '@/components/ui';
import { useI18n } from '@/i18n/locale';
import { usePermissions } from '@/store/me';
import {
  createPrice,
  deletePrice,
  isPriceOverlapError,
  listPrices,
  updatePrice,
  SUNDAY_BIT,
  type Price,
  type PriceInput,
} from '@/api/priceTables';

const UNIT_ZH = '每百万 token';
const UNIT_EN = 'per 1M tokens';
const NOT_PRICED_ZH = '不计价';
const NOT_PRICED_EN = 'not priced';

// 四类单价字段：DTO key ↔ 中英文标签。
// 键名与后端 wire 一致（server/aiops/price.go 的 priceInput）。单位是
// 「每百万 token」，以该行 currency 计——键名里不再重复单位，单位在
// 表头、输入框和下方说明里各标一次。
const PRICE_FIELDS = [
  { key: 'input_price', zh: '输入', en: 'Input' },
  { key: 'output_price', zh: '输出', en: 'Output' },
  { key: 'cache_read_price', zh: '缓存读', en: 'Cache read' },
  { key: 'cache_write_price', zh: '缓存写', en: 'Cache write' },
] as const;
type PriceFieldKey = (typeof PRICE_FIELDS)[number]['key'];

const WEEKDAYS = [0, 1, 2, 3, 4, 5, 6];

// ------------------------------------------------------------- form state

// 表单态全部用字符串持有，避免把空串误转成 0；提交时才解析。
type FormState = {
  provider_id: string;
  model: string;
  currency: string;
  input_price: string;
  output_price: string;
  cache_read_price: string;
  cache_write_price: string;
  discount_multiplier: string;
  // 折扣时间窗开关：关 → window_days / window_start_hour /
  // window_end_hour 提交 null
  discount_window_on: boolean;
  days_of_week: number[];
  start_hour: string;
  end_hour: string;
  effective_from: string;
  effective_to: string;
  enabled: boolean;
};

function emptyForm(): FormState {
  return {
    provider_id: '',
    model: '',
    currency: 'USD',
    input_price: '',
    output_price: '',
    cache_read_price: '',
    cache_write_price: '',
    discount_multiplier: '',
    discount_window_on: false,
    days_of_week: [],
    start_hour: '0',
    end_hour: '24',
    effective_from: '',
    effective_to: '',
    enabled: true,
  };
}

function toInputValue(iso?: string | null): string {
  if (!iso) return '';
  // datetime-local 需要 YYYY-MM-DDTHH:mm。
  return iso.slice(0, 16);
}

function toForm(p: Price): FormState {
  return {
    provider_id: p.provider_id,
    model: p.model,
    currency: p.currency,
    input_price: p.input_price == null ? '' : String(p.input_price),
    output_price: p.output_price == null ? '' : String(p.output_price),
    cache_read_price: p.cache_read_price == null ? '' : String(p.cache_read_price),
    cache_write_price: p.cache_write_price == null ? '' : String(p.cache_write_price),
    discount_multiplier: p.discount_multiplier == null ? '' : String(p.discount_multiplier),
    // 时间窗三件套要么全有要么全无（后端校验：给了倍率必须同时给窗口）。
    discount_window_on: p.window_days != null,
    // 位掩码 → 星期数组。bit0=周日，与 Date.getDay() 同序。
    days_of_week: p.window_days == null ? [] : WEEKDAYS.filter((d) => (p.window_days! & (1 << d)) !== 0),
    start_hour: p.window_start_hour == null ? '0' : String(p.window_start_hour),
    end_hour: p.window_end_hour == null ? '24' : String(p.window_end_hour),
    effective_from: toInputValue(p.effective_from),
    effective_to: toInputValue(p.effective_to),
    enabled: p.enabled,
  };
}

// '' → null（不计价 / 至今 / 无折扣）；其余必须是有限非负数。
function parseOptionalNumber(v: string, label: string, errors: string[], tr: (zh: string, en: string) => string): number | null {
  const s = v.trim();
  if (s === '') return null;
  const n = Number(s);
  if (!Number.isFinite(n) || n < 0) {
    errors.push(tr(`${label}必须是大于等于 0 的数字，留空表示不计价`, `${label} must be a number ≥ 0; leave blank for not priced`));
    return null;
  }
  return n;
}

function toRfc3339(v: string): string {
  // 沿 SessionsObservability 的口径：datetime-local 无时区，按 UTC 提交。
  return v.length === 16 ? `${v}:00Z` : v;
}

// 表单态 → 请求体。返回 errors（空数组 = 可提交）。
function buildInput(
  f: FormState,
  tr: (zh: string, en: string) => string,
): { input: PriceInput | null; errors: string[] } {
  const errors: string[] = [];
  const provider_id = f.provider_id.trim();
  const model = f.model.trim();
  const currency = f.currency.trim().toUpperCase() || 'USD';
  if (!provider_id) errors.push(tr('请填写供应商', 'Provider is required'));
  if (!model) errors.push(tr('请填写模型', 'Model is required'));
  if (!f.effective_from) errors.push(tr('请填写生效起始时间', 'Effective from is required'));

  const prices: Record<PriceFieldKey, number | null> = {
    input_price: null,
    output_price: null,
    cache_read_price: null,
    cache_write_price: null,
  };
  for (const field of PRICE_FIELDS) {
    prices[field.key] = parseOptionalNumber(f[field.key], tr(field.zh, field.en), errors, tr);
  }

  const discount_multiplier = parseOptionalNumber(
    f.discount_multiplier,
    tr('折扣倍率', 'Discount multiplier'),
    errors,
    tr,
  );

  // 时间窗按后端口径校验（usagepricingadmin.Validate）：start ∈ [0,23]、
  // end ∈ [1,24]、start ≠ end。**start > end 是合法的跨午夜窗口**（如
  // 22→06），不是错误——一个"结束必须晚于开始"的校验会把最常见的夜间
  // 折扣形态直接拒掉。
  let window_days: number | null = null;
  let window_start_hour: number | null = null;
  let window_end_hour: number | null = null;
  if (discount_multiplier != null && f.discount_window_on) {
    const start = Number(f.start_hour);
    const end = Number(f.end_hour);
    if (f.days_of_week.length === 0) {
      errors.push(tr('折扣时间窗至少选择一天', 'Pick at least one day for the discount window'));
    }
    const startOk = Number.isInteger(start) && start >= 0 && start <= 23;
    const endOk = Number.isInteger(end) && end >= 1 && end <= 24;
    if (!startOk || !endOk || start === end) {
      errors.push(
        tr(
          '折扣时间窗：开始小时需为 0–23，结束小时需为 1–24，且两者不能相等（开始晚于结束表示跨午夜）',
          'Discount window: start hour 0–23, end hour 1–24, and they must differ (start after end means it wraps past midnight)',
        ),
      );
    }
    // 星期数组 → 位掩码，bit0=周日。
    window_days = f.days_of_week.reduce((mask, d) => mask | (1 << d), 0);
    window_start_hour = start;
    window_end_hour = end;
  }
  // 倍率留空 → 无折扣：时间窗即便勾了也一并丢弃，后端要求倍率与窗口
  // 同时出现，单独的窗口会被拒。
  if (discount_multiplier == null) {
    window_days = null;
    window_start_hour = null;
    window_end_hour = null;
  }

  const effective_to = f.effective_to ? toRfc3339(f.effective_to) : null;
  const effective_from = f.effective_from ? toRfc3339(f.effective_from) : '';
  if (effective_to && effective_from && Date.parse(effective_to) <= Date.parse(effective_from)) {
    errors.push(tr('生效结束时间必须晚于起始时间', 'Effective end must be after start'));
  }

  if (errors.length > 0) return { input: null, errors };
  return {
    input: {
      provider_id,
      model,
      currency,
      ...prices,
      discount_multiplier,
      window_days,
      window_start_hour,
      window_end_hour,
      // window_tz 不提交：后端空串默认 UTC（PriceInput 里是可选字段）。
      // 表单一期不暴露时区选择，列表展示后端回传的实际时区。
      effective_from,
      effective_to,
      // 显式发送：PUT 是整体替换，省略 enabled 服务端会默认 true，
      // 那会在编辑一次无关字段时把已停用的价目悄悄重新启用。
      enabled: f.enabled,
    },
    errors,
  };
}

// ------------------------------------------------------------------ page

export default function PriceTablesPage() {
  const { tr } = useI18n();
  const { isAdmin } = usePermissions();
  const [items, setItems] = useState<Price[]>([]);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // draft = 过滤行正在输入的值；query = 已提交给服务端的值。
  const [draft, setDraft] = useState({ provider: '', model: '' });
  const [query, setQuery] = useState({ provider: '', model: '' });
  // null = 关闭；{ id: null } = 新建；{ id } = 编辑
  const [editing, setEditing] = useState<{ id: number | null; form: FormState } | null>(null);
  const [confirmDelete, setConfirmDelete] = useState<Price | null>(null);
  const [toast, setToast] = useState<{ kind: 'ok' | 'err'; text: string } | null>(null);

  const load = useCallback(async (q: typeof query, silent = false) => {
    if (silent) setRefreshing(true);
    else setLoading(true);
    setError(null);
    try {
      const resp = await listPrices(q);
      // 缺省/空 items 都按"没有价目"处理，绝不补 0 价目行。
      setItems(resp.items ?? []);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setItems([]);
    } finally {
      setLoading(false);
      setRefreshing(false);
    }
  }, []);

  // 权限 gate 对请求同样生效：非 admin 不发 GET（页面本身在下方已
  // 挡掉渲染，但 effect 早于 return 执行，所以这里再判一次 isAdmin）。
  useEffect(() => {
    if (!isAdmin) return;
    void load(query);
  }, [isAdmin, load, query]);

  useEffect(() => {
    if (!toast) return;
    const t = window.setTimeout(() => setToast(null), 5000);
    return () => window.clearTimeout(t);
  }, [toast]);

  const errMsg = (e: unknown) => (e instanceof Error ? e.message : String(e));

  const handleDelete = useCallback(
    async (p: Price) => {
      try {
        await deletePrice(p.id);
        setToast({ kind: 'ok', text: tr(`已删除 ${p.provider_id} / ${p.model} 的价目`, `Deleted price for ${p.provider_id} / ${p.model}`) });
        await load(query);
      } catch (e) {
        setToast({ kind: 'err', text: errMsg(e) });
      }
    },
    [load, query, tr],
  );

  if (!isAdmin) {
    return (
      <>
        <PageHeader title={tr('价目管理', 'Price tables')} />
        <div className="flex flex-1 items-center justify-center px-6">
          <div
            role="alert"
            className="rounded-lg border border-red-500/20 bg-red-500/10 px-3 py-2 text-xs text-red-300"
          >
            {tr('需要管理员权限', 'Admin permission required')}
          </div>
        </div>
      </>
    );
  }

  const applyFilter = (e: FormEvent) => {
    e.preventDefault();
    setQuery({ provider: draft.provider.trim(), model: draft.model.trim() });
  };

  return (
    <>
      <PageHeader
        leading={
          <span className="flex flex-wrap gap-x-3">
            <Link to="/admin/observability" className="hover:text-zinc-300">
              {tr('← 会话观测', '← Session observability')}
            </Link>
            <Link to="/admin/observability/providers" className="hover:text-zinc-300">
              {tr('供应商观测', 'Provider observability')}
            </Link>
            <Link to="/admin/observability/budgets" className="hover:text-zinc-300">
              {tr('预算管理', 'Budgets')}
            </Link>
          </span>
        }
        title={tr('价目管理', 'Price tables')}
        subtitle={tr(
          `供应商 / 模型的 token 单价（${UNIT_ZH}）、折扣与生效区间`,
          `Token unit prices per provider / model (${UNIT_EN}), discounts and effective ranges`,
        )}
        actions={
          <>
            <button
              type="button"
              onClick={() => void load(query, true)}
              className="inline-flex items-center gap-1 rounded-md border border-zinc-700 px-2 py-1 text-xs text-zinc-300 hover:bg-zinc-800/60"
              aria-label={tr('刷新', 'Refresh')}
            >
              <RefreshCw size={12} className={refreshing ? 'animate-spin' : ''} />
              {tr('刷新', 'Refresh')}
            </button>
            <Button variant="primary" onClick={() => setEditing({ id: null, form: emptyForm() })}>
              <Plus size={13} />
              {tr('新建价目', 'New price')}
            </Button>
          </>
        }
        extra={
          <form onSubmit={applyFilter} aria-label={tr('价目过滤', 'Price filter')} className="flex flex-wrap items-center gap-2">
            <label className="flex items-center gap-1.5 text-xs text-zinc-400">
              {tr('供应商', 'Provider')}
              <input
                type="text"
                value={draft.provider}
                onChange={(e) => setDraft((d) => ({ ...d, provider: e.target.value }))}
                placeholder="zhipu"
                className="w-40 rounded-md border border-zinc-800 bg-zinc-950/40 px-2 py-1 text-xs text-zinc-200 placeholder:text-zinc-500 focus:border-zinc-600 focus:outline-none"
              />
            </label>
            <label className="flex items-center gap-1.5 text-xs text-zinc-400">
              {tr('模型', 'Model')}
              <input
                type="text"
                value={draft.model}
                onChange={(e) => setDraft((d) => ({ ...d, model: e.target.value }))}
                placeholder="glm-4-plus"
                className="w-48 rounded-md border border-zinc-800 bg-zinc-950/40 px-2 py-1 text-xs text-zinc-200 placeholder:text-zinc-500 focus:border-zinc-600 focus:outline-none"
              />
            </label>
            <button
              type="submit"
              className="rounded-md border border-zinc-700 px-2.5 py-1 text-xs text-zinc-200 hover:bg-zinc-800/60"
            >
              {tr('应用', 'Apply')}
            </button>
          </form>
        }
      />

      <div className="flex-1 overflow-y-auto px-6 py-4">
        {loading ? (
          <div className="flex h-32 items-center justify-center gap-2 text-sm text-zinc-500">
            <Loader2 size={14} className="animate-spin" /> {tr('加载中…', 'Loading…')}
          </div>
        ) : error ? (
          <div
            role="alert"
            className="rounded-lg border border-red-500/20 bg-red-500/10 px-3 py-2 text-xs text-red-300"
          >
            {error}
          </div>
        ) : items.length === 0 ? (
          <div className="rounded-2xl surface-card p-8 text-center text-sm text-zinc-500">
            {tr('暂无价目', 'No price entries yet')}
          </div>
        ) : (
          <div className="rounded-xl surface-card overflow-x-auto">
            <table className="w-full min-w-[980px] text-left text-xs">
              <thead>
                <tr className="border-b border-zinc-800 text-[11px] text-zinc-500">
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('供应商', 'Provider')}</th>
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('模型', 'Model')}</th>
                  {PRICE_FIELDS.map((f) => (
                    <th scope="col" key={f.key} className="px-4 py-2.5 text-right font-medium">
                      <div>{tr(f.zh, f.en)}</div>
                      <div className="font-normal text-zinc-600">{tr(UNIT_ZH, UNIT_EN)}</div>
                    </th>
                  ))}
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('折扣', 'Discount')}</th>
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('生效区间', 'Effective range')}</th>
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('状态', 'Status')}</th>
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('币种', 'Currency')}</th>
                  <th scope="col" className="px-4 py-2.5 text-right font-medium">
                    <span className="sr-only">{tr('操作', 'Actions')}</span>
                  </th>
                </tr>
              </thead>
              <tbody aria-label={tr('价目列表', 'Price list')}>
                {items.map((p) => (
                  <PriceRow
                    key={p.id}
                    price={p}
                    onEdit={() => setEditing({ id: p.id, form: toForm(p) })}
                    onDelete={() => setConfirmDelete(p)}
                  />
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {editing && (
        <PriceEditor
          id={editing.id}
          form={editing.form}
          onChange={(patch) => setEditing((cur) => (cur ? { ...cur, form: { ...cur.form, ...patch } } : cur))}
          onClose={() => setEditing(null)}
          onSaved={async () => {
            setEditing(null);
            await load(query);
          }}
        />
      )}

      <Modal
        open={confirmDelete !== null}
        onClose={() => setConfirmDelete(null)}
        size="sm"
        title={tr('删除价目？', 'Delete price?')}
        footer={
          <>
            <Button onClick={() => setConfirmDelete(null)} variant="ghost">
              {tr('取消', 'Cancel')}
            </Button>
            <Button
              onClick={() => {
                const p = confirmDelete;
                setConfirmDelete(null);
                if (p) void handleDelete(p);
              }}
              variant="danger"
            >
              <Trash2 size={12} />
              {tr('确认删除', 'Delete')}
            </Button>
          </>
        }
      >
        {confirmDelete && (
          <p className="text-sm text-zinc-300">
            {tr(
              `将删除 ${confirmDelete.provider_id} / ${confirmDelete.model} 在 ${formatRange(confirmDelete, tr)} 的价目。删除后该区间内的用量将无法计算成本。`,
              `This deletes the price for ${confirmDelete.provider_id} / ${confirmDelete.model} over ${formatRange(confirmDelete, tr)}. Usage in that range can no longer be costed.`,
            )}
          </p>
        )}
      </Modal>

      {toast && (
        <div
          role="status"
          className={
            toast.kind === 'ok'
              ? 'fixed bottom-6 right-6 z-50 max-w-sm rounded-lg bg-emerald-500/15 px-4 py-2.5 text-sm text-emerald-200 shadow-2xl ring-1 ring-inset ring-emerald-500/40'
              : 'fixed bottom-6 right-6 z-50 max-w-sm rounded-lg bg-red-500/15 px-4 py-2.5 text-sm text-red-200 shadow-2xl ring-1 ring-inset ring-red-500/40'
          }
        >
          {toast.text}
        </div>
      )}
    </>
  );
}

// ------------------------------------------------------------------- row

function formatMoney(n: number): string {
  return String(n);
}

function formatPrice(p: Price, key: PriceFieldKey, tr: (zh: string, en: string) => string): string {
  const v = p[key];
  return v == null ? tr(NOT_PRICED_ZH, NOT_PRICED_EN) : `${p.currency} ${formatMoney(v)}`;
}

function formatRange(p: Price, tr: (zh: string, en: string) => string): string {
  const from = formatTime(p.effective_from);
  const to = p.effective_to ? formatTime(p.effective_to) : tr('至今', 'now');
  return `${from} → ${to}`;
}

function formatTime(iso: string): string {
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return iso;
  return iso.slice(0, 16).replace('T', ' ');
}

const DAY_ZH = ['日', '一', '二', '三', '四', '五', '六'];
const DAY_EN = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];

// 位掩码 → 星期序号数组（bit0=周日）。
function daysFromMask(mask: number): number[] {
  return WEEKDAYS.filter((d) => (mask & (1 << d)) !== 0);
}

function formatDiscount(p: Price, tr: (zh: string, en: string) => string): string {
  if (p.discount_multiplier == null) return tr('无折扣', 'none');
  const m = tr(`× ${p.discount_multiplier}`, `× ${p.discount_multiplier}`);
  if (p.window_days == null || p.window_start_hour == null || p.window_end_hour == null) {
    return tr(`${m}（全程）`, `${m} (all hours)`);
  }
  const dayList = daysFromMask(p.window_days);
  const days = dayList.map((d) => (DAY_ZH[d] ?? String(d))).join('/');
  const daysEn = dayList.map((d) => (DAY_EN[d] ?? String(d))).join('/');
  // start > end 是跨午夜窗口（后端口径），用 ≥ 标出来才不会读成"结束早于开始"。
  const arrow = p.window_start_hour > p.window_end_hour ? '≥' : '–';
  // 时间窗按 window_tz 解释，不是浏览器时区——标出来，否则运营会按本地
  // 时间去核对一个 UTC 的窗口。
  const tz = p.window_tz || 'UTC';
  return tr(
    `${m}（周${days} ${p.window_start_hour}${arrow}${p.window_end_hour} 时，${tz}）`,
    `${m} (${daysEn} ${p.window_start_hour}:00${arrow}${p.window_end_hour}:00 ${tz})`,
  );
}

function PriceRow({
  price,
  onEdit,
  onDelete,
}: {
  price: Price;
  onEdit: () => void;
  onDelete: () => void;
}) {
  const { tr } = useI18n();
  return (
    <tr className="border-b border-zinc-800/60 last:border-b-0 hover:bg-zinc-800/30">
      <td className="px-4 py-2.5 font-mono text-zinc-200" title={price.provider_id}>
        {price.provider_id}
      </td>
      <td className="px-4 py-2.5 font-mono text-zinc-200" title={price.model}>
        {price.model}
      </td>
      {PRICE_FIELDS.map((f) => {
        const v = price[f.key];
        return (
          <td key={f.key} className={`px-4 py-2.5 text-right font-mono ${v == null ? 'text-zinc-500' : 'text-zinc-200'}`}>
            {formatPrice(price, f.key, tr)}
          </td>
        );
      })}
      <td className="px-4 py-2.5 text-zinc-300">{formatDiscount(price, tr)}</td>
      <td className="whitespace-nowrap px-4 py-2.5 font-mono text-[11px] text-zinc-400">{formatRange(price, tr)}</td>
      <td className="px-4 py-2.5">
        <Chip tone={price.enabled ? 'success' : 'default'} dense>
          {price.enabled ? tr('启用', 'enabled') : tr('停用', 'disabled')}
        </Chip>
      </td>
      <td className="px-4 py-2.5 font-mono text-zinc-300">{price.currency}</td>
      <td className="whitespace-nowrap px-4 py-2.5 text-right">
        <button
          type="button"
          onClick={onEdit}
          aria-label={tr(`编辑 ${price.provider_id} / ${price.model} 的价目`, `Edit price for ${price.provider_id} / ${price.model}`)}
          className="rounded-md p-1.5 text-zinc-400 hover:bg-zinc-800 hover:text-zinc-100"
        >
          <Pencil size={13} />
        </button>
        <button
          type="button"
          onClick={onDelete}
          aria-label={tr(`删除 ${price.provider_id} / ${price.model} 的价目`, `Delete price for ${price.provider_id} / ${price.model}`)}
          className="rounded-md p-1.5 text-zinc-400 hover:bg-zinc-800 hover:text-red-300"
        >
          <Trash2 size={13} />
        </button>
      </td>
    </tr>
  );
}

// ---------------------------------------------------------------- editor

const INPUT_CLS =
  'w-full rounded-md border border-zinc-800 bg-zinc-950/40 px-2 py-1 text-xs text-zinc-200 placeholder:text-zinc-600 focus:border-zinc-600 focus:outline-none';

function PriceEditor({
  id,
  form,
  onChange,
  onClose,
  onSaved,
}: {
  id: number | null;
  form: FormState;
  onChange: (patch: Partial<FormState>) => void;
  onClose: () => void;
  // 无参数：实现只是关闭表单并重新拉列表。PUT 只回 {ok, id} 不回整行，
  // 这里带一个 saved 参数会让调用方误以为能拿到保存后的行。
  onSaved: () => void | Promise<void>;
}) {
  const { tr } = useI18n();
  const [saving, setSaving] = useState(false);
  // 表单级错误（含区间重叠）：贴着字段展示，不弹泛化 toast。
  const [formErrors, setFormErrors] = useState<string[]>([]);
  const [overlap, setOverlap] = useState<string | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const { input, errors } = buildInput(form, tr);
    setOverlap(null);
    setFormErrors(errors);
    if (!input) return;
    setSaving(true);
    try {
      if (id == null) {
        await createPrice(input);
      } else {
        await updatePrice(id, input);
      }
      await onSaved();
    } catch (e) {
      if (isPriceOverlapError(e)) {
        setOverlap(e instanceof Error ? e.message : String(e));
      } else {
        setFormErrors([e instanceof Error ? e.message : String(e)]);
      }
    } finally {
      setSaving(false);
    }
  };

  const toggleDay = (d: number) =>
    onChange({
      days_of_week: form.days_of_week.includes(d)
        ? form.days_of_week.filter((x) => x !== d)
        : [...form.days_of_week, d],
    });

  const discountValue = form.discount_multiplier.trim();

  return (
    <Modal
      open
      onClose={onClose}
      size="lg"
      title={id == null ? tr('新建价目', 'New price') : tr('编辑价目', 'Edit price')}
      footer={
        <>
          <Button onClick={onClose} variant="ghost" disabled={saving}>
            {tr('取消', 'Cancel')}
          </Button>
          <Button type="submit" form="price-form" variant="primary" disabled={saving}>
            {saving ? <Loader2 size={12} className="animate-spin" /> : null}
            {tr('保存', 'Save')}
          </Button>
        </>
      }
    >
      <form id="price-form" onSubmit={(e) => void submit(e)} className="space-y-4" noValidate>
        {overlap && (
          <div
            role="alert"
            data-testid="price-overlap-error"
            className="rounded-lg border border-red-500/30 bg-red-500/10 px-3 py-2 text-xs text-red-200"
          >
            <div className="font-semibold">
              {tr('生效区间与已有价目重叠', 'Effective range overlaps an existing price')}
            </div>
            <div className="mt-0.5">{overlap}</div>
            <div className="mt-1 text-red-200/70">
              {tr(
                '同一供应商 / 模型的价目区间不能重叠。请调整生效时间，或先删除 / 结束已有的价目。',
                'Prices for the same provider / model cannot overlap. Adjust the effective times, or delete / end the existing price first.',
              )}
            </div>
          </div>
        )}

        {formErrors.length > 0 && (
          <div
            role="alert"
            data-testid="price-form-error"
            className="rounded-lg border border-red-500/30 bg-red-500/10 px-3 py-2 text-xs text-red-200"
          >
            <ul className="list-disc space-y-0.5 pl-4">
              {formErrors.map((m) => (
                <li key={m}>{m}</li>
              ))}
            </ul>
          </div>
        )}

        <div className="grid grid-cols-2 gap-3">
          <Field label={tr('供应商（provider）', 'Provider')} required>
            <input
              type="text"
              value={form.provider_id}
              onChange={(e) => onChange({ provider_id: e.target.value })}
              placeholder="zhipu"
              required
              className={INPUT_CLS}
            />
          </Field>
          <Field label={tr('模型（model）', 'Model')} required>
            <input
              type="text"
              value={form.model}
              onChange={(e) => onChange({ model: e.target.value })}
              placeholder="glm-4-plus"
              required
              className={INPUT_CLS}
            />
          </Field>
          <Field label={tr('币种', 'Currency')} required>
            <input
              type="text"
              value={form.currency}
              onChange={(e) => onChange({ currency: e.target.value })}
              placeholder="USD"
              required
              className={`${INPUT_CLS} uppercase`}
            />
          </Field>
          <Field as="div" label={tr('状态', 'Status')}>
            <label className="flex h-[26px] items-center gap-2 text-xs text-zinc-300">
              <input
                type="checkbox"
                checked={form.enabled}
                onChange={(e) => onChange({ enabled: e.target.checked })}
              />
              {tr('启用', 'enabled')}
            </label>
          </Field>
        </div>

        <fieldset className="rounded-lg border border-zinc-800 p-3">
          <legend className="px-1 text-xs font-medium text-zinc-300">
            {tr(`单价（${UNIT_ZH}）`, `Unit prices (${UNIT_EN})`)}
          </legend>
          <p className="mb-2 text-[11px] text-amber-300/90">
            {tr(
              `单位是${UNIT_ZH}。留空表示该项不计价，不是 0；填 0 表示该项免费。`,
              `Unit is ${UNIT_EN}. Leave blank for "not priced", not 0; enter 0 to mean free.`,
            )}
          </p>
          <div className="grid grid-cols-2 gap-3">
            {PRICE_FIELDS.map((f) => (
              <Field key={f.key} label={tr(f.zh, f.en)}>
                <div className="flex items-center gap-2">
                  <input
                    type="text"
                    inputMode="decimal"
                    value={form[f.key]}
                    onChange={(e) => onChange({ [f.key]: e.target.value })}
                    placeholder={tr('不计价', 'not priced')}
                    aria-label={`${tr(f.zh, f.en)}（${tr(UNIT_ZH, UNIT_EN)}）`}
                    className={INPUT_CLS}
                  />
                  <span className="shrink-0 text-[11px] text-zinc-500">{tr(`/ ${UNIT_ZH}`, `/ ${UNIT_EN}`)}</span>
                </div>
              </Field>
            ))}
          </div>
        </fieldset>

        <fieldset className="rounded-lg border border-zinc-800 p-3">
          <legend className="px-1 text-xs font-medium text-zinc-300">{tr('折扣（可选）', 'Discount (optional)')}</legend>
          <div className="grid grid-cols-2 gap-3">
            <Field
              label={tr('折扣倍率', 'Discount multiplier')}
              hint={tr('如 0.5 = 半价；留空 = 无折扣', 'e.g. 0.5 = half price; blank = no discount')}
            >
              <input
                type="text"
                inputMode="decimal"
                value={form.discount_multiplier}
                onChange={(e) => onChange({ discount_multiplier: e.target.value })}
                placeholder={tr('无折扣', 'none')}
                className={INPUT_CLS}
              />
            </Field>
            <Field as="div" label={tr('时间窗', 'Window')}>
              <label className="flex h-[26px] items-center gap-2 text-xs text-zinc-300">
                <input
                  type="checkbox"
                  checked={form.discount_window_on}
                  disabled={discountValue === ''}
                  onChange={(e) => onChange({ discount_window_on: e.target.checked })}
                />
                {tr('仅在指定时间段生效', 'only during a weekly window')}
              </label>
            </Field>
          </div>
          {form.discount_window_on && discountValue !== '' && (
            <div className="mt-3 space-y-2">
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="mr-1 text-[11px] text-zinc-500">{tr('每周', 'Days')}</span>
                {WEEKDAYS.map((d) => (
                  <label
                    key={d}
                    className={cn(
                      'flex items-center gap-1 rounded border px-1.5 py-0.5 text-[11px] text-zinc-300',
                      form.days_of_week.includes(d) ? 'border-zinc-500 bg-zinc-800' : 'border-zinc-800',
                    )}
                  >
                    <input
                      type="checkbox"
                      checked={form.days_of_week.includes(d)}
                      onChange={() => toggleDay(d)}
                      aria-label={tr(`周${DAY_ZH[d]}`, DAY_EN[d])}
                    />
                    {tr(DAY_ZH[d], DAY_EN[d])}
                  </label>
                ))}
              </div>
              <div className="flex items-center gap-2 text-xs text-zinc-300">
                <span>{tr('每天', 'Daily')}</span>
                <input
                  type="number"
                  min={0}
                  max={24}
                  value={form.start_hour}
                  onChange={(e) => onChange({ start_hour: e.target.value })}
                  aria-label={tr('开始小时', 'Start hour')}
                  className={`${INPUT_CLS} w-20`}
                />
                <span>{tr('时至', 'to')}</span>
                <input
                  type="number"
                  min={0}
                  max={24}
                  value={form.end_hour}
                  onChange={(e) => onChange({ end_hour: e.target.value })}
                  aria-label={tr('结束小时', 'End hour')}
                  className={`${INPUT_CLS} w-20`}
                />
                <span>{tr('时（UTC）', ':00 (UTC)')}</span>
              </div>
            </div>
          )}
        </fieldset>

        <div className="grid grid-cols-2 gap-3">
          <Field label={tr('生效起始', 'Effective from')} required>
            <input
              type="datetime-local"
              value={form.effective_from}
              onChange={(e) => onChange({ effective_from: e.target.value })}
              required
              className={INPUT_CLS}
            />
          </Field>
          <Field label={tr('生效结束', 'Effective to')} hint={tr('留空 = 至今', 'blank = open-ended')}>
            <input
              type="datetime-local"
              value={form.effective_to}
              onChange={(e) => onChange({ effective_to: e.target.value })}
              className={INPUT_CLS}
            />
          </Field>
        </div>
        <p className="text-[11px] text-zinc-600">
          {tr('时间按 UTC 提交。', 'Times are submitted as UTC.')}
        </p>
      </form>
    </Modal>
  );
}

function Field({
  label,
  required,
  hint,
  as = 'label',
  children,
}: {
  label: string;
  required?: boolean;
  hint?: string;
  as?: 'label' | 'div';
  children: ReactNode;
}) {
  // as="div" 用于内部自带 <label> 的字段（复选框），避免 label 嵌套 label。
  const Tag = as;
  return (
    <Tag className="block">
      <span className="mb-1 block text-[11px] text-zinc-500">
        {label}
        {required && <span className="text-red-400"> *</span>}
        {hint && <span className="ml-1 text-zinc-600">（{hint}）</span>}
      </span>
      {children}
    </Tag>
  );
}
