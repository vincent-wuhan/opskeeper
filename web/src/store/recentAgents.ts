import { create } from 'zustand';
import { persist, createJSONStorage } from 'zustand/middleware';

// useRecentAgents — 最近使用过的 Agent persona，按最近一次使用排序。
// (team-memory-and-collaboration 第一层；任务 2.1)
//
// 记的是"用户派发过哪些 persona"，不是"用户喜欢哪些"。两者的区别是这个
// store 的全部设计：常用 = 自动记录，没有显式的 pin 或收藏——那是
// 2026-10-08 的定案。一个没被主动选过的 persona 永远不会出现在这里，因为
// 写入它的唯一入口是「一个绑定了具体 persona 的会话创建成功」。
//
// 排序即衰减。本层没有"使用次数"也没有"权重"：越久没用越靠后，直到被
// 更近的使用挤出上限。一次使用就能回到首位——这是"最近使用"的字面含义，
// 也是它和"最常使用"的区别；后者要计数，而计数会让一次尝试性的使用永久
// 压过一个每天都用的 persona。
//
// 存储形状是数组而不是 map：顺序本身就是数据。持久化用 zustand 的 persist
// + JSON storage，与仓库里其它四个本地偏好（theme / mode / ui /
// modelSelection）同一写法、同一 `opskeeper.` 前缀。
//
// 不放进 ui.ts 的 partialize：那里刻意只持久化 sidebarCollapsed（结构性视图
// 态），本 store 是另一类东西——用户行为留下的偏好，不是视图状态。

export type RecentAgent = {
  /** persona id——即 AgentSummary.name，也是 createSession 的 agent_id。 */
  id: string;
  /** 最近一次派发成功的时间（毫秒 epoch）。 */
  usedAt: number;
};

/** 上限。8 条：首页快捷卡最多 6 个，档案墙"最近使用"分组留出余量。 */
export const RECENT_AGENTS_LIMIT = 8;

export const RECENT_AGENTS_STORAGE_KEY = 'opskeeper.recent-agents';

/**
 * 不记入的 persona。
 *
 * `default` 是虚拟 persona：首页大输入框、侧边栏"新对话"、⌘K 浮动窗、
 * Skills 页的安装向导都绑它。那等于"不带 persona 开一段对话"——记下来会让
 * "常用 Agent"的头名永远是一个用户从没主动选过的东西。
 */
const EXCLUDED = new Set(['default']);

type RecentAgentsState = {
  recent: RecentAgent[];
  /** 记一次成功的使用，并把该 persona 提到首位。 */
  record(id: string): void;
};

/** 只保留合法条目：非空、去空白、不在排除表里。 */
function isRecordable(raw: string): boolean {
  const id = raw.trim();
  return id !== '' && !EXCLUDED.has(id);
}

/** 把一次使用并进列表：去掉旧的同 id 条目，新的放最前，按上限裁剪。 */
function merged(recent: RecentAgent[], id: string, usedAt: number): RecentAgent[] {
  const next = [{ id, usedAt }, ...recent.filter((r) => r.id !== id)];
  return next.length > RECENT_AGENTS_LIMIT ? next.slice(0, RECENT_AGENTS_LIMIT) : next;
}

export const useRecentAgents = create<RecentAgentsState>()(
  persist(
    (set, get) => ({
      recent: [],
      record: (raw) => {
        if (!isRecordable(raw)) return;
        set({ recent: merged(get().recent, raw.trim(), Date.now()) });
      },
    }),
    {
      name: RECENT_AGENTS_STORAGE_KEY,
      storage: createJSONStorage(() => localStorage),
      // 只持久化数据，不持久化 action。
      partialize: (s) => ({ recent: s.recent }),
    }
  )
);

/**
 * 记一次 Agent 使用。挂在「绑定了具体 persona 的会话创建成功」之后——
 * 失败不记是调用方的责任，所以这个函数没有表示失败的参数。
 */
export function recordAgentUse(id: string): void {
  useRecentAgents.getState().record(id);
}

/**
 * 有序的 persona id，最近使用的在前。给排序消费方用的只读视图。
 */
export function recentAgentIds(): string[] {
  return useRecentAgents.getState().recent.map((r) => r.id);
}

/**
 * 按"最近使用优先"给一组条目排序：在最近使用表里的按表的顺序排在前面，
 * 不在表里的保持传入的原顺序（稳定）。
 *
 * 排序依据由调用方传入，而不是在这里读 store。这样函数是纯的——同一个
 * 输入永远同一个输出，调用方的 useMemo 依赖里写的就是它真正用到的东西，
 * 不需要为了"让 memo 重算"去压 exhaustive-deps。调用方用
 * `recentRanks()` 取这个 Map。
 *
 * 不在表里的保持原序而不是按字母——调用方传进来的顺序是它自己的默认序
 * （首页是后端返回序），本函数只负责"把用过的提前"，不替它决定其余的次序。
 */
export function sortByRecent<T>(items: T[], idOf: (item: T) => string, ranks: Map<string, number>): T[] {
  return items
    .map((item, index) => ({ item, index, r: ranks.get(idOf(item)) }))
    .sort((a, b) => {
      const ra = a.r ?? Number.MAX_SAFE_INTEGER;
      const rb = b.r ?? Number.MAX_SAFE_INTEGER;
      return ra !== rb ? ra - rb : a.index - b.index;
    })
    .map((x) => x.item);
}

/**
 * 一份最近使用记录的名次：persona id → 位次（0 = 最近）。
 *
 * 对传入的记录求，不读 store——纯函数。调用方把订阅到的 `recent` 传进来，
 * 于是它的 useMemo 依赖里写的就是函数体真正用到的东西。调用
 * `recentRanks(useRecentAgents.getState().recent)` 可取当前值。
 */
export function recentRanks(recent: readonly RecentAgent[]): Map<string, number> {
  return new Map(recent.map((r, i) => [r.id, i] as const));
}
