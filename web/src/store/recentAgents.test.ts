import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  RECENT_AGENTS_STORAGE_KEY,
  RECENT_AGENTS_LIMIT,
  recentAgentIds,
  recordAgentUse,
  recentRanks,
  sortByRecent,
  useRecentAgents,
} from './recentAgents';

// 最近使用 Agent store（team-memory-and-collaboration 第一层，任务 2.1 / 2.4）。
//
// 这一层只有一件事：用户派发过哪些 persona、最近一次是什么时候。它不是
// "用户喜欢哪些 Agent"的判断——那需要用户显式表达，而本 change 定案
// （2026-10-08）选的是自动记录。所以这里测的全是"记对了没有、排对了没有、
// 该排除的排除了没有"，没有一条在测"推荐得准不准"。
//
// 任务 2.4 点名要覆盖的：记录 / 排序 / 衰减 / 上限 / 排除 default。

beforeEach(() => {
  localStorage.clear();
  useRecentAgents.setState({ recent: [] });
});

afterEach(() => {
  localStorage.clear();
});

describe('最近使用 Agent store：记录', () => {
  it('记录一次使用后，该 persona 在列表首位并带时间戳', () => {
    const before = Date.now();
    recordAgentUse('specialist-sre');

    const list = useRecentAgents.getState().recent;
    expect(list).toHaveLength(1);
    expect(list[0].id).toBe('specialist-sre');
    expect(list[0].usedAt).toBeGreaterThanOrEqual(before);
    expect(list[0].usedAt).toBeLessThanOrEqual(Date.now());
  });

  it('失败不记是调用方的责任：store 只提供记录，不判断成败', () => {
    // 这条钉的是接口形状：recordAgentUse 没有 "success" 参数，也不接受
    // "failed" 调用。钩子只挂在成功路径上（任务 2.2），store 不需要知道
    // createSession 的结果。若有人给 store 加上"先记、失败再撤销"的接口，
    // 一旦进程在两步之间退出，就会留下一条没发生过的使用记录。
    expect(recordAgentUse.length).toBe(1);
  });
});

describe('最近使用 Agent store：排序与衰减', () => {
  it('按最近使用排序，刚用过的排到最前', () => {
    recordAgentUse('critic');
    recordAgentUse('specialist-sre');
    recordAgentUse('reviewer');
    expect(recentAgentIds()).toEqual(['reviewer', 'specialist-sre', 'critic']);

    // 再用一次最早那个，它回到首位——这是"衰减"在本层的全部含义：
    // 越久没用越靠后，直到被挤出上限。
    recordAgentUse('critic');
    expect(recentAgentIds()).toEqual(['critic', 'reviewer', 'specialist-sre']);
  });

  it('同一 persona 重复使用只保留一条，不产生重复', () => {
    recordAgentUse('specialist-sre');
    recordAgentUse('specialist-sre');
    recordAgentUse('specialist-sre');
    expect(recentAgentIds()).toEqual(['specialist-sre']);
  });
});

describe('最近使用 Agent store：上限', () => {
  it('超过上限时裁掉最久没用的', () => {
    for (let i = 0; i < RECENT_AGENTS_LIMIT + 3; i++) recordAgentUse(`agent-${i}`);
    const ids = recentAgentIds();
    expect(ids).toHaveLength(RECENT_AGENTS_LIMIT);
    // 留下的是最近的 8 个：agent-10（最新）到 agent-3；agent-0/1/2 被裁掉。
    expect(ids[0]).toBe(`agent-${RECENT_AGENTS_LIMIT + 2}`);
    expect(ids[ids.length - 1]).toBe('agent-3');
    expect(ids).not.toContain('agent-0');
    expect(ids).not.toContain('agent-1');
    expect(ids).not.toContain('agent-2');
  });

  it('上限是 8', () => {
    expect(RECENT_AGENTS_LIMIT).toBe(8);
  });
});

