// ProviderObservability — 供应商观测（ai-observability tasks 3.3）。
// 路由 /admin/observability/providers（AdminLayout rail "AI 观测" 第二 tab）。
//
// 结构：
//   健康列表  —— healthy/degraded/unreachable 三态（绿/黄/红，zinc 暗色
//                语义色）+ 错误率 / P95 / failover 率 / 请求量；archived
//                供应商（不在当前目录）打"已归档"标记（3.4）。
//   下钻抽屉  —— 点供应商 → 耗时分解（P50/P95/平均）+ 错误分类分布。
//   限额水位  —— design 预留（一期 quota 恒 null）→ 显式"暂无数据"占位。
import { useCallback, useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { Loader2, RefreshCw, X } from 'lucide-react';
import { Chip, PageHeader } from '@/components/ui';
import { useI18n } from '@/i18n/locale';
import { usePermissions } from '@/store/me';
import {
  getProviderHealth,
  getProviderStats,
  type ProviderHealthRow,
  type ProviderHealthResponse,
  type ProviderStats,
} from '@/api/usageObservability';

const NO_DATA = '—';

// 三态语义色（zinc 暗色表面上的绿/黄/红，与 Runtime STATUS_TONE 同族）。
const STATE_META: Record<string, { labelZh: string; labelEn: string; tone: 'success' | 'warning' | 'danger' | 'default' }> = {
  healthy: { labelZh: '健康', labelEn: 'healthy', tone: 'success' },
  degraded: { labelZh: '退化', labelEn: 'degraded', tone: 'warning' },
  unreachable: { labelZh: '不可达', labelEn: 'unreachable', tone: 'danger' },
};

export default function ProviderObservabilityPage() {
  const { tr } = useI18n();
  const { isAdmin } = usePermissions();
  const [resp, setResp] = useState<ProviderHealthResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [refreshing, setRefreshing] = useState(false);
  const [selected, setSelected] = useState<string | null>(null);

  const load = useCallback(async (silent = false) => {
    if (silent) setRefreshing(true);
    else setLoading(true);
    setError(null);
    try {
      const data = await getProviderHealth();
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
    void load();
  }, [load]);

  if (!isAdmin) {
    return (
      <>
        <PageHeader title={tr('供应商观测', 'Provider observability')} />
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
            <Link to="/admin/observability/prices" className="hover:text-zinc-300">
              {tr('→ 价目管理', '→ Price tables')}
            </Link>
            <Link to="/admin/observability/budgets" className="hover:text-zinc-300">
              {tr('→ 预算管理', '→ Budgets')}
            </Link>
          </span>
        }
        title={tr('供应商观测', 'Provider observability')}
        subtitle={
          resp?.window
            ? tr(`统计窗口：${resp.window}`, `Window: ${resp.window}`)
            : tr('供应商健康 / 错误率 / 延迟分布', 'Provider health / error rate / latency')
        }
        actions={
          <button
            type="button"
            onClick={() => void load(true)}
            className="inline-flex items-center gap-1 rounded-md border border-zinc-700 px-2 py-1 text-xs text-zinc-300 hover:bg-zinc-800/60"
            aria-label={tr('刷新', 'Refresh')}
          >
            <RefreshCw size={12} className={refreshing ? 'animate-spin' : ''} />
            {tr('刷新', 'Refresh')}
          </button>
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
        ) : (resp?.providers ?? []).length === 0 ? (
          <div className="rounded-2xl surface-card p-8 text-center text-sm text-zinc-500">
            {tr('窗口内无供应商数据', 'No provider data in this window')}
          </div>
        ) : (
          <div className="mx-auto flex w-full max-w-5xl flex-col gap-2">
            {(resp?.providers ?? []).map((p) => (
              <ProviderRow key={p.provider_id} row={p} onOpen={() => setSelected(p.provider_id)} />
            ))}
          </div>
        )}
      </div>

      <ProviderStatsDrawer
        providerId={selected}
        onClose={() => setSelected(null)}
      />
    </>
  );
}

// ---------------------------------------------------------------- row

function ProviderRow({ row, onOpen }: { row: ProviderHealthRow; onOpen: () => void }) {
  const { tr } = useI18n();
  const meta = STATE_META[row.state] ?? { labelZh: row.state, labelEn: row.state, tone: 'default' as const };
  return (
    <div className="rounded-xl surface-card">
      <button
        type="button"
        onClick={onOpen}
        aria-label={tr(`查看供应商 ${row.provider_id} 详情`, `View provider ${row.provider_id} details`)}
        className="flex w-full flex-wrap items-center gap-3 px-4 py-2.5 text-left hover:bg-zinc-800/40"
      >
        <Chip tone={meta.tone} dense>
          {tr(meta.labelZh, meta.labelEn)}
        </Chip>
        <span className="max-w-[220px] truncate font-mono text-xs text-zinc-200" title={row.provider_id}>
          {row.provider_id}
        </span>
        {row.archived && (
          <Chip dense>
            {tr('已归档（不在当前目录）', 'archived (not in current catalog)')}
          </Chip>
        )}
        <span className="ml-auto shrink-0 font-mono text-[11px] text-zinc-400">
          {tr('错误率', 'error rate')}{' '}
          {row.error_rate == null ? NO_DATA : `${Math.round(row.error_rate * 100)}%`}
        </span>
        <span className="w-20 shrink-0 text-right font-mono text-[11px] text-zinc-400">
          P95 {row.p95_ms == null ? NO_DATA : formatDuration(row.p95_ms)}
        </span>
        <span className="w-20 shrink-0 text-right font-mono text-[11px] text-zinc-400">
          {tr('failover', 'failover')}{' '}
          {row.failover_rate == null ? NO_DATA : `${Math.round(row.failover_rate * 100)}%`}
        </span>
        <span className="w-20 shrink-0 text-right font-mono text-[11px] text-zinc-400">
          {row.requests == null ? NO_DATA : formatCount(row.requests)}
        </span>
      </button>
    </div>
  );
}

// -------------------------------------------------------------- drawer

// 点供应商 → 耗时分解 + 错误分类分布 + 限额水位占位。
function ProviderStatsDrawer({
  providerId,
  onClose,
}: {
  providerId: string | null;
  onClose: () => void;
}) {
  const { tr } = useI18n();
  const [stats, setStats] = useState<ProviderStats | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!providerId) return;
    let cancelled = false;
    setLoading(true);
    setError(null);
    setStats(null);
    getProviderStats(providerId)
      .then((s) => {
        if (!cancelled) setStats(s);
      })
      .catch((e: unknown) => {
        if (!cancelled) setError(e instanceof Error ? e.message : String(e));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [providerId]);

  if (!providerId) return null;

  const latency = stats?.latency ?? null;
  const errors = stats?.errors ?? [];

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label={tr('供应商详情', 'Provider details')}
      className="fixed inset-0 z-50 flex justify-end"
    >
      <div className="absolute inset-0 bg-black/70 backdrop-blur-sm" onClick={onClose} aria-hidden />
      <div className="anim-fade relative flex h-full w-full max-w-md flex-col border-l border-zinc-800 bg-zinc-950 shadow-2xl">
        <div className="flex shrink-0 items-center justify-between border-b border-zinc-800 px-5 py-3.5">
          <h2 className="truncate font-mono text-sm font-semibold text-zinc-100" title={providerId}>
            {providerId}
          </h2>
          <button
            type="button"
            onClick={onClose}
            aria-label={tr('关闭', 'Close')}
            className="rounded-lg p-1 text-zinc-400 hover:bg-zinc-800 hover:text-zinc-100"
          >
            <X size={16} />
          </button>
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4">
          {loading ? (
            <div className="flex items-center gap-2 text-xs text-zinc-500">
              <Loader2 size={12} className="animate-spin" /> {tr('加载中…', 'Loading…')}
            </div>
          ) : error ? (
            <div
              role="alert"
              className="rounded-lg border border-red-500/20 bg-red-500/10 px-3 py-2 text-xs text-red-300"
            >
              {error}
            </div>
          ) : (
            <div className="space-y-4">
              <section aria-label={tr('耗时分解', 'Latency breakdown')}>
                <h3 className="text-xs font-medium text-zinc-400">{tr('耗时分解', 'Latency breakdown')}</h3>
                <dl className="mt-2 grid grid-cols-[88px_1fr] gap-x-3 gap-y-1.5 text-xs">
                  <dt className="text-zinc-500">P50</dt>
                  <dd className="font-mono text-zinc-200">
                    {latency?.p50_ms == null ? NO_DATA : formatDuration(latency.p50_ms)}
                  </dd>
                  <dt className="text-zinc-500">P95</dt>
                  <dd className="font-mono text-zinc-200">
                    {latency?.p95_ms == null ? NO_DATA : formatDuration(latency.p95_ms)}
                  </dd>
                  <dt className="text-zinc-500">{tr('平均', 'average')}</dt>
                  <dd className="font-mono text-zinc-200">
                    {latency?.avg_ms == null ? NO_DATA : formatDuration(latency.avg_ms)}
                  </dd>
                </dl>
              </section>

              <section aria-label={tr('错误分类分布', 'Error class distribution')}>
                <h3 className="text-xs font-medium text-zinc-400">
                  {tr('错误分类分布', 'Error class distribution')}
                </h3>
                {errors.length === 0 ? (
                  <div className="mt-2 text-xs text-zinc-500">
                    {tr('无错误数据', 'No error data')}
                  </div>
                ) : (
                  <ul className="mt-2 divide-y divide-zinc-800/60">
                    {errors.map((e) => (
                      <li key={e.error_class} className="flex items-center gap-2 py-1.5 text-xs">
                        <span className="font-mono text-zinc-300">{e.error_class}</span>
                        <span className="ml-auto font-mono text-[11px] text-zinc-400">
                          {e.count == null ? NO_DATA : formatCount(e.count)}
                        </span>
                      </li>
                    ))}
                  </ul>
                )}
              </section>

              {/* 限额水位：design 预留（一期 quota 恒 null）→ 显式占位 */}
              <section aria-label={tr('限额水位', 'Quota waterline')}>
                <h3 className="text-xs font-medium text-zinc-400">{tr('限额水位', 'Quota waterline')}</h3>
                <div className="mt-2 rounded-lg border border-zinc-800 px-3 py-2 text-xs text-zinc-500">
                  {tr('暂无数据', 'No data yet')}
                </div>
              </section>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

// ------------------------------------------------------------- helpers

function formatCount(n: number): string {
  return new Intl.NumberFormat('en-US').format(n);
}

function formatDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return NO_DATA;
  if (ms < 1000) return `${Math.round(ms)}ms`;
  const s = ms / 1000;
  if (s < 60) return `${s.toFixed(2)}s`;
  const m = Math.floor(s / 60);
  return `${m}m ${Math.round(s % 60)}s`;
}
