// Budgets — AI 预算管理（ai-observability task 4.3 的管理界面）。
// 路由 /admin/observability/budgets（AdminLayout rail "AI 观测" 下的子项）。
//
// 结构：
//   列表    —— 每行一条预算：名称 / 范围 / 周期 / token 与成本上限 /
//              动作 / 状态（启用 + 已阻断）/ 当前窗口用量进度。
//   编辑器  —— Modal 表单，新建与编辑共用。
//
// wire 字段名、枚举与表单态 ↔ 请求体的换算全部在 @/api/budgets（后端
// DTO 尚未定稿，出入只改那个文件）。本文件只做布局与交互。
//
// 两条展示纪律：
//   - 用量缺数据时显示"暂无用量"，不补 0%；上限为 null 的那项不显示进度条。
//   - 前端只展示百分比，**不自己判定"已超限"**——恰好 100% 算不算超限
//     由后端定；只有后端回了 blocked 才显示"已阻断"。
import { useCallback, useEffect, useState, type FormEvent, type ReactNode } from 'react';
import { Link } from 'react-router-dom';
import { Loader2, Pencil, Plus, RefreshCw, Trash2 } from 'lucide-react';
import { cn } from '@/lib/cn';
import { Modal } from '@/components/Modal';
import { Button, Chip, PageHeader } from '@/components/ui';
import { useI18n } from '@/i18n/locale';
import { usePermissions } from '@/store/me';
import {
  ACTION_OPTIONS,
  actionLabel,
  budgetLabel,
  budgetToForm,
  buildBudgetInput,
  createBudget,
  deleteBudget,
  emptyBudgetForm,
  getUsageRatio,
  isBudgetConflictError,
  listBudgets,
  PERIOD_OPTIONS,
  periodLabel,
  SCOPE_TYPE_OPTIONS,
  scopeTypeLabel,
  updateBudget,
  type Budget,
  type BudgetFormState,
  type UsageRatio,
} from '@/api/budgets';

