import { useState } from 'react';
import { ChevronDown, ChevronRight, Loader2, Scissors } from 'lucide-react';
import { useI18n } from '@/i18n/locale';

// CompactionLabel — 会话历史压缩标签行（context-compaction proposal 第 5 项）。
//
// 交互模式对标 open-webui 的 ContextCompactionLabel.svelte（Svelte 参考，
// 只读）：默认渲染一行（图标 + "上下文已压缩"），summary 非空时可展开
// 查看压缩摘要；status === 'in_progress' 时不渲染摘要行，改渲染 spinner +
// "正在压缩上下文"。compactPreview 用于嵌在消息气泡内的紧凑排版。
//
// 数据来源（约定数据形状，后端 COMPACT 组并行落地 chat_messages 的
// context_summary 列）：消息行 / trace 轮次上 optional 的 context_summary
// 字段，前端不猜测缺省值——没有 summary 就只渲染标签行本身。
export function CompactionLabel({
  summary,
  status,
  compactPreview = false,
}: {
  /** 压缩摘要正文（可展开内容）；空串/缺省时仅渲染标签行。 */
  summary?: string | null;
  /** done（默认）| in_progress —— 压缩进行中时渲染 spinner。 */
  status?: 'done' | 'in_progress';
  /** 紧凑模式（更小字号与间距），供嵌入消息流内使用。 */
  compactPreview?: boolean;
}) {
  const { tr } = useI18n();
  const [open, setOpen] = useState(false);
  const compacting = status === 'in_progress';
  const hasSummary = !compacting && !!summary && summary.trim().length > 0;

  const rowClass = [
    'flex min-w-0 items-center gap-1.5',
    compactPreview ? 'py-0.5 text-[11px]' : 'py-1 text-xs',
    'text-zinc-500',
  ].join(' ');

  if (compacting) {
    return (
      <div role="status" className={rowClass} data-testid="compaction-label">
        <Loader2 size={13} className="shrink-0 animate-spin text-zinc-400" aria-hidden />
        <span>{tr('正在压缩上下文…', 'Compacting context…')}</span>
      </div>
    );
  }

  const label = (
    <span data-testid="compaction-label-text">
      {tr('上下文已压缩', 'Context compacted')}
    </span>
  );

  if (!hasSummary) {
    return (
      <div className={rowClass} data-testid="compaction-label">
        <Scissors size={13} className="shrink-0 text-zinc-600" aria-hidden />
        {label}
      </div>
    );
  }

  return (
    <div className="min-w-0" data-testid="compaction-label">
      <div className={rowClass}>
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-expanded={open}
        className="flex min-w-0 items-center gap-1.5 rounded text-left text-zinc-500 outline-offset-4 transition-colors hover:text-zinc-300 focus-visible:outline focus-visible:outline-zinc-600"
      >
        <Scissors size={13} className="shrink-0 text-zinc-600" aria-hidden />
        {label}
        {open ? (
          <ChevronDown size={12} className="shrink-0" aria-hidden />
        ) : (
          <ChevronRight size={12} className="shrink-0" aria-hidden />
        )}
      </button>
      </div>
      {open && (
        <div
          role="region"
          aria-label={tr('压缩摘要', 'Compaction summary')}
          data-testid="compaction-summary"
          className="mt-1 max-h-80 w-full overflow-y-auto whitespace-pre-wrap break-words rounded-md border border-zinc-800 bg-zinc-900/60 px-2.5 py-2 text-[11px] leading-5 text-zinc-400"
        >
          {summary}
        </div>
      )}
    </div>
  );
}
