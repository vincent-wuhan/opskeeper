// SessionsObservability — 会话观测列表（ai-observability tasks 2.2）。
// 路由 /admin/observability/sessions（AdminLayout rail "AI 观测" 的默认 tab）。
//
// 结构：
//   过滤器行     —— 时间窗起止 / provider / model / source（回显 filters）
//   unattributed —— 归不进身份链的会话分组独立可见：数量 + 占比（2.2）
//   会话列表     —— session_id / 时间窗 / token 五段 / 成本双值 / 轮次 /
//                   模型分布 / 活跃时长；点行 → 跳既有 SessionTrace 审计
//                   视图（/chat/:id/trace 复用链接，不重做详情页）。
//
// "无数据"口径：空窗 / 缺省字段显示"—"或"无数据"，绝不补 0（与
// SessionTrace / chatTrace 同一约定）。
import { useCallback, useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { Loader2, RefreshCw } from 'lucide-react';
import { Chip, PageHeader } from '@/components/ui';
import { useI18n } from '@/i18n/locale';
import { usePermissions } from '@/store/me';
import {
  getUsageSessions,
  type SessionUsageRow,
  type UsageSessionsResponse,
  type UsageSessionsQuery,
} from '@/api/usageObservability';

const NO_DATA = '—';

export default function SessionsObservabilityPage() {
  const { tr } = useI18n();
  const { isAdmin } = usePermissions();
  const [resp, setResp] = useState<UsageSessionsResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [refreshing, setRefreshing] = useState(false);
  const [query, setQuery] = useState<UsageSessionsQuery>({});

  const load = useCallback(async (q: UsageSessionsQuery, silent = false) => {
    if (silent) setRefreshing(true);
    else setLoading(true);
    setError(null);
    try {
      const data = await getUsageSessions(q);
      setResp(data);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setResp(null);
    } finally {
      setLoading(false);
      setRefreshing(false);
    }
  }, []);

  useEffect(() => {
    void load(query);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  if (!isAdmin) {
    return (
      <>
        <PageHeader title={tr('会话观测', 'Session observability')} />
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
            <Link to="/admin/observability/providers" className="hover:text-zinc-300">
              {tr('→ 供应商观测', '→ Provider observability')}
            </Link>
            <Link to="/admin/observability/prices" className="hover:text-zinc-300">
              {tr('→ 价目管理', '→ Price tables')}
            </Link>
            <Link to="/admin/observability/budgets" className="hover:text-zinc-300">
              {tr('→ 预算管理', '→ Budgets')}
            </Link>
            <Link to="/admin/observability/cost" className="hover:text-zinc-300">
              {tr('→ 成本看板', '→ Cost dashboard')}
            </Link>
          </span>
        }
        title={tr('会话观测', 'Session observability')}
        subtitle={tr(
          'AI 会话用量聚合：token / 成本 / 轮次 / 模型分布',
          'AI session usage aggregates: tokens / cost / turns / model mix',
        )}
        actions={
          <button
            type="button"
            onClick={() => void load(query, true)}
            className="inline-flex items-center gap-1 rounded-md border border-zinc-700 px-2 py-1 text-xs text-zinc-300 hover:bg-zinc-800/60"
            aria-label={tr('刷新', 'Refresh')}
          >
            <RefreshCw size={12} className={refreshing ? 'animate-spin' : ''} />
            {tr('刷新', 'Refresh')}
          </button>
        }
        extra={<FilterBar query={query} onApply={(q) => { setQuery(q); void load(q); }} />}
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
        ) : (
          <div className="mx-auto flex w-full max-w-5xl flex-col gap-4">
            <UnattributedBanner resp={resp} />
            <SessionsTable sessions={resp?.sessions ?? []} />
          </div>
        )}
      </div>
    </>
  );
}

// ------------------------------------------------------------- filter bar

function FilterBar({
  query,
  onApply,
}: {
  query: UsageSessionsQuery;
  onApply: (q: UsageSessionsQuery) => void;
}) {
  const { tr } = useI18n();
  const [draft, setDraft] = useState<UsageSessionsQuery>(query);
  const field =
    'rounded-md border border-zinc-700 bg-zinc-900/60 px-2 py-1 text-xs text-zinc-200 placeholder:text-zinc-600';
  return (
    <form
      className="flex flex-wrap items-end gap-2"
      onSubmit={(e) => {
        e.preventDefault();
        onApply(draft);
      }}
      aria-label={tr('过滤条件', 'Filters')}
    >
      <label className="flex flex-col gap-0.5 text-[11px] text-zinc-500">
        {tr('开始时间', 'From')}
        <input
          type="datetime-local"
          value={toInputValue(draft.window_start)}
          onChange={(e) => setDraft((d) => ({ ...d, window_start: fromInputValue(e.target.value) }))}
          className={field}
        />
      </label>
      <label className="flex flex-col gap-0.5 text-[11px] text-zinc-500">
        {tr('结束时间', 'To')}
        <input
          type="datetime-local"
          value={toInputValue(draft.window_end)}
          onChange={(e) => setDraft((d) => ({ ...d, window_end: fromInputValue(e.target.value) }))}
          className={field}
        />
      </label>
      <label className="flex flex-col gap-0.5 text-[11px] text-zinc-500">
        provider
        <input
          value={draft.provider ?? ''}
          onChange={(e) => setDraft((d) => ({ ...d, provider: e.target.value || null }))}
          placeholder={tr('全部', 'all')}
          className={field}
        />
      </label>
      <label className="flex flex-col gap-0.5 text-[11px] text-zinc-500">
        model
        <input
          value={draft.model ?? ''}
          onChange={(e) => setDraft((d) => ({ ...d, model: e.target.value || null }))}
          placeholder={tr('全部', 'all')}
          className={field}
        />
      </label>
      <label className="flex flex-col gap-0.5 text-[11px] text-zinc-500">
        source
        <input
          value={draft.source ?? ''}
          onChange={(e) => setDraft((d) => ({ ...d, source: e.target.value || null }))}
          placeholder={tr('全部', 'all')}
          className={field}
        />
      </label>
      <button
        type="submit"
        className="rounded-md border border-zinc-700 px-2.5 py-1 text-xs text-zinc-200 hover:bg-zinc-800/60"
      >
        {tr('应用', 'Apply')}
      </button>
    </form>
  );
}

function toInputValue(iso?: string | null): string {
  if (!iso) return '';
  // datetime-local 需要 YYYY-MM-DDTHH:mm（本地无时区后缀）。
  return iso.slice(0, 16);
}
function fromInputValue(v: string): string | null {
  if (!v) return null;
  // 提交给后端统一带 Z（服务端按 UTC 归一后再经 filters 回显）。
  return `${v}:00Z`;
}

// --------------------------------------------------------- unattributed

function UnattributedBanner({ resp }: { resp: UsageSessionsResponse | null }) {
  const { tr } = useI18n();
  const ua = resp?.unattributed ?? null;
  if (!ua) return null;
  const count = ua.count ?? 0;
  const pct = ua.ratio == null ? null : Math.round(ua.ratio * 100);
  return (
    <section
      aria-label={tr('未归属分组', 'Unattributed group')}
      className="rounded-xl border border-amber-500/30 bg-amber-500/10 px-4 py-2.5"
    >
      <span className="text-xs text-amber-200">
        {tr('未归属会话（缺身份链）', 'Unattributed sessions (missing identity chain)')}:{' '}
        <span className="font-semibold">{count}</span>
        {pct != null ? (
          <span className="ml-2 text-amber-200/80">
            {tr('占比', 'share')} {pct}%
          </span>
        ) : (
          <span className="ml-2 text-amber-200/60">{NO_DATA}</span>
        )}
      </span>
    </section>
  );
}

// --------------------------------------------------------------- table

function SessionsTable({ sessions }: { sessions: SessionUsageRow[] }) {
  const { tr } = useI18n();
  if (sessions.length === 0) {
    return (
      <div className="rounded-2xl surface-card p-8 text-center text-sm text-zinc-500">
        {tr('当前时间窗内无会话数据', 'No sessions in this window')}
      </div>
    );
  }
  return (
    <section aria-label={tr('会话列表', 'Session list')} className="space-y-2">
      {sessions.map((s) => (
        <SessionRow key={s.session_id} row={s} />
      ))}
    </section>
  );
}

function SessionRow({ row }: { row: SessionUsageRow }) {
  const { tr } = useI18n();
  const tt = row.tokens ?? null;
  const billed = billedSum(tt);
  const models = row.models ?? [];
  const durationMs =
    row.first_seen && row.last_seen
      ? Math.max(0, Date.parse(row.last_seen) - Date.parse(row.first_seen))
      : null;
  return (
    <div className="rounded-xl surface-card">
      <div className="flex flex-wrap items-center gap-3 px-4 py-2.5">
        <Link
          to={`/chat/${encodeURIComponent(row.session_id)}/trace`}
          className="max-w-[220px] truncate font-mono text-xs text-zinc-200 underline-offset-2 hover:text-zinc-50 hover:underline"
          title={row.session_id}
        >
          {row.session_id}
        </Link>
        {!row.attributed && (
          <Chip tone="warning" dense>
            {tr('未归属', 'unattributed')}
          </Chip>
        )}
        {/* 时间窗（first_seen → last_seen） */}
        <span className="min-w-0 shrink font-mono text-[11px] text-zinc-500">
          {row.first_seen ? shortTime(row.first_seen) : NO_DATA}
          {' → '}
          {row.last_seen ? shortTime(row.last_seen) : NO_DATA}
        </span>
        <span className="ml-auto shrink-0 font-mono text-[11px] text-zinc-400">
          {row.turns == null ? NO_DATA : tr(`${row.turns} 轮`, `${row.turns} turns`)}
        </span>
        {/* token 五段小计 + 五段 tooltip */}
        <span
          className="w-20 shrink-0 text-right font-mono text-[11px] text-zinc-400"
          title={tokensTooltip(tt, tr)}
        >
          {billed > 0 ? formatCount(billed) : NO_DATA}
        </span>
        {/* 成本双值：数值 + 来源标记 */}
        <span className="w-28 shrink-0 text-right font-mono text-[11px] text-zinc-400">
          {row.cost_usd == null ? NO_DATA : formatCost(row.cost_usd)}
          {row.cost_usd != null && row.cost_source ? (
            <span className="ml-1 text-zinc-600">({row.cost_source})</span>
          ) : null}
        </span>
        <span className="w-16 shrink-0 text-right font-mono text-[11px] text-zinc-400">
          {durationMs == null || Number.isNaN(durationMs) ? NO_DATA : formatDuration(durationMs)}
        </span>
        {/* 模型分布 */}
        <span className="w-44 shrink-0 truncate text-right text-[11px] text-zinc-500" title={models.join(', ')}>
          {models.length > 0 ? models.join(', ') : tr('无模型数据', 'no model data')}
        </span>
      </div>
    </div>
  );
}

// ------------------------------------------------------------- helpers

function billedSum(
  tokens: { input?: number | null; output?: number | null; cache_read?: number | null; cache_write?: number | null } | null,
): number {
  if (!tokens) return 0;
  return (
    (tokens.input ?? 0) +
    (tokens.output ?? 0) +
    (tokens.cache_read ?? 0) +
    (tokens.cache_write ?? 0)
  );
}

function tokensTooltip(
  tokens: { input?: number | null; output?: number | null; cache_read?: number | null; cache_write?: number | null; reported_total?: number | null } | null,
  tr: (zh: string, en: string) => string,
): string {
  if (!tokens) return tr('无 token 数据', 'no token data');
  const parts: string[] = [];
  if (tokens.input != null) parts.push(`${tr('输入', 'input')} ${tokens.input}`);
  if (tokens.cache_read != null) parts.push(`${tr('缓存读', 'cache_read')} ${tokens.cache_read}`);
  if (tokens.cache_write != null) parts.push(`${tr('缓存写', 'cache_write')} ${tokens.cache_write}`);
  if (tokens.output != null) parts.push(`${tr('输出', 'output')} ${tokens.output}`);
  if (tokens.reported_total != null) parts.push(`${tr('上报总量', 'reported_total')} ${tokens.reported_total}`);
  return parts.length ? parts.join(' / ') : tr('无 token 数据', 'no token data');
}

function formatCount(n: number): string {
  return new Intl.NumberFormat('en-US').format(n);
}

function formatCost(v: number): string {
  return `$${v > 0 && v < 0.01 ? v.toFixed(6) : v.toFixed(4)}`;
}

function formatDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return NO_DATA;
  if (ms < 1000) return `${Math.round(ms)}ms`;
  const s = ms / 1000;
  if (s < 60) return `${s.toFixed(1)}s`;
  const m = Math.floor(s / 60);
  return `${m}m ${Math.round(s % 60)}s`;
}

function shortTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getMonth() + 1}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}