export default function BudgetsPage() {
  const { tr } = useI18n();
  const { isAdmin } = usePermissions();
  const [items, setItems] = useState<Budget[]>([]);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // null = 关闭；{ id: null } = 新建；{ id } = 编辑
  const [editing, setEditing] = useState<{ id: number | null; form: BudgetFormState } | null>(null);
  const [confirmDelete, setConfirmDelete] = useState<Budget | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [toast, setToast] = useState<{ kind: 'ok' | 'err'; text: string } | null>(null);

  const load = useCallback(async (silent = false) => {
    if (silent) setRefreshing(true);
    else setLoading(true);
    setError(null);
    try {
      const resp = await listBudgets();
      // 缺省/空 items 都按"没有预算"处理，绝不补空行。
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
    void load();
  }, [isAdmin, load]);

  useEffect(() => {
    if (!toast) return;
    const t = window.setTimeout(() => setToast(null), 5000);
    return () => window.clearTimeout(t);
  }, [toast]);

  const errMsg = (e: unknown) => (e instanceof Error ? e.message : String(e));

  const handleDelete = useCallback(
    async (b: Budget) => {
      setDeleting(true);
      try {
        await deleteBudget(b.id);
        setToast({ kind: 'ok', text: tr(`已删除预算 ${budgetLabel(b)}`, `Deleted budget ${budgetLabel(b)}`) });
        await load();
      } catch (e) {
        setToast({ kind: 'err', text: errMsg(e) });
      } finally {
        setDeleting(false);
      }
    },
    [load, tr],
  );

  if (!isAdmin) {
    return (
      <>
        <PageHeader title={tr('预算管理', 'Budgets')} />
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
            <Link to="/admin/observability/prices" className="hover:text-zinc-300">
              {tr('价目管理', 'Price tables')}
            </Link>
          </span>
        }
        title={tr('预算管理', 'Budgets')}
        subtitle={tr('按范围 × 周期的 token / 成本上限；超限后告警或走审批阻断', 'Token / cost limits per scope × period; alert or approval-gated block on breach')}
        actions={
          <>
            <button
              type="button"
              onClick={() => void load(true)}
              className="inline-flex items-center gap-1 rounded-md border border-zinc-700 px-2 py-1 text-xs text-zinc-300 hover:bg-zinc-800/60"
              aria-label={tr('刷新', 'Refresh')}
            >
              <RefreshCw size={12} className={refreshing ? 'animate-spin' : ''} />
              {tr('刷新', 'Refresh')}
            </button>
            <Button variant="primary" onClick={() => setEditing({ id: null, form: emptyBudgetForm() })}>
              <Plus size={13} />
              {tr('新建预算', 'New budget')}
            </Button>
          </>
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
            {tr('暂无预算', 'No budgets yet')}
          </div>
        ) : (
          <div className="rounded-xl surface-card overflow-x-auto">
            <table className="w-full min-w-[980px] text-left text-xs">
              <thead>
                <tr className="border-b border-zinc-800 text-[11px] text-zinc-500">
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('名称', 'Name')}</th>
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('范围', 'Scope')}</th>
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('周期', 'Period')}</th>
                  <th scope="col" className="px-4 py-2.5 text-right font-medium">{tr('Token 上限', 'Token limit')}</th>
                  <th scope="col" className="px-4 py-2.5 text-right font-medium">{tr('成本上限（USD）', 'Cost limit (USD)')}</th>
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('动作', 'Action')}</th>
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('状态', 'Status')}</th>
                  <th scope="col" className="px-4 py-2.5 font-medium">{tr('当前窗口用量', 'Current window usage')}</th>
                  <th scope="col" className="px-4 py-2.5 text-right font-medium">
                    <span className="sr-only">{tr('操作', 'Actions')}</span>
                  </th>
                </tr>
              </thead>
              <tbody aria-label={tr('预算列表', 'Budget list')}>
                {items.map((b) => (
                  <BudgetRow
                    key={b.id}
                    budget={b}
                    onEdit={() => setEditing({ id: b.id, form: budgetToForm(b) })}
                    onDelete={() => setConfirmDelete(b)}
                  />
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {editing && (
        <BudgetEditor
          id={editing.id}
          form={editing.form}
          onChange={(patch) => setEditing((cur) => (cur ? { ...cur, form: { ...cur.form, ...patch } } : cur))}
          onClose={() => setEditing(null)}
          onSaved={async () => {
            setEditing(null);
            await load();
          }}
        />
      )}

      <Modal
        open={confirmDelete !== null}
        onClose={() => {
          if (!deleting) setConfirmDelete(null);
        }}
        size="sm"
        title={tr('删除预算？', 'Delete budget?')}
        footer={
          <>
            <Button onClick={() => setConfirmDelete(null)} variant="ghost" disabled={deleting}>
              {tr('取消', 'Cancel')}
            </Button>
            <Button
              onClick={() => {
                const b = confirmDelete;
                setConfirmDelete(null);
                if (b) void handleDelete(b);
              }}
              variant="danger"
              disabled={deleting}
            >
              <Trash2 size={12} />
              {tr('确认删除', 'Delete')}
            </Button>
          </>
        }
      >
        {confirmDelete && (
          <div className="space-y-2 text-sm text-zinc-300">
            <p>
              {tr(
                `将删除预算 ${budgetLabel(confirmDelete)}（${scopeTypeLabel(confirmDelete.scope_type, tr)} / ${periodLabel(confirmDelete.period, tr)}）。删除后该范围在本周期内不再受此预算约束。`,
                `This deletes the budget ${budgetLabel(confirmDelete)} (${scopeTypeLabel(confirmDelete.scope_type, tr)} / ${periodLabel(confirmDelete.period, tr)}). The scope is no longer capped by this budget.`,
              )}
            </p>
            {confirmDelete.blocked && (
              <p
                role="alert"
                className="rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-200"
              >
                {tr(
                  '该预算当前处于"已阻断"状态：删除会解除阻断，该范围的调用将恢复放行。',
                  'This budget is currently blocked: deleting it lifts the block and calls in this scope resume.',
                )}
              </p>
            )}
          </div>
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

function formatCount(n: number): string {
  // 整数不带小数位；大数加千分位。
  return n.toLocaleString('en-US', { maximumFractionDigits: 2 });
}

function formatUsd(n: number): string {
  return n.toFixed(4).replace(/\.?0+$/, '');
}

function formatWindow(iso: string | null | undefined): string {
  if (!iso) return '';
  return iso.slice(0, 16).replace('T', ' ');
}

// 一条进度（token 或成本）。null 上限 → 不渲染；缺已用 → "暂无用量"。
function UsageBar({
  budget,
  kind,
  label,
  format,
}: {
  budget: Budget;
  kind: 'tokens' | 'cost';
  label: string;
  format: (n: number) => string;
}) {
  const { tr } = useI18n();
  const ratio: UsageRatio = getUsageRatio(budget, kind);
  if (ratio.kind === 'no_limit') return null;
  // no_data / cost_unknown 都没有可画的条，也都不给 aria-valuenow。
  // 判别写在分支条件上而不是经一个中间变量，否则 TS 无法把 else
  // 分支里的 ratio 收窄到 'ok'。
  let body: ReactNode;
  if (ratio.kind === 'no_data' || ratio.kind === 'cost_unknown') {
    body = (
      <span className="text-[11px] text-zinc-500">
        {ratio.kind === 'no_data' ? tr('暂无用量', 'No usage data') : tr('无成本数据', 'No cost data')}
        {' / '}
        {format(ratio.limit)}
      </span>
    );
  } else {
    body = (
      <span className="font-mono text-[11px] text-zinc-300">
        <span className="font-semibold">{ratio.percent.toFixed(1)}%</span>
        {` · ${format(ratio.used)} / ${format(ratio.limit)}`}
      </span>
    );
  }
  return (
    <div className="min-w-[180px]" data-testid={`usage-${kind}`}>
      <div className="flex items-baseline justify-between gap-2">
        <span className="text-[11px] text-zinc-500">{label}</span>
        {body}
      </div>
      <div
        role="progressbar"
        aria-label={label}
        aria-valuetext={
          ratio.kind === 'ok'
            ? `${ratio.percent.toFixed(1)}%`
            : ratio.kind === 'no_data'
              ? tr('暂无用量', 'No usage data')
              : tr('无成本数据', 'No cost data')
        }
        aria-valuemin={0}
        aria-valuemax={100}
        // 缺数据时不给 aria-valuenow（否则读屏会读成 0%）。
        {...(ratio.kind === 'ok'
          ? { 'aria-valuenow': Math.min(100, Math.round(ratio.percent * 10) / 10) }
          : {})}
        className="mt-1 h-1.5 w-full overflow-hidden rounded-full bg-zinc-800"
      >
        {ratio.kind === 'ok' && (
          <div
            className={cn(
              'h-full rounded-full',
              // 颜色只是视觉提示，不是"超限"判定。
              ratio.percent >= 100 ? 'bg-red-400' : ratio.percent >= 80 ? 'bg-amber-400' : 'bg-emerald-500',
            )}
            style={{ width: `${Math.min(100, ratio.percent)}%` }}
          />
        )}
      </div>
    </div>
  );
}

function BudgetRow({
  budget,
  onEdit,
  onDelete,
}: {
  budget: Budget;
  onEdit: () => void;
  onDelete: () => void;
}) {
  const { tr } = useI18n();
  const label = budgetLabel(budget);
  // 成本是逐行 reported 优先、回退 computed 之后的合计，没有单一来源可标。
  // 有意义的是 cost_known：false 表示窗口内没有任何带成本的行。
  const window = budget.usage?.window_start || budget.usage?.window_end;
  return (
    <tr className="border-b border-zinc-800/60 last:border-b-0 hover:bg-zinc-800/30">
      <td className="max-w-[200px] truncate px-4 py-2.5 text-zinc-200" title={budget.name || undefined}>
        {budget.name || <span className="text-zinc-600">—</span>}
      </td>
      <td className="whitespace-nowrap px-4 py-2.5 text-zinc-300">
        <Chip dense>{scopeTypeLabel(budget.scope_type, tr)}</Chip>{' '}
        <span className="font-mono text-zinc-200">{budget.scope_id}</span>
      </td>
      <td className="whitespace-nowrap px-4 py-2.5 text-zinc-300">{periodLabel(budget.period, tr)}</td>
      <td className={`px-4 py-2.5 text-right font-mono ${budget.token_limit == null ? 'text-zinc-500' : 'text-zinc-200'}`}>
        {budget.token_limit == null ? tr('不设上限', 'no limit') : formatCount(budget.token_limit)}
      </td>
      <td className={`px-4 py-2.5 text-right font-mono ${budget.cost_limit_usd == null ? 'text-zinc-500' : 'text-zinc-200'}`}>
        {budget.cost_limit_usd == null ? tr('不设上限', 'no limit') : formatUsd(budget.cost_limit_usd)}
      </td>
      <td className="whitespace-nowrap px-4 py-2.5 text-zinc-300">{actionLabel(budget.action, tr)}</td>
      <td className="whitespace-nowrap px-4 py-2.5">
        <Chip tone={budget.enabled ? 'success' : 'default'} dense>
          {budget.enabled ? tr('启用', 'enabled') : tr('停用', 'disabled')}
        </Chip>
        {budget.blocked && (
          <>
            {' '}
            <Chip tone="danger" dense>
              {tr('已阻断', 'blocked')}
            </Chip>
          </>
        )}
      </td>
      <td className="px-4 py-2.5">
        <div className="space-y-1.5">
          <UsageBar budget={budget} kind="tokens" label={tr('Token', 'Token')} format={formatCount} />
          <UsageBar
            budget={budget}
            kind="cost"
            label={tr('成本（USD）', 'Cost (USD)')}
            format={formatUsd}
          />
          {window && (
            <div className="text-[10px] text-zinc-600">
              {tr('窗口 ', 'Window ')}
              {formatWindow(budget.usage?.window_start)} → {formatWindow(budget.usage?.window_end)}
            </div>
          )}
        </div>
      </td>
      <td className="whitespace-nowrap px-4 py-2.5 text-right">
        <button
          type="button"
          onClick={onEdit}
          aria-label={tr(`编辑预算 ${label}`, `Edit budget ${label}`)}
          className="rounded-md p-1.5 text-zinc-400 hover:bg-zinc-800 hover:text-zinc-100"
        >
          <Pencil size={13} />
        </button>
        <button
          type="button"
          onClick={onDelete}
          aria-label={tr(`删除预算 ${label}`, `Delete budget ${label}`)}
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

function BudgetEditor({
  id,
  form,
  onChange,
  onClose,
  onSaved,
}: {
  id: number | null;
  form: BudgetFormState;
  onChange: (patch: Partial<BudgetFormState>) => void;
  onClose: () => void;
  // 无参数：实现只是关闭表单并重新拉列表。PUT 只回 {ok, id} 不回整行。
  onSaved: () => void | Promise<void>;
}) {
  const { tr } = useI18n();
  const [saving, setSaving] = useState(false);
  // 表单级错误（含 scope+period 重复）：贴着表单展示，不弹泛化 toast。
  const [formErrors, setFormErrors] = useState<string[]>([]);
  const [conflict, setConflict] = useState<string | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const { input, errors } = buildBudgetInput(form, tr);
    setConflict(null);
    setFormErrors(errors);
    if (!input) return;
    try {
      setSaving(true);
      if (id == null) {
        await createBudget(input);
      } else {
        await updateBudget(id, input);
      }
      await onSaved();
    } catch (e) {
      if (isBudgetConflictError(e)) {
        setConflict(e instanceof Error ? e.message : String(e));
      } else {
        setFormErrors([e instanceof Error ? e.message : String(e)]);
      }
    } finally {
      setSaving(false);
    }
  };

  const bothLimitsBlank = form.token_limit.trim() === '' && form.cost_limit_usd.trim() === '';

  return (
    <Modal
      open
      onClose={onClose}
      size="lg"
      title={id == null ? tr('新建预算', 'New budget') : tr('编辑预算', 'Edit budget')}
      footer={
        <>
          <Button onClick={onClose} variant="ghost" disabled={saving}>
            {tr('取消', 'Cancel')}
          </Button>
          <Button type="submit" form="budget-form" variant="primary" disabled={saving}>
            {saving ? <Loader2 size={12} className="animate-spin" /> : null}
            {tr('保存', 'Save')}
          </Button>
        </>
      }
    >
      <form id="budget-form" onSubmit={(e) => void submit(e)} className="space-y-4" noValidate>
        {conflict && (
          <div
            role="alert"
            data-testid="budget-conflict-error"
            className="rounded-lg border border-red-500/30 bg-red-500/10 px-3 py-2 text-xs text-red-200"
          >
            <div className="font-semibold">
              {tr('同一范围在同一周期内已有预算', 'This scope already has a budget for this period')}
            </div>
            <div className="mt-0.5">{conflict}</div>
            <div className="mt-1 text-red-200/70">
              {tr(
                '请改用已有的那条预算（在列表里编辑），或换一个范围 / 周期。',
                'Edit the existing budget from the list instead, or pick another scope / period.',
              )}
            </div>
          </div>
        )}

        {formErrors.length > 0 && (
          <div
            role="alert"
            data-testid="budget-form-error"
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
          <Field label={tr('范围类型（scope_type）', 'Scope type')} required as="div">
            <select
              aria-label={tr('范围类型（scope_type）', 'Scope type')}
              value={form.scope_type}
              onChange={(e) => onChange({ scope_type: e.target.value as BudgetFormState['scope_type'] })}
              className={INPUT_CLS}
            >
              {SCOPE_TYPE_OPTIONS.map((o) => (
                <option key={o.value} value={o.value}>
                  {tr(o.zh, o.en)}
                </option>
              ))}
            </select>
          </Field>
          <Field label={tr('范围 ID（scope_id）', 'Scope ID')} required hint={tr('如用户 ID / 团队 ID', 'e.g. user / team ID')}>
            <input
              type="text"
              value={form.scope_id}
              onChange={(e) => onChange({ scope_id: e.target.value })}
              placeholder="team-42"
              required
              className={`${INPUT_CLS} font-mono`}
            />
          </Field>
          <Field label={tr('周期（period）', 'Period')} required as="div">
            <select
              aria-label={tr('周期（period）', 'Period')}
              value={form.period}
              onChange={(e) => onChange({ period: e.target.value as BudgetFormState['period'] })}
              className={INPUT_CLS}
            >
              {PERIOD_OPTIONS.map((o) => (
                <option key={o.value} value={o.value}>
                  {tr(o.zh, o.en)}
                </option>
              ))}
            </select>
          </Field>
          <Field label={tr('名称（可选）', 'Name (optional)')}>
            <input
              type="text"
              value={form.name}
              onChange={(e) => onChange({ name: e.target.value })}
              placeholder={tr('如：数据平台组月度', 'e.g. Data platform monthly')}
              className={INPUT_CLS}
            />
          </Field>
        </div>

        <fieldset className="rounded-lg border border-zinc-800 p-3">
          <legend className="px-1 text-xs font-medium text-zinc-300">{tr('上限', 'Limits')}</legend>
          <p className="mb-2 text-[11px] text-zinc-500">
            {tr(
              '留空表示不设该项上限，不是 0。两项至少填一项。',
              'Leave blank for "no limit", not 0. Fill in at least one.',
            )}
          </p>
          <div className="grid grid-cols-2 gap-3">
            <Field label={tr('Token 上限', 'Token limit')}>
              <input
                type="text"
                inputMode="numeric"
                value={form.token_limit}
                onChange={(e) => onChange({ token_limit: e.target.value })}
                placeholder={tr('不设上限', 'no limit')}
                className={INPUT_CLS}
              />
            </Field>
            <Field label={tr('成本上限（USD）', 'Cost limit (USD)')}>
              <input
                type="text"
                inputMode="decimal"
                value={form.cost_limit_usd}
                onChange={(e) => onChange({ cost_limit_usd: e.target.value })}
                placeholder={tr('不设上限', 'no limit')}
                className={INPUT_CLS}
              />
            </Field>
          </div>
          {bothLimitsBlank && (
            <p data-testid="budget-limits-hint" className="mt-2 text-[11px] text-amber-300/90">
              {tr('Token 上限与成本上限至少填一个。', 'Fill in at least one of token limit / cost limit.')}
            </p>
          )}
        </fieldset>

        <Field
          label={tr('超限动作（action）', 'On breach (action)')}
          as="div"
          hint={tr('可断流需审批通过后才会真正阻断', 'block takes effect only after approval')}
        >
          <div className="flex flex-wrap gap-4">
            {ACTION_OPTIONS.map((o) => (
              <label key={o.value} className="flex items-center gap-1.5 text-xs text-zinc-300">
                <input
                  type="radio"
                  name="budget-action"
                  value={o.value}
                  checked={form.action === o.value}
                  onChange={() => onChange({ action: o.value })}
                />
                {tr(o.zh, o.en)}
              </label>
            ))}
          </div>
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
  // as="div" 用于内部自带 <label> 的字段（下拉 / 单选 / 复选框），避免
  // label 嵌套 label。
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
