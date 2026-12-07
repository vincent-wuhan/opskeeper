// SessionTrace — 会话审计视图（ai-session-audit D5）。
// 路由 /chat/:sessionId/trace；ChatThread 页头有入口按钮，两个视图共享
// 同一数据源端点。
//
// 结构：
//   头部聚合条   —— 轮次数 / LLM 调用数 / 工具调用数 / token 五段 /
//                   缓存命中率 / 总成本 / 墙钟时长（KPI 行）
//   瀑布时间线   —— 逐轮一行（序号、模型、四段堆叠 token 条、耗时、
//                   request_id 可复制、失败标记）+ 轮内工具调用行
//   子代理下钻   —— children 列表点击 → 以新 session_id 重入本组件；
//                   面包屑返回父会话。服务端只回一层，前端逐层拉取。
//   dump 抽屉    —— capabilities.can_read_dump=true 才渲染入口（开关关闭
//                   时入口不存在，不是置灰——spec 锁定）。
//
// "无数据"态（4.4）：旧行的 NULL 列（token/cost/duration/request_id）与
// 缺省的 cache_hit_ratio 显示缺省占位"—"，绝不显示 0 / 0%。
import { useCallback, useEffect, useMemo, useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import {
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Loader2,
  ScrollText,
  X,
} from 'lucide-react';
import { Chip, PageHeader } from '@/components/ui';
import { CompactionLabel } from '@/components/chat/CompactionLabel';
import { useI18n } from '@/i18n/locale';
import { usePermissions } from '@/store/me';
import {
  getDump,
  getTrace,
  type SessionCallDump,
  type SessionTraceData,
  type TraceChild,
  type TraceTokens,
  type TraceTurn,
  type TraceTurnToolCall,
} from '@/api/chatTrace';

// 四段 token 条的分类色（dataviz 六项检查已在 zinc 深色表面验证通过：
// 最差相邻 CVD ΔE 11.1、常视 ΔE 21.1、对 #09090b 与 #18181b 均 ≥3:1）。
// 固定顺序 = 段的固定语义，过滤/缩放永不重排：
//   input 蓝 / cache_read 青 / cache_write 橙 / output 黄。
const SEGMENT_COLORS = {
  input: '#338ced',
  cache_read: '#00a888',
  cache_write: '#e76624',
  output: '#d28e05',
} as const;

type SegmentKey = keyof typeof SEGMENT_COLORS;

type Segment = { key: SegmentKey; label: string; value: number | null | undefined };

const NO_DATA = '—';

type StackEntry = { id: string; label: string };

export default function SessionTracePage() {
  const { tr } = useI18n();
  const { sessionId = '' } = useParams<{ sessionId: string }>();
  const { isAdmin } = usePermissions();

  // 下钻栈：stack[0] 是入口会话，末位是当前渲染的会话。children 点击
  // 压栈（= 以新 session_id 重新拉数据），面包屑弹栈回父层。label 存
  // 压栈时的子代理名（来自父层 children），供面包屑显示。URL 不动
  // （入口在 ChatThread 页头，trace 深链不承载逐层状态）。
  const [stack, setStack] = useState<StackEntry[]>(
    sessionId ? [{ id: sessionId, label: '' }] : [],
  );
  const [trace, setTrace] = useState<SessionTraceData | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  // 入口会话 id 变化（路由跳到另一会话）时重置栈。
  useEffect(() => {
    setStack(sessionId ? [{ id: sessionId, label: '' }] : []);
  }, [sessionId]);

  const currentId = stack[stack.length - 1]?.id ?? '';

  const load = useCallback(async (id: string) => {
    if (!id) {
      setLoading(false);
      return;
    }
    setLoading(true);
    setError(null);
    try {
      const data = await getTrace(id);
      setTrace(data);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
      setTrace(null);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load(currentId);
  }, [load, currentId]);

  const drillDown = useCallback((child: TraceChild) => {
    setStack((prev) => [
      ...prev,
      { id: child.session_id, label: child.agent || child.title || '' },
    ]);
  }, []);

  const popTo = useCallback((idx: number) => {
    setStack((prev) => prev.slice(0, idx + 1));
  }, []);

  // 面包屑只依赖栈本身——某层加载失败（如权限收窄）时仍能返回父层。
  const crumbs =
    stack.length > 1 ? (
      <nav aria-label={tr('会话层级', 'Session hierarchy')} className="flex items-center gap-1 text-[11px]">
        {stack.map((entry, idx) => (
          <span key={entry.id} className="flex items-center gap-1">
            {idx > 0 && <ChevronRight size={10} className="text-zinc-600" aria-hidden />}
            {idx < stack.length - 1 ? (
              <button
                type="button"
                onClick={() => popTo(idx)}
                className="rounded px-0.5 font-mono text-zinc-400 hover:text-zinc-100 hover:underline"
              >
                {idx === 0 ? tr('父会话', 'Parent session') : entry.label || shortId(entry.id)}
              </button>
            ) : (
              <span className="font-mono text-zinc-300">{entry.label || shortId(entry.id)}</span>
            )}
          </span>
        ))}
      </nav>
    ) : (
      <Link
        to={`/chat/${encodeURIComponent(currentId)}`}
        className="rounded text-[11px] text-zinc-400 hover:text-zinc-100 hover:underline"
      >
        {tr('← 返回会话', '← Back to chat')}
      </Link>
    );

  return (
    <main className="anim-fade flex flex-1 flex-col overflow-hidden">
      <PageHeader
        title={tr('审计视图', 'Audit view')}
        subtitle={
          <span className="font-mono text-[11px]">session_id: {currentId}</span>
        }
        leading={crumbs}
      />

      {loading ? (
        <div className="flex flex-1 items-center justify-center gap-2 text-sm text-zinc-500">
          <Loader2 size={14} className="animate-spin" /> {tr('加载中…', 'Loading…')}
        </div>
      ) : error ? (
        <div className="flex flex-1 items-center justify-center px-6">
          <div
            role="alert"
            className="rounded-lg border border-red-500/20 bg-red-500/10 px-3 py-2 text-xs text-red-300"
          >
            {error}
          </div>
        </div>
      ) : trace ? (
        <div className="flex-1 overflow-y-auto">
          <div className="mx-auto flex w-full max-w-5xl flex-col gap-4 px-6 py-5">
            <AggregatesBar trace={trace} />
            <Timeline
              turns={trace.turns ?? []}
              capabilities={trace.capabilities}
              sessionId={currentId}
              isAdmin={isAdmin}
            />
            <ChildrenPanel items={trace.children ?? []} onDrillDown={drillDown} />
          </div>
        </div>
      ) : null}
    </main>
  );
}

// --------------------------------------------------------------- aggregates

// 头部聚合条：KPI 行 + 四段图例。审计数值未折叠口径（D6），与 ChatThread
// 既有用量条的折叠口径不同——标签里写明"未折叠"，避免两套数字互相冒充。
function AggregatesBar({ trace }: { trace: SessionTraceData }) {
  const { tr } = useI18n();
  const agg = trace.aggregates ?? {};
  const tt = agg.tokens_total ?? null;
  const segs = segmentBreakdown(tt, tr);
  const hasSegments = segs.some((s) => s.value != null && s.value > 0);
  const billed = segs.reduce((sum, s) => sum + (s.value ?? 0), 0);
  const legend = (
    <div className="mt-1.5 flex flex-wrap items-center gap-x-4 gap-y-1">
      {segs.map((s) => (
        <span
          key={s.key}
          className="inline-flex items-center gap-1.5 text-[11px] text-zinc-400"
        >
          <span
            aria-hidden
            className="inline-block h-2 w-2 rounded-[2px]"
            style={{ backgroundColor: SEGMENT_COLORS[s.key] }}
          />
          {s.label}
          <span className="text-zinc-300">
            {s.value == null ? NO_DATA : formatCount(s.value)}
          </span>
        </span>
      ))}
    </div>
  );

  return (
    <section
      aria-label={tr('会话聚合', 'Session aggregates')}
      className="rounded-2xl surface-card p-4"
    >
      <div className="flex flex-wrap items-start gap-x-8 gap-y-4">
        <Stat label={tr('轮次数', 'Turns')} value={formatCount(agg.turns)} />
        <Stat label={tr('LLM 调用', 'LLM calls')} value={formatCount(agg.llm_calls)} />
        <Stat label={tr('工具调用', 'Tool calls')} value={formatCount(agg.tool_calls)} />
        {/* 缓存命中率：字段缺省 = 无缓存数据 → 显式"无数据"，绝不 0% */}
        <Stat
          label={tr('缓存命中率', 'Cache hit ratio')}
          value={
            agg.cache_hit_ratio == null
              ? tr('无数据', 'No data')
              : `${Math.round(agg.cache_hit_ratio * 100)}%`
          }
        />
        <Stat
          label={tr('总成本', 'Total cost')}
          value={agg.cost_total == null ? NO_DATA : formatCost(agg.cost_total)}
        />
        <Stat
          label={tr('墙钟时长', 'Wall time')}
          value={agg.wall_ms == null ? NO_DATA : formatDuration(agg.wall_ms)}
        />
      </div>

      {/* token 五段：四段堆叠条（billed 口径）+ reported_total 只以文字
          展示（provider 自报总数，与四段之和不一致，不做长度编码）。 */}
      <div className="mt-4 border-t border-zinc-800/60 pt-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="text-[11px] text-zinc-500">
            {tr('Token 明细（未折叠计费口径）', 'Token breakdown (unfolded billing basis)')}
          </span>
          {tt?.reported_total != null && (
            <span className="text-[11px] text-zinc-500">
              {tr('provider 上报总量', 'Provider-reported total')}:{' '}
              <span className="text-zinc-300">{formatCount(tt.reported_total)}</span>
            </span>
          )}
        </div>
        {hasSegments ? (
          <div className="mt-2">
            {/* 细分段条：8px 高、全圆角、段间 2px 表面缝；宽度按 billed
                总量比例，无文字直接放在段上（数值随图例展示）。 */}
            <SegmentBar
              segs={segs}
              total={billed}
              heightPx={8}
              ariaLabel={segmentAria(segs, tr)}
            />
            {legend}
          </div>
        ) : (
          <>
            <div className="mt-2 text-xs text-zinc-500">
              {tt
                ? tr('无 token 数据', 'No token data')
                : tr('无 token 数据（旧行未记录）', 'No token data (legacy rows unrecorded)')}
            </div>
            {/* 图例仍展示，缺省段显示"—"占位，与逐轮条同色可对照 */}
            {legend}
          </>
        )}
      </div>
    </section>
  );
}

function Stat({ label, value }: { label: string; value: string }) {
  return (
    <div>
      <div className="text-[11px] text-zinc-500">{label}</div>
      <div className="text-base font-semibold text-zinc-100">{value}</div>
    </div>
  );
}

// --------------------------------------------------------------- timeline

function Timeline({
  turns,
  capabilities,
  sessionId,
  isAdmin,
}: {
  turns: TraceTurn[];
  capabilities: SessionTraceData['capabilities'];
  sessionId: string;
  isAdmin: boolean;
}) {
  const { tr } = useI18n();
  const maxTokens = useMemo(
    () =>
      turns.reduce((max, t) => {
        const billed = billedSum(t.tokens ?? null);
        return billed > max ? billed : max;
      }, 0),
    [turns],
  );

  return (
    <section aria-label={tr('逐步时间线', 'Step timeline')} className="space-y-2">
      {turns.length === 0 ? (
        <div className="rounded-2xl surface-card p-8 text-center text-sm text-zinc-500">
          {tr('本会话暂无 LLM 轮次', 'No LLM turns in this session')}
        </div>
      ) : (
        turns.map((t) => (
          <TurnRow
            key={t.message_id || t.seq}
            turn={t}
            maxTokens={maxTokens}
            canReadDump={!!capabilities?.can_read_dump}
            isAdmin={isAdmin}
            sessionId={sessionId}
          />
        ))
      )}
    </section>
  );
}

function TurnRow({
  turn,
  maxTokens,
  canReadDump,
  isAdmin,
  sessionId,
}: {
  turn: TraceTurn;
  maxTokens: number;
  canReadDump: boolean;
  isAdmin: boolean;
  sessionId: string;
}) {
  const { tr } = useI18n();
  const [toolsOpen, setToolsOpen] = useState(false);
  const [dumpOpen, setDumpOpen] = useState(false);
  const segs = segmentBreakdown(turn.tokens ?? null, tr);
  const billed = segs.reduce((sum, s) => sum + (s.value ?? 0), 0);
  const hasTokens = billed > 0;
  const failed = turn.status === 'error' || turn.status === 'timeout' || !!turn.error;
  const toolCount = turn.tool_calls?.length ?? 0;
  // dump 入口渲染条件：capabilities.can_read_dump=true（spec："开关关闭
  // 时入口隐藏"，非置灰）。isAdmin 叠加是纵深防御：capabilities 由后端
  // 按角色计算，本地再挡一道，避免误配时入口落到非 admin 界面上。
  const showDumpEntry = canReadDump && isAdmin;

  return (
    <div className="rounded-xl surface-card">
      <div className="flex items-center gap-3 px-4 py-2.5">
        {/* 序号 */}
        <span className="w-7 shrink-0 font-mono text-xs text-zinc-500">#{turn.seq}</span>

        {/* 角色 + 模型 */}
        <span className="inline-flex min-w-0 shrink items-center gap-2">
          <Chip dense>{roleLabel(turn.role, tr)}</Chip>
          <span
            className="max-w-[160px] truncate font-mono text-xs text-zinc-300"
            title={turn.model ?? undefined}
          >
            {turn.model || NO_DATA}
          </span>
        </span>

        {/* 失败标记 */}
        {failed && (
          <Chip tone="danger" dense>
            <AlertTriangle size={10} aria-hidden />
            {turn.error ? shortError(turn.error) : tr('失败', 'failed')}
          </Chip>
        )}

        {/* 四段堆叠 token 条：与头部聚合条同段同色；外层宽度按
            billed/maxTokens 归一，同一会话内条长可比；无数据时不画
            0 长度条，显示占位符。 */}
        <span className="min-w-0 flex-1">
          {hasTokens ? (
            <SegmentBar
              segs={segs}
              total={maxTokens}
              heightPx={6}
              ariaLabel={segmentAria(segs, tr)}
            />
          ) : (
            <span className="text-[11px] text-zinc-600">
              {tr('token 无数据', 'no token data')}
            </span>
          )}
        </span>

        {/* billed 小计（数值随行文字；无数据占位） */}
        <span className="w-20 shrink-0 text-right font-mono text-[11px] text-zinc-400">
          {hasTokens ? formatCount(billed) : NO_DATA}
        </span>

        {/* 成本 / 耗时：NULL 列占位，不显示 $0.0000 / 0ms */}
        <span className="w-20 shrink-0 text-right font-mono text-[11px] text-zinc-400">
          {turn.cost_usd == null ? NO_DATA : formatCost(turn.cost_usd)}
        </span>
        <span className="w-16 shrink-0 text-right font-mono text-[11px] text-zinc-400">
          {turn.duration_ms == null ? NO_DATA : formatDuration(turn.duration_ms)}
        </span>

        {/* request_id 可复制 */}
        {turn.request_id ? (
          <RequestIdChip requestId={turn.request_id} />
        ) : (
          <span className="w-24 shrink-0 text-right text-[11px] text-zinc-600">
            {tr('无 request_id', 'no request_id')}
          </span>
        )}

        {showDumpEntry && (
          <button
            type="button"
            onClick={() => setDumpOpen(true)}
            title={tr('查看原始请求', 'View raw request')}
            aria-label={tr('查看原始请求', 'View raw request')}
            className="shrink-0 rounded p-1 text-zinc-500 hover:bg-zinc-800/60 hover:text-zinc-200"
          >
            <ScrollText size={13} />
          </button>
        )}

        {/* 工具调用折叠 */}
        {toolCount > 0 && (
          <button
            type="button"
            onClick={() => setToolsOpen((v) => !v)}
            aria-expanded={toolsOpen}
            className="shrink-0 rounded p-1 text-zinc-500 hover:bg-zinc-800/60 hover:text-zinc-200"
            title={tr(`${toolCount} 次工具调用`, `${toolCount} tool call(s)`)}
          >
            {toolsOpen ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
          </button>
        )}
      </div>

      {/* 展开的工具调用行 */}
      {toolsOpen && (turn.tool_calls ?? []).map((c) => <ToolRow key={c.id} call={c} />)}

      {/* context-compaction：该轮起点为压缩 checkpoint 时渲染压缩标签行，
          摘要可展开。旧行 / 未压缩会话缺省不渲染。 */}
      {turn.context_summary != null && (
        <div className="border-t border-zinc-800/60 px-4 py-1.5 pl-14">
          <CompactionLabel summary={turn.context_summary} compactPreview />
        </div>
      )}

      {/* dump 抽屉 */}
      <DumpDrawer
        open={dumpOpen}
        onClose={() => setDumpOpen(false)}
        sessionId={sessionId}
        messageId={turn.message_id}
        enabled={showDumpEntry}
      />
    </div>
  );
}

function shortError(e: string): string {
  return e.length > 24 ? `${e.slice(0, 24)}…` : e;
}

function roleLabel(role: string, tr: (zh: string, en: string) => string): string {
  switch (role) {
    case 'assistant':
      return tr('LLM 轮次', 'LLM turn');
    case 'user':
      return tr('用户', 'user');
    case 'tool':
      return tr('工具', 'tool');
    case 'system':
      return tr('系统', 'system');
    default:
      return role;
  }
}

function ToolRow({ call }: { call: TraceTurnToolCall }) {
  const tone =
    call.status === 'success'
      ? 'success'
      : call.status === 'error' || call.status === 'timeout'
        ? 'danger'
        : 'default';
  const failed = call.status === 'error' || call.status === 'timeout' || !!call.error;
  return (
    <div className="border-t border-zinc-800/60 px-4 py-2 pl-14">
      <div className="flex items-center gap-2">
        <span className="truncate font-mono text-xs text-zinc-300" title={call.name}>
          {call.name}
        </span>
        <Chip tone={tone} dense>
          {call.status}
        </Chip>
        {failed && call.error ? (
          <span className="truncate text-[11px] text-red-300" title={call.error}>
            {call.error}
          </span>
        ) : null}
        <span className="ml-auto shrink-0 font-mono text-[11px] text-zinc-500">
          {call.duration_ms == null ? NO_DATA : formatDuration(call.duration_ms)}
        </span>
      </div>
    </div>
  );
}

function RequestIdChip({ requestId }: { requestId: string }) {
  const { tr } = useI18n();
  const [copied, setCopied] = useState(false);
  return (
    <span className="inline-flex shrink-0 items-center gap-0.5 font-mono text-[11px] text-zinc-500">
      <span title={requestId}>{shortId(requestId)}</span>
      <button
        type="button"
        title={copied ? tr('已复制', 'Copied') : tr('复制 request_id', 'Copy request_id')}
        onClick={() => {
          void navigator.clipboard.writeText(requestId).then(() => {
            setCopied(true);
            setTimeout(() => setCopied(false), 1200);
          });
        }}
        className="rounded p-0.5 text-zinc-500 hover:text-zinc-200"
      >
        {copied ? <Check size={10} /> : <Copy size={10} />}
      </button>
    </span>
  );
}

// --------------------------------------------------------------- segment bar

// 细分段条（dataviz "thin segmented bar"）：高 6-8px、全圆角、段间 2px
// 表面缝、无段上文字（数值随图例/行尾/tooltip）。total = 比例基准
// （聚合条传 billed 总量铺满宽度；逐轮条传全会话最大 billed，使条长跨行
// 可比）。缺省/零段不绘制——绝不画 0 长度段冒充数据。
function SegmentBar({
  segs,
  total,
  heightPx,
  ariaLabel,
}: {
  segs: Segment[];
  total: number;
  heightPx: number;
  ariaLabel: string;
}) {
  const painted = segs.filter((s) => s.value != null && s.value > 0);
  if (painted.length === 0 || total <= 0) return null;
  const overallPct = Math.min(100, (painted.reduce((sum, s) => sum + (s.value ?? 0), 0) / total) * 100);
  return (
    <span className="block" style={{ width: `${overallPct}%` }}>
      <span
        role="img"
        aria-label={ariaLabel}
        className="flex w-full overflow-hidden rounded-full"
        style={{ height: heightPx }}
      >
        {painted.map((s) => (
          <span
            key={s.key}
            title={`${s.label}: ${formatCount(s.value)}`}
            style={{
              flexGrow: s.value ?? 0,
              flexBasis: 0,
              backgroundColor: SEGMENT_COLORS[s.key],
              marginRight: 2,
            }}
            className="h-full last:mr-0"
          />
        ))}
      </span>
    </span>
  );
}

// --------------------------------------------------------------- dump drawer

// dump 抽屉：传输元数据 + payload（JSON 美化、可折叠、超大提示 truncated）。
// enabled=false 时整体不渲染（与入口同一驱动条件，spec 锁定）。
function DumpDrawer({
  open,
  onClose,
  sessionId,
  messageId,
  enabled,
}: {
  open: boolean;
  onClose: () => void;
  sessionId: string;
  messageId: string;
  enabled: boolean;
}) {
  const { tr } = useI18n();
  const [dump, setDump] = useState<SessionCallDump | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [payloadOpen, setPayloadOpen] = useState(true);

  useEffect(() => {
    if (!open || !enabled) return;
    let cancelled = false;
    setLoading(true);
    setError(null);
    setDump(null);
    getDump(sessionId, messageId)
      .then((d) => {
        if (!cancelled) setDump(d);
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
  }, [open, enabled, sessionId, messageId]);

  if (!open || !enabled) return null;

  const meta = dump?.transport_meta ?? null;
  const pretty = dump?.payload ? prettyJSON(dump.payload) : null;
  const isHuge = pretty != null && pretty.length > 200_000;

  return (
    <div
      role="dialog"
      aria-modal="true"
      aria-label={tr('原始请求', 'Raw request')}
      className="fixed inset-0 z-50 flex justify-end"
    >
      <div className="absolute inset-0 bg-black/70 backdrop-blur-sm" onClick={onClose} aria-hidden />
      <div className="anim-fade relative flex h-full w-full max-w-xl flex-col border-l border-zinc-800 bg-zinc-950 shadow-2xl">
        <div className="flex shrink-0 items-center justify-between border-b border-zinc-800 px-5 py-3.5">
          <h2 className="text-sm font-semibold text-zinc-100">
            {tr('原始线上请求', 'Raw wire request')}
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
          ) : dump ? (
            <div className="space-y-4">
              {/* 传输元数据 */}
              <dl className="grid grid-cols-[88px_1fr] gap-x-3 gap-y-1.5 text-xs">
                <dt className="text-zinc-500">{tr('provider', 'provider')}</dt>
                <dd className="text-zinc-200">{dump.provider || NO_DATA}</dd>
                <dt className="text-zinc-500">{tr('model', 'model')}</dt>
                <dd className="font-mono text-zinc-200">{dump.model || NO_DATA}</dd>
                <dt className="text-zinc-500">URL</dt>
                <dd className="break-all font-mono text-zinc-200">{meta?.url || NO_DATA}</dd>
                <dt className="text-zinc-500">{tr('状态码', 'status')}</dt>
                <dd className="font-mono text-zinc-200">
                  {meta?.status_code == null ? NO_DATA : meta.status_code}
                </dd>
                <dt className="text-zinc-500">{tr('耗时', 'duration')}</dt>
                <dd className="font-mono text-zinc-200">
                  {meta?.duration_ms == null ? NO_DATA : formatDuration(meta.duration_ms)}
                </dd>
                {meta?.error ? (
                  <>
                    <dt className="text-zinc-500">{tr('错误', 'error')}</dt>
                    <dd className="text-red-300">{meta.error}</dd>
                  </>
                ) : null}
              </dl>

              {dump.truncated ? (
                <div className="rounded-lg border border-amber-500/40 bg-amber-500/10 px-3 py-2 text-xs text-amber-200">
                  {tr(
                    'payload 超过 1MB 上限，仅保留元数据与 sha256（超限事实可审计，不回放全文）',
                    'Payload exceeded the 1MB cap — only metadata and sha256 are kept (the oversize fact is auditable; full text is not replayed)',
                  )}
                  {dump.payload_sha256 ? (
                    <div className="mt-1 break-all font-mono text-[10px] text-amber-300/80">
                      sha256: {dump.payload_sha256}
                    </div>
                  ) : null}
                </div>
              ) : (
                /* payload 可折叠查看 */
                <div>
                  <button
                    type="button"
                    onClick={() => setPayloadOpen((v) => !v)}
                    aria-expanded={payloadOpen}
                    className="flex items-center gap-1 text-[11px] text-zinc-400 hover:text-zinc-100"
                  >
                    {payloadOpen ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
                    {tr('请求 payload', 'Request payload')}
                  </button>
                  {payloadOpen &&
                    (pretty != null ? (
                      isHuge ? (
                        <div className="mt-2 rounded-lg border border-zinc-800 px-3 py-2 text-xs text-zinc-400">
                          {tr(
                            'payload 过大，建议复制后离线查看',
                            'Payload is very large — copy it and inspect offline',
                          )}
                          <pre className="mt-2 max-h-64 overflow-auto whitespace-pre-wrap break-all font-mono text-[10px] text-zinc-500">
                            {pretty}
                          </pre>
                        </div>
                      ) : (
                        <pre className="mt-2 max-h-[60vh] overflow-auto whitespace-pre-wrap break-all rounded-lg border border-zinc-800 bg-zinc-900/60 p-3 font-mono text-[11px] leading-relaxed text-zinc-300">
                          {pretty}
                        </pre>
                      )
                    ) : (
                      <div className="mt-2 text-xs text-zinc-500">
                        {tr('无 payload 数据', 'No payload')}
                      </div>
                    ))}
                </div>
              )}
            </div>
          ) : null}
        </div>
      </div>
    </div>
  );
}

// --------------------------------------------------------------- children

// 子代理下钻入口：点击 → 压栈重入（同组件以新 session_id 重新拉取）。
// 服务端只回一层，更深层级继续逐层下钻。没有子代理时整块不渲染。
function ChildrenPanel({
  items,
  onDrillDown,
}: {
  items: TraceChild[];
  onDrillDown: (child: TraceChild) => void;
}) {
  const { tr } = useI18n();
  if (!items || items.length === 0) return null;
  return (
    <section
      aria-label={tr('子代理会话', 'Sub-agent sessions')}
      className="rounded-2xl surface-card p-4"
    >
      <h3 className="text-xs font-medium text-zinc-400">
        {tr('子代理会话', 'Sub-agent sessions')}
        <span className="ml-1 font-normal text-zinc-600">{items.length}</span>
      </h3>
      <ul className="mt-2 divide-y divide-zinc-800/60">
        {items.map((c) => (
          <li key={c.session_id}>
            <button
              type="button"
              onClick={() => onDrillDown(c)}
              className="flex w-full items-center gap-2 rounded px-1 py-2 text-left text-xs hover:bg-zinc-800/40"
            >
              <ChevronRight size={12} className="shrink-0 text-zinc-600" aria-hidden />
              <span className="shrink-0 font-mono text-zinc-300">
                {c.agent || tr('子代理', 'sub-agent')}
              </span>
              <span className="truncate text-zinc-500">{c.title || c.session_id}</span>
              {c.status ? (
                <Chip tone={c.status === 'error' ? 'danger' : 'default'} dense>
                  {c.status}
                </Chip>
              ) : null}
              <span className="ml-auto shrink-0 font-mono text-[10px] text-zinc-600">
                {shortId(c.session_id)}
              </span>
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}

// --------------------------------------------------------------- helpers

// 段拆分：NULL 段 value=null（渲染为图例上的"—"，不画 0 长度段）。
function segmentBreakdown(
  tokens: Pick<TraceTokens, 'input' | 'output' | 'cache_read' | 'cache_write'> | null,
  tr: (zh: string, en: string) => string,
): Segment[] {
  return [
    { key: 'input', label: tr('输入', 'Input'), value: tokens?.input },
    { key: 'cache_read', label: tr('缓存读', 'Cache read'), value: tokens?.cache_read },
    { key: 'cache_write', label: tr('缓存写', 'Cache write'), value: tokens?.cache_write },
    { key: 'output', label: tr('输出', 'Output'), value: tokens?.output },
  ];
}

// billed 四段之和（仅 >0 段；缺省段按 0 计，全缺省 → 0 → 视为无数据）。
function billedSum(
  tokens: Pick<TraceTokens, 'input' | 'output' | 'cache_read' | 'cache_write'> | null,
): number {
  if (!tokens) return 0;
  return (
    (tokens.input ?? 0) +
    (tokens.output ?? 0) +
    (tokens.cache_read ?? 0) +
    (tokens.cache_write ?? 0)
  );
}

function segmentAria(segs: Segment[], tr: (zh: string, en: string) => string): string {
  const parts = segs
    .filter((s) => s.value != null && s.value > 0)
    .map((s) => `${s.label} ${formatCount(s.value ?? 0)}`);
  return parts.length ? parts.join(', ') : tr('无 token 数据', 'no token data');
}

function formatCount(n: number | null | undefined): string {
  if (n == null || Number.isNaN(n)) return NO_DATA;
  return new Intl.NumberFormat('en-US').format(n);
}

function formatCost(v: number): string {
  if (v == null || Number.isNaN(v)) return NO_DATA;
  // 成本常见 4 位小数以下，<1¢ 的调用保留 6 位避免显示 $0.0000。
  return `$${v > 0 && v < 0.01 ? v.toFixed(6) : v.toFixed(4)}`;
}

function formatDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return NO_DATA;
  if (ms < 1000) return `${Math.round(ms)}ms`;
  const s = ms / 1000;
  if (s < 60) return `${s.toFixed(2)}s`;
  const m = Math.floor(s / 60);
  const rest = Math.round(s % 60);
  return `${m}m ${rest}s`;
}

function shortId(id: string): string {
  if (id.length <= 12) return id;
  return `${id.slice(0, 8)}…${id.slice(-4)}`;
}

function prettyJSON(s: string): string {
  try {
    return JSON.stringify(JSON.parse(s), null, 2);
  } catch {
    return s;
  }
}
