// Home 页面测试 — 目前只覆盖「你的 Agent」快捷卡这一个面（2026-12-21，
// team-memory-and-collaboration 任务 2.2 / 2.3）。Home 此前没有任何测试；
// 本文件刻意不铺开：页面的其它区块（模型选择、设备/事件摘要、提示词卡）
// 各有自己的行为，等有人改到它们时再逐个补，而不是一次性写一堆只断言
// "渲染不崩"的用例。
//
// 覆盖的两件事：
//   1. 点快捷卡、会话创建成功 → 该 persona 记入最近使用（钩子）
//   2. 快捷卡按最近使用排序：用过的排前面，没用过的保持后端返回序
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { useEffect } from 'react';
import { http, HttpResponse } from 'msw';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import HomePage from './Home';
import { server } from '@/test/msw-server';
import { recentAgentIds, useRecentAgents } from '@/store/recentAgents';
import { setLocale } from '@/i18n/locale';

vi.mock('@/store/auth', () => ({
  useAuth: Object.assign(
    <T,>(selector: (s: { role: string }) => T): T => selector({ role: 'admin' }),
    { getState: () => ({ logout: () => {} }) },
  ),
  getToken: () => null,
  getRefreshToken: () => null,
}));

const agent = (name: string) => ({
  name,
  description: '',
  when_to_use: '',
  system_prompt: '',
  tools: [],
  permission_mode: 'read-only',
  source: 'disk',
});

// 后端返回序。刻意不是字母序，用来证明"没用过的保持后端返回序"。
const backendOrder = ['specialist-network', 'specialist-disk', 'specialist-sre'];

const sessionURL = '/api/v1/chat/sessions';

function LocationProbe({ onPath }: { onPath: (p: string) => void }) {
  const { pathname } = useLocation();
  useEffect(() => {
    onPath(pathname);
  }, [pathname, onPath]);
  return null;
}

function renderHome(onPath: (p: string) => void = () => {}) {
  return render(
    <MemoryRouter>
      <HomePage />
      <LocationProbe onPath={onPath} />
    </MemoryRouter>,
  );
}

/**
 * 读取快捷卡区里各卡片的显示名顺序。那一节是 Home 上唯一带 h2 标题的
 * persona 区，所以按"含按钮的 section"定位，不依赖标题文案——这样中文与
 * 英文用例共用同一个读取方式，语言只影响断言里的期望值。
 */
function quickCardLabels(): string[] {
  const heading = screen.getByRole('heading', { level: 2, name: /你的 Agent|Your agents/ });
  const section = heading.closest('section') as HTMLElement;
  return within(section)
    .getAllByRole('button')
    .map((b) => b.textContent?.trim() ?? '');
}

