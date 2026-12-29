// AIImpactPanel — 事件详情的 AI 影响视图（ai-observability task 7.2）。
//
// 数据面：GET /v1/aiops/usage?incident_id=<id>&from=<fired_at>&to=<resolved|now>
// ——账本按身份链过滤（D3），"事件期间这个事件影响了多少 AI 调用/花了多少钱"
// 是一次查询，不需要新表（design D3：聚合查询时计算，无投影表）。
//
// 基线对比口径：事件时间窗的失败率/成本对比**等长前置窗**（同宽度的前一段
// 时间），倍数变化展示。前置窗没有用量（ratio 分母为 0）时显示"无基线数据"，
// 绝不造 0。
//
// "无数据"口径与观测区一致：缺省显示"—"，绝不补 0。
import { useCallback, useEffect, useState } from 'react';
import { Loader2 } from 'lucide-react';
import { useI18n } from '@/i18n/locale';
import {
  getUsageCostReport,
  type UsageCostReport,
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

function iso(v?: string | null): string | null {
  if (!v) return null;
  const t = new Date(v);
  return isNaN(t.getTime()) ? null : t.toISOString();
}

// AIImpactPanel props: incident 的 id 与时间窗（fired_at → resolved_at 或
// 现在）。面板在事件详情页内嵌渲染。
export default function AIImpactPanel({
  incidentId,
  firedAt,
  resolvedAt,
}: {
  incidentId: string | number;
  firedAt?: string | null;
  resolvedAt?: string | null;
}) {
  const { tr } = useI18n();
  const [impact, setImpact] = useState<UsageCostReport | null>(null);
  const [baseline, setBaseline] = useState<UsageCostReport | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const from = iso(firedAt);
  const to = iso(resolvedAt) ?? new Date().toISOString();

  const load = useCallback(async () => {
    if (!from) {
      setLoading(false);
      return;
    }
    setLoading(true);
    setError(null);
    try {
      // 基线 = 等长前置窗（事件开始前同样长度的时间）。
      const fromT = new Date(from).getTime();
      const toT = new Date(to).getTime();
      const width = Math.max(toT - fromT, 60_000);
      const baseFrom = new Date(fromT - width).toISOString();
      const baseTo = from;
      const [imp, base] = await Promise.all([
        getUsageCostReport({ incident_id: String(incidentId), from, to }),
        getUsageCostReport({ incident_id: String(incidentId), from: baseFrom, to: baseTo }),
      ]);
      setImpact(imp);
      setBaseline(base);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, [incidentId, from, to]);

  useEffect(() => {
    void load();
  }, [load]);

  if (loading) {
    return (
      <div className="flex h-20 items-center justify-center gap-2 text-sm text-zinc-500">
        <Loader2 size={14} className="animate-spin" /> {tr('加载 AI 影响视图…', 'Loading AI impact view…')}
      </div>
    );
  }
  if (error) {
    return (
      <div role="alert" className="rounded-lg border border-red-500/20 bg-red-500/10 px-3 py-2 text-xs text-red-300">
        {error}
      </div>
    );
  }
  if (!from) {
    return (
      <p className="text-xs text-zinc-500">
        {tr('该事件没有开始时间，无法确定影响窗口。', 'This incident has no start time; the impact window cannot be determined.')}
      </p>
    );
  }

  const tot = impact?.totals;
  const baseTot = baseline?.totals;
  const baseCost = baseTot?.cost_usd;
  const curCost = tot?.cost_usd;
  const baseErrRate = baseTot?.requests ? (baseTot.error_rate ?? 0) : null;
  const curErrRate = tot?.requests ? (tot.error_rate ?? 0) : null;

  const costRatio =
    curCost != null && baseCost != null && baseCost > 0 ? curCost / baseCost : null;
  const errRateDelta =
    curErrRate != null && baseErrRate != null ? curErrRate - baseErrRate : null;

  return (
    <section
      className="rounded-xl border border-indigo-500/20 bg-indigo-500/5 p-4"
      aria-label={tr('AI 影响视图', 'AI impact view')}
    >
      <h3 className="mb-3 text-sm font-medium text-zinc-900 dark:text-zinc-100">
        {tr('AI 影响视图', 'AI impact view')}
      </h3>
      <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
        <Stat label={tr('事件期间调用', 'Requests in window')} value={fmtN(tot?.requests)} />
        <Stat
          label={tr('事件期间失败率', 'Failure rate in window')}
          value={tot?.requests ? fmtPct(tot.error_rate) : NO_DATA}
        />
        <Stat label={tr('事件期间成本', 'Cost in window')} value={fmtUSD(tot?.cost_usd)} />
        <Stat
          label={tr('对比基线（等长前置窗）', 'vs equal-length baseline')}
          value={
            costRatio != null
              ? `${costRatio.toFixed(2)}x`
              : baseTot?.requests
                ? tr('成本无基线值', 'no baseline cost')
                : tr('无基线数据', 'no baseline data')
          }
        />
      </div>
      <div className="mt-3 flex flex-wrap gap-x-6 gap-y-1 text-[11px] text-zinc-500">
        <span>
          {tr('基线（前置窗）', 'Baseline (preceding window)')}: {fmtN(baseTot?.requests)}{' '}
          {tr('次调用', 'requests')}, {fmtUSD(baseTot?.cost_usd)}
        </span>
        {errRateDelta != null && (
          <span>
            {tr('失败率变化', 'Failure-rate delta')}: {errRateDelta >= 0 ? '+' : ''}
            {(errRateDelta * 100).toFixed(1)}pp
          </span>
        )}
      </div>
      {(impact?.by_model ?? []).length > 0 && (
        <div className="mt-3">
          <h4 className="mb-1 text-[11px] text-zinc-500">{tr('按模型', 'By model')}</h4>
          <div className="flex flex-wrap gap-2">
            {(impact?.by_model ?? []).map((g) => (
              <span
                key={g.key}
                className="rounded-md border border-zinc-200 px-2 py-0.5 font-mono text-[11px] text-zinc-300 dark:border-zinc-700"
              >
                {g.key}: {fmtN(g.totals.requests)} {tr('次', 'calls')} · {fmtUSD(g.totals.cost_usd)}
              </span>
            ))}
          </div>
        </div>
      )}
    </section>
  );
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div className="rounded-lg border border-zinc-200 bg-white p-2.5 dark:border-zinc-800 dark:bg-zinc-900/40">
      <div className="text-[11px] text-zinc-500">{label}</div>
      <div className="mt-0.5 font-mono text-sm text-zinc-900 dark:text-zinc-100">{value}</div>
    </div>
  );
}
