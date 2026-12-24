import { useCallback, useEffect, useState } from 'react';
import { Bot, Database, Loader2, ShieldCheck } from 'lucide-react';
import { listSettings, setSetting } from '@/api/settings';
import { useI18n } from '@/i18n/locale';
import { cn } from '@/lib/cn';

// SettingsAgent — admin controls for AI-agent behaviour. Two gates live here:
//
//   - write_enabled: whether the assistant may use write/mutating tools.
//     Read per chat turn, so a change takes effect immediately.
//   - ai_usage_ledger_enabled: whether model calls are recorded into the
//     ai_usage_records usage ledger. Read once at boot (newLedgerCompleter),
//     so a change takes effect only after the opskeeper service restarts.
//
// Both are backed by the generic system-settings store under category
// "agent". An unset row resolves to DISABLED on the server (fail-safe
// default), so a missing row is shown as OFF. The whole /settings area is
// already admin-only (SettingsLayout gates on isAdmin), so no extra role
// check is needed here.
const CATEGORY = 'agent';
const WRITE_KEY = 'write_enabled';
const LEDGER_KEY = 'ai_usage_ledger_enabled';

export default function SettingsAgent() {
  const { tr } = useI18n();
  const [writeEnabled, setWriteEnabled] = useState(false);
  const [ledgerEnabled, setLedgerEnabled] = useState(false);
  const [loading, setLoading] = useState(true);
  // The key currently being saved, or null. Two switches on this page save
  // independently, so one being in flight must not disable the other.
  const [saving, setSaving] = useState<string | null>(null);
  const [err, setErr] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const res = await listSettings(CATEGORY);
      const valueOf = (key: string) => res.items.find((i) => i.key === key)?.value === 'true';
      // Missing row → server default is DISABLED (fail-safe).
      setWriteEnabled(valueOf(WRITE_KEY));
      setLedgerEnabled(valueOf(LEDGER_KEY));
      setErr(null);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const toggle = useCallback(
    async (key: string, next: boolean, apply: (v: boolean) => void) => {
      setSaving(key);
      setErr(null);
      // Optimistic — revert on failure.
      apply(next);
      try {
        await setSetting(CATEGORY, key, next ? 'true' : 'false', false);
      } catch (e) {
        apply(!next);
        setErr(e instanceof Error ? e.message : String(e));
      } finally {
        setSaving(null);
      }
    },
    [],
  );

  return (
    <div className="space-y-4">
      <section className="surface-card rounded-rk-lg p-5">
        <div className="mb-3 flex items-center gap-2">
          <ShieldCheck size={14} className="text-zinc-400" />
          <h2 className="text-sm font-medium text-zinc-100">{tr('写操作权限', 'Write actions')}</h2>
        </div>
        <p className="mb-3 text-xs leading-relaxed text-zinc-500">
          {tr(
            '控制 AI 助理是否可以执行写入 / 变更 / 执行类动作。出厂默认关闭——助理只能读取与分析，所有写 / 变更 / 执行类工具都不会暴露给模型（即使是提案-确认流程也不可用）。开启后，助理可以通过「提案 — 确认 — 执行」流程发起变更（云端命令、应用配置、安装扩展、托管网页、发送消息、派发子任务等）。',
            'Controls whether the AI assistant may take write / change / execute actions. Disabled by default — the assistant is read-only and every write / mutating / executing tool is hidden from the model (even the propose-confirm ones). When enabled, the assistant can propose changes via the propose → confirm → execute flow (cloud commands, apply config, install extensions, host pages, send messages, dispatch sub-tasks).',
          )}
        </p>
        <p className="mb-4 rounded-md border border-amber-600/40 bg-amber-100 px-3 py-2 text-[11px] leading-relaxed text-amber-800 dark:border-amber-500/30 dark:bg-amber-500/10 dark:text-amber-200/90">
          {tr(
            '⚠️ 开启后，主机命令工具（host_bash）可以发起边端写操作；读命令仍走只读 cmdpolicy，写命令会先弹出内置确认卡，批准后才以高权限在边端执行。仅在你完全信任该环境时开启。',
            '⚠️ When enabled, host_bash may propose write actions on edge hosts; read commands still use the read-only cmdpolicy, while write commands show an inline approval card and only run with elevated privileges after approval. Only enable in environments you fully trust.',
          )}
        </p>

        {loading ? (
          <div className="flex h-10 items-center text-xs text-zinc-500">
            <Loader2 size={13} className="mr-2 animate-spin" /> {tr('加载中…', 'Loading…')}
          </div>
        ) : (
          <div className="flex items-center justify-between gap-4 rounded-lg border border-zinc-800 bg-zinc-950/40 px-4 py-3">
            <div className="flex items-center gap-2.5">
              <Bot size={16} className={writeEnabled ? 'text-emerald-400' : 'text-zinc-500'} />
              <div>
                <div className="text-[13px] font-medium text-zinc-200">
                  {tr('允许 Agent 执行写操作', 'Allow Agent write actions')}
                </div>
                <div className="mt-0.5 text-[11px] text-zinc-500">
                  {writeEnabled
                    ? tr('当前：可执行写动作（经人工确认）', 'Current: write actions enabled (with human approval)')
                    : tr('当前：只读，助理无法执行任何写动作', 'Current: read-only, the assistant cannot take any write action')}
                </div>
              </div>
            </div>
            <button
              type="button"
              role="switch"
              aria-label={tr('允许 Agent 执行写操作', 'Allow Agent write actions')}
              aria-checked={writeEnabled}
              disabled={saving !== null}
              onClick={() => void toggle(WRITE_KEY, !writeEnabled, setWriteEnabled)}
              className={cn(
                'relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors disabled:opacity-50',
                writeEnabled ? 'bg-emerald-500/80' : 'bg-zinc-700',
              )}
            >
              <span
                className={cn(
                  'inline-block h-4 w-4 transform rounded-full bg-white transition-transform',
                  writeEnabled ? 'translate-x-6' : 'translate-x-1',
                )}
              />
            </button>
          </div>
        )}

        {err && <div className="mt-3 text-xs text-red-400">{err}</div>}

        <p className="mt-4 text-[11px] leading-relaxed text-zinc-600">
          {tr(
            '提示：改动立即生效，对所有用户的新对话轮次生效，无需重启。已在进行中的工具调用不受影响。',
            'Note: takes effect immediately on the next chat turn for every user, no restart needed. Tool calls already in flight are unaffected.',
          )}
        </p>
      </section>

      <section className="surface-card rounded-rk-lg p-5">
        <div className="mb-3 flex items-center gap-2">
          <Database size={14} className="text-zinc-400" />
          <h2 className="text-sm font-medium text-zinc-100">{tr('用量账本', 'Usage ledger')}</h2>
        </div>
        <p className="mb-3 text-xs leading-relaxed text-zinc-500">
          {tr(
            '把每次 AI 模型调用（chat 对话、investigator、loop、RCA、flow）的 token / 成本 / 耗时记入 ai_usage_records 账本，供会话观测、成本与预算使用。出厂默认关闭。',
            'Records every AI model call (chat, investigator, loop, RCA, flow) — tokens, cost, latency — into the ai_usage_records ledger behind session observability, cost, and budgets. Disabled by default.',
          )}
        </p>

        {loading ? (
          <div className="flex h-10 items-center text-xs text-zinc-500">
            <Loader2 size={13} className="mr-2 animate-spin" /> {tr('加载中…', 'Loading…')}
          </div>
        ) : (
          <div className="flex items-center justify-between gap-4 rounded-lg border border-zinc-800 bg-zinc-950/40 px-4 py-3">
            <div className="flex items-center gap-2.5">
              <Database size={16} className={ledgerEnabled ? 'text-emerald-400' : 'text-zinc-500'} />
              <div>
                <div className="text-[13px] font-medium text-zinc-200">
                  {tr('记录 AI 用量账本', 'Record AI usage ledger')}
                </div>
                <div className="mt-0.5 text-[11px] text-zinc-500">
                  {ledgerEnabled
                    ? tr('当前：已开启（重启服务后生效）', 'Current: enabled (applies after restart)')
                    : tr('当前：关闭，不记录任何用量', 'Current: off, no usage is recorded')}
                </div>
              </div>
            </div>
            <button
              type="button"
              role="switch"
              aria-label={tr('记录 AI 用量账本', 'Record AI usage ledger')}
              aria-checked={ledgerEnabled}
              disabled={saving !== null}
              onClick={() => void toggle(LEDGER_KEY, !ledgerEnabled, setLedgerEnabled)}
              className={cn(
                'relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors disabled:opacity-50',
                ledgerEnabled ? 'bg-emerald-500/80' : 'bg-zinc-700',
              )}
            >
              <span
                className={cn(
                  'inline-block h-4 w-4 transform rounded-full bg-white transition-transform',
                  ledgerEnabled ? 'translate-x-6' : 'translate-x-1',
                )}
              />
            </button>
          </div>
        )}

        <p className="mt-4 text-[11px] leading-relaxed text-zinc-600">
          {tr(
            '提示：开关在服务启动时读取——开启或关闭后都需要重启 opskeeper 服务才生效。',
            'Note: this flag is read at boot — turning it on or off takes effect only after the opskeeper service is restarted.',
          )}
        </p>
      </section>
    </div>
  );
}