describe('最近使用 Agent store：排除', () => {
  it('虚拟 persona default 不记入', () => {
    // 首页大输入框、侧边栏"新对话"、⌘K 浮动窗、Skills 页都绑 default。
    // 点它们 ≡ 不带 persona 开一段对话，记下来会把"常用 Agent"的头名
    // 永远占成一个用户从没主动选过的东西。
    recordAgentUse('default');
    expect(recentAgentIds()).toEqual([]);
  });

  it('空 id 与空白 id 不记入', () => {
    recordAgentUse('');
    recordAgentUse('   ');
    expect(recentAgentIds()).toEqual([]);
  });
});

describe('最近使用 Agent store：持久化', () => {
  it('写入 localStorage 的专属 key', () => {
    recordAgentUse('specialist-sre');
    const raw = localStorage.getItem(RECENT_AGENTS_STORAGE_KEY);
    expect(raw).not.toBeNull();
    expect(JSON.parse(raw!).state.recent[0].id).toBe('specialist-sre');
  });

  it('从 localStorage 恢复：重新读取时拿到同样的顺序', async () => {
    recordAgentUse('critic');
    recordAgentUse('specialist-sre');
    expect(recentAgentIds()).toEqual(['specialist-sre', 'critic']);

    // persist 中间件在 store 创建时读一次 storage。清掉模块缓存后重新
    // import，让它再走一遍 hydration——模拟刷新页面后 store 从零建立。
    // 注意不能清 localStorage：要测的正是"数据从 storage 里回来"。
    vi.resetModules();
    const fresh = await import('./recentAgents');
    expect(fresh.recentAgentIds()).toEqual(['specialist-sre', 'critic']);
    // 重新 import 得到的是另一个 store 实例；把它恢复成空的，别让缓存的
    // 模块带着数据漏进后面的测试。
    fresh.useRecentAgents.setState({ recent: [] });
  });
});

describe('sortByRecent：给排序消费方的只读辅助', () => {
  type Item = { name: string };
  const idOf = (x: Item) => x.name;

  it('最近使用过的排前面，且按使用顺序', () => {
    recordAgentUse('critic');
    recordAgentUse('specialist-sre');
    const sorted = sortByRecent(
      [{ name: 'reviewer' }, { name: 'critic' }, { name: 'specialist-sre' }],
      idOf,
      recentRanks(useRecentAgents.getState().recent),
    );
    expect(sorted.map(idOf)).toEqual(['specialist-sre', 'critic', 'reviewer']);
  });

  it('没用过的保持传入的原顺序，不按字母重排', () => {
    recordAgentUse('specialist-sre');
    // 传入序是调用方自己的默认序（首页是后端返回序）。这里刻意给一个
    // 非字母序的输入，证明本函数没有替调用方决定其余的次序。
    const sorted = sortByRecent(
      [{ name: 'reviewer' }, { name: 'critic' }, { name: 'specialist-sre' }, { name: 'auditor' }],
      idOf,
      recentRanks(useRecentAgents.getState().recent),
    );
    expect(sorted.map(idOf)).toEqual(['specialist-sre', 'reviewer', 'critic', 'auditor']);
  });

  it('记录里有、但这次列表里没有的 persona 被忽略', () => {
    // persona 被下线后，记录里还会留着它，直到被挤出上限。
    recordAgentUse('retired-agent');
    recordAgentUse('critic');
    const sorted = sortByRecent([{ name: 'reviewer' }, { name: 'critic' }], idOf, recentRanks(useRecentAgents.getState().recent));
    expect(sorted.map(idOf)).toEqual(['critic', 'reviewer']);
  });

  it('没有任何记录时原样返回同等顺序', () => {
    const items = [{ name: 'b' }, { name: 'a' }];
    expect(sortByRecent(items, idOf, recentRanks(useRecentAgents.getState().recent)).map(idOf)).toEqual(['b', 'a']);
  });

  it('不改传入的数组', () => {
    recordAgentUse('specialist-sre');
    const items = [{ name: 'reviewer' }, { name: 'specialist-sre' }];
    const copy = items.map((x) => ({ ...x }));
    sortByRecent(items, idOf, recentRanks(useRecentAgents.getState().recent));
    expect(items).toEqual(copy);
  });
});
