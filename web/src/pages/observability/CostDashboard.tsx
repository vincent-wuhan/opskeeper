// CostDashboard — AI 成本看板（ai-observability task 4.7）。
// 路由 /admin/observability/cost（AdminLayout rail "AI 观测" 下的子项）。
//
// 数据面：GET /v1/aiops/usage（聚合在查询时计算，design D3 无投影表），
// 本页把同一份聚合按维度排表：用户 / 任务 / 事件 / consumer / 供应商 /
// 模型 / 来源，外加按 UTC 小时的时间段聚合（by_time，时间面板）。
// 团队不是账本列（model/aiops/budget.go），无团队维度。
//
// "无数据"口径与 SessionsObservability 相同：缺省字段显示"—"，绝不补 0。
import { useCallback, useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { Loader2, RefreshCw } from 'lucide-react';
import { PageHeader } from '@/components/ui';
import { useI18n } from '@/i18n/locale';
import { usePermissions } from '@/store/me';
import {
  getUsageCostReport,
  type UsageCostReport,
  type UsageCostQuery,
  type UsageGroup,
} from '@/api/usageObservability';

const NO_DATA = '—';

function fmtUSD(v?: number | null): string {
  return v == null ? NO_DATA : `$${v.toFixed(4)}`;
}

function fmtN(v?: number | null): string {
  return v == null ? NO_DATA : String(v);
}

function fmtPct(v?: number | null): string {
  return v == null ? NO_DATA : `${(v * 100).toFixed(1)}%`;
}

export default function CostDashboardPage() {
  const { tr } = useI18n();
  const { isAdmin } = usePermissions();
  const [resp, setResp] = useState<UsageCostReport | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [refreshing, setRefreshing] = useState(false);
  const [query] = useState<UsageCostQuery>({});

  const load = useCallback(async (q: UsageCostQuery, silent = false) => {
    if (silent) setRefreshing(true);
    else setLoading(true);
    setError(null);
    try {
      const data = await getUsageCostReport(q);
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
        <PageHeader title={tr('成本看板', 'Cost dashboard')} />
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

  const totals = resp?.totals;

  return (
    <>
      <PageHeader
        leading={
          <span className="flex flex-wrap gap-x-3">
            <Link to="/admin/observability/sessions" className="hover:text-zinc-300">
              {tr('→ 会话观测', '→ Session observability')}
            </Link>
            <Link to="/admin/observability/providers" className="hover:text-zinc-300">
              {tr('→ 供应商观测', '→ Provider observability')}
            </Link>
            <Link to="/admin/observability/budgets" className="hover:text-zinc-300">
              {tr('→ 预算管理', '→ Budgets')}
            </Link>
          </span>
        }
        title={tr('成本看板', 'Cost dashboard')}
        subtitle={tr(
          'AI 用量成本聚合：按用户 / 任务 / 事件 / consumer / 供应商 / 模型 / 时间段（查询时聚合，无投影表）',
          'AI usage cost aggregated by user / task / incident / consumer / provider / model / time (computed at query time)',
        )}
        actions={
          <button
            type="button"
            onClick={() => void load(query, true)}
            className="inline-flex items-center gap-1 rounded-md border border-zinc-700 px-2 py-1 text-xs text-zinc-300 hover:bg-zinc-800"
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
        ) : (
          <div className="mx-auto flex w-full max-w-6xl flex-col gap-4">
            {/* headline */}
            <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
              <Stat label={tr('请求数', 'Requests')} value={fmtN(totals?.requests)} />
              <Stat
                label={tr('错误率', 'Error rate')}
                value={totals?.requests ? fmtPct(totals.error_rate) : NO_DATA}
              />
              <Stat
                label={tr('成本（有效值）', 'Cost (effective)')}
                value={fmtUSD(totals?.cost_usd)}
              />
              <Stat
                label={tr('成本（reported / computed）', 'Cost (reported / computed)')}
                value={`${fmtUSD(totals?.cost_reported_usd)} / ${fmtUSD(totals?.cost_computed_usd)}`}
              />
            </div>

            <GroupTable title={tr('按用户', 'By user')} groups={resp?.by_user ?? []} />
            <GroupTable title={tr('按任务', 'By task')} groups={resp?.by_task ?? []} />
            <GroupTable title={tr('按事件', 'By incident')} groups={resp?.by_incident ?? []} />
            <GroupTable title={tr('按 consumer', 'By consumer')} groups={resp?.by_consumer ?? []} />
            <GroupTable title={tr('按供应商', 'By provider')} groups={resp?.by_provider ?? []} />
            <GroupTable title={tr('按模型', 'By model')} groups={resp?.by_model ?? []} />
            <GroupTable title={tr('按来源', 'By source')} groups={resp?.by_source ?? []} />

            {/* time buckets */}
            <section className="rounded-xl border border-zinc-200 bg-white p-4 dark:border-zinc-800 dark:bg-zinc-900/40">
              <h3 className="mb-2 text-sm font-medium text-zinc-900 dark:text-zinc-100">
                {tr('按时间段（UTC 小时）', 'By time (UTC hour)')}
              </h3>
              {(resp?.by_time ?? []).length === 0 ? (
                <p className="text-xs text-zinc-500">{NO_DATA}</p>
              ) : (
                <table className="w-full text-left text-xs">
                  <thead className="text-zinc-500">
                    <tr>
                      <th className="py-1 pr-3">{tr('小时', 'Hour')}</th>
                      <th className="py-1 pr-3">{tr('请求数', 'Requests')}</th>
                      <th className="py-1 pr-3">{tr('错误', 'Errors')}</th>
                      <th className="py-1 pr-3">{tr('成本', 'Cost')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {(resp?.by_time ?? []).map((b) => (
                      <tr
                        key={b.hour_start}
                        className="border-t border-zinc-100 dark:border-zinc-800"
                      >
                        <td className="py-1 pr-3 font-mono text-zinc-300">
                          {b.hour_start.replace('T', ' ').slice(0, 13)}
                        </td>
                        <td className="py-1 pr-3">{fmtN(b.totals.requests)}</td>
                        <td className="py-1 pr-3">{fmtN(b.totals.errors)}</td>
                        <td className="py-1 pr-3">{fmtUSD(b.totals.cost_usd)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}
            </section>

            {resp?.truncated && (
              <p className="text-[11px] text-amber-500">
                {tr(
                  '结果被行数上限截断——数字对已读行精确，对整个时间窗不精确。',
                  'Results were truncated at the row cap — exact over the rows read, not the whole window.',
                )}
              </p>
            )}
          </div>
        )}
      </div>
    </>
  );
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div className="rounded-xl border border-zinc-200 bg-white p-3 dark:border-zinc-800 dark:bg-zinc-900/40">
      <div className="text-[11px] text-zinc-500">{label}</div>
      <div className="mt-0.5 font-mono text-sm text-zinc-900 dark:text-zinc-100">{value}</div>
    </div>
  );
}

function GroupTable({ title, groups }: { title: string; groups: UsageGroup[] }) {
  const { tr } = useI18n();
  return (
    <section className="rounded-xl border border-zinc-200 bg-white p-4 dark:border-zinc-800 dark:bg-zinc-900/40">
      <h3 className="mb-2 text-sm font-medium text-zinc-900 dark:text-zinc-100">{title}</h3>
      {groups.length === 0 ? (
        <p className="text-xs text-zinc-500">{NO_DATA}</p>
      ) : (
        <table className="w-full text-left text-xs">
          <thead className="text-zinc-500">
            <tr>
              <th className="py-1 pr-3">key</th>
              <th className="py-1 pr-3">{tr('请求数', 'Requests')}</th>
              <th className="py-1 pr-3">{tr('错误', 'Errors')}</th>
              <th className="py-1 pr-3">{tr('错误率', 'Error rate')}</th>
              <th className="py-1 pr-3">{tr('成本', 'Cost')}</th>
            </tr>
          </thead>
          <tbody>
            {groups.map((g) => (
              <tr key={g.key} className="border-t border-zinc-100 dark:border-zinc-800">
                <td className="py-1 pr-3 font-mono text-zinc-300">{g.key}</td>
                <td className="py-1 pr-3">{fmtN(g.totals.requests)}</td>
                <td className="py-1 pr-3">{fmtN(g.totals.errors)}</td>
                <td className="py-1 pr-3">
                  {g.totals.requests ? fmtPct(g.totals.error_rate) : NO_DATA}
                </td>
                <td className="py-1 pr-3">{fmtUSD(g.totals.cost_usd)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}
