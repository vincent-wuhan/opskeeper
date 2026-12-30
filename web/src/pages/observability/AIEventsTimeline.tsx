// AIEventsTimeline — 双维度统一时间线的 AI 侧（ai-observability task 7.3）。
//
// 列出 AI 观测事件（规则 ai_cost_anomaly / ai_provider_unreachable /
// ai_session_failure_rate 产生的 incident），按时间倒序；每行带时间、
// severity、状态与 summary。与主机维度事件对齐排查的方式：同一时间窗
// 内并排展示（IncidentDetail 的 AIImpactPanel 管"点对点"下钻，本组件
// 管"全景扫一眼"）。
//
// 来源是 alert_incidents 表（7.1 起这三个 AI 规则的告警都落在里面），
// rule_key 前缀过滤；无平行事件表（spec：MUST NOT 建立平行通道）。
import { useCallback, useEffect, useState } from 'react';
import { useI18n } from '@/i18n/locale';
import { listIncidents, type Incident } from '@/api/alerts';

// AI 观测事件规则前缀。三个源：成本异常（4.6）、供应商不可达（7.1）、
// 会话失败率（7.1）。加前缀而不是枚举完整 rule 名，让未来新增 AI 规则
// 自动出现在时间线上——它们本来就该出现在这里。
export const AI_RULE_PREFIX = 'ai_';

export default function AIEventsTimeline({ limit = 20 }: { limit?: number }) {
  const { tr } = useI18n();
  const [items, setItems] = useState<Incident[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    setError(null);
    try {
      // rule 前缀过滤不在服务端 API 里（rule_key 是精确匹配），拉一页
      // 后在客户端按前缀筛。AI 事件频率低（成本异常按日去重、不可达
      // 有持续阈值），一页足够。
      const resp = await listIncidents({ pageSize: 100 });
      setItems(
        (resp.items ?? []).filter((i) => i.rule_key.startsWith(AI_RULE_PREFIX)),
      );
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setItems(null);
    }
  }, [limit]);

  useEffect(() => {
    void load();
  }, [load]);

  if (error) {
    return (
      <div role="alert" className="rounded-lg border border-red-500/20 bg-red-500/10 px-3 py-2 text-xs text-red-300">
        {error}
      </div>
    );
  }
  if (items === null) {
    return <p className="text-xs text-zinc-500">{tr('加载中…', 'Loading…')}</p>;
  }
  if (items.length === 0) {
    return <p className="text-xs text-zinc-500">{tr('暂无 AI 观测事件', 'No AI observability incidents')}</p>;
  }
  return (
    <ol className="space-y-2">
      {items.slice(0, limit).map((inc) => (
        <li
          key={inc.id}
          className="rounded-lg border border-zinc-200 bg-white p-2.5 text-xs dark:border-zinc-800 dark:bg-zinc-900/40"
        >
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-[11px] text-zinc-500">#{inc.id}</span>
            <span className="text-zinc-200">{inc.rule_name || inc.rule_key}</span>
            <span className="rounded bg-zinc-800/70 px-1.5 py-0.5 text-[10px] text-zinc-400">
              {inc.status}
            </span>
            <span className="ml-auto text-[10px] text-zinc-500">
              {inc.fired_at ? new Date(inc.fired_at).toLocaleString() : ''}
            </span>
          </div>
          {inc.summary && <p className="mt-1 text-zinc-400">{inc.summary}</p>}
        </li>
      ))}
    </ol>
  );
}