describe('HomePage：「你的 Agent」快捷卡', () => {
  beforeEach(() => {
    localStorage.clear();
    localStorage.setItem('opskeeper-locale', 'zh-CN');
    useRecentAgents.setState({ recent: [] });
    server.use(
      http.get('/api/v1/agents', () =>
        HttpResponse.json({ items: backendOrder.map(agent), total: backendOrder.length }),
      ),
      http.get('/api/v1/edges', () => HttpResponse.json({ items: [], total: 0 })),
      // 下面四个是 Home 其它区块与侧边栏的请求，不属于本文件要测的东西；
      // 给空的成功响应，让页面走"有数据但为空"的分支而不是错误分支。
      http.get('/api/v1/alerts/incidents', () => HttpResponse.json({ items: [], total: 0 })),
      http.get('/api/v1/aiops/models', () => HttpResponse.json({ items: [], providers: [] })),
      http.get('/api/v1/chat/sessions', () => HttpResponse.json({ items: [], total: 0 })),
      http.get('/api/v1/usage/today', () => HttpResponse.json({})),
    );
  });

  it('没有记录时，快捷卡按后端返回序排列', async () => {
    renderHome();
    await screen.findByRole('heading', { name: '你的 Agent' });
    expect(quickCardLabels()).toEqual(['网络专家', '磁盘专家', 'SRE 专家']);
  });

  it('用过的排前面（按最近使用），没用过的保持后端返回序', async () => {
    useRecentAgents.setState({
      recent: [
        { id: 'specialist-sre', usedAt: 200 },
        { id: 'specialist-disk', usedAt: 100 },
      ],
    });
    renderHome();
    await screen.findByRole('heading', { name: '你的 Agent' });
    // sre 比 disk 更近用 → 在前；network 没用过 → 留在后端给的位置（最前）之后
    expect(quickCardLabels()).toEqual(['SRE 专家', '磁盘专家', '网络专家']);
  });

  it('点完一张卡，顺序立即按新记录重排——不需要重新拉取或刷新', async () => {
    // 这是把排序放在渲染时、而不是放在 listAgents 的 then 里的理由：
    // agents 只在挂载时拉一次。若在拉取时排序，这次点击之后顺序不会变。
    // 不点击卡片：点卡会导航并卸载 Home，就观察不到"同一次挂载里顺序变了"。
    // 直接经由 store 的公开接口记一次使用，等价于别处成功派发后的状态变化。
    renderHome();
    await screen.findByRole('heading', { name: '你的 Agent' });
    expect(quickCardLabels()).toEqual(['网络专家', '磁盘专家', 'SRE 专家']);

    useRecentAgents.getState().record('specialist-sre');

    await waitFor(() =>
      expect(quickCardLabels()).toEqual(['SRE 专家', '网络专家', '磁盘专家']),
    );
  });

  it('记录里有、但后端这次没返回的 persona 不占位', async () => {
    useRecentAgents.setState({ recent: [{ id: 'retired-agent', usedAt: 300 }] });
    renderHome();
    await screen.findByRole('heading', { name: '你的 Agent' });
    expect(quickCardLabels()).toEqual(['网络专家', '磁盘专家', 'SRE 专家']);
  });

  it('点快捷卡、会话创建成功后，该 persona 记入最近使用并导航到新会话', async () => {
    let created: { agent_id?: string } | undefined;
    server.use(
      http.post(sessionURL, async ({ request }) => {
        created = (await request.json()) as { agent_id?: string };
        return HttpResponse.json({ id: 'sess-home-1', title: 't' });
      }),
    );
    const paths: string[] = [];
    const user = userEvent.setup();
    renderHome((p) => paths.push(p));

    await user.click(await screen.findByRole('button', { name: '磁盘专家' }));

    await waitFor(() => expect(recentAgentIds()).toEqual(['specialist-disk']));
    expect(created?.agent_id).toBe('specialist-disk');
    expect(paths.at(-1)).toBe('/chat/sess-home-1');
  });

  it('英文界面下快捷卡顺序同样正确（双语）', async () => {
    useRecentAgents.setState({ recent: [{ id: 'specialist-sre', usedAt: 200 }] });
    setLocale('en-US');
    try {
      renderHome();
      await screen.findByRole('heading', { name: 'Your agents' });
      // sre 用过 → 最前；其余保持后端返回序。与中文下的断言只差文案。
      expect(quickCardLabels()).toEqual(['SRE specialist', 'Network specialist', 'Disk specialist']);
    } finally {
      setLocale('zh-CN');
    }
  });

  it('会话创建失败时不记，并留在首页', async () => {
    server.use(
      http.post(sessionURL, () => HttpResponse.json({ error: 'boom' }, { status: 500 })),
    );
    const paths: string[] = [];
    const user = userEvent.setup();
    renderHome((p) => paths.push(p));

    await user.click(await screen.findByRole('button', { name: '磁盘专家' }));

    await screen.findByRole('alert');
    expect(recentAgentIds()).toEqual([]);
    expect(paths.at(-1)).toBe('/');
  });
});
