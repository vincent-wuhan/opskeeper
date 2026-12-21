// Agents 页面测试 — 覆盖「点击助理卡片查看定义详情」链路，并验证
// 按 source 区分的编辑路径（user 直接编辑 / 内置预置 fork 成自定义）。
import { useEffect } from 'react';
import { setLocale } from '@/i18n/locale';
import { render, screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { http, HttpResponse } from 'msw';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import AgentsPage from './Agents';
import { useAgents } from '@/store/agents';
import { recentAgentIds, useRecentAgents } from '@/store/recentAgents';
import { server } from '@/test/msw-server';

vi.mock('@/store/auth', () => ({
  useAuth: Object.assign(
    <T,>(selector: (s: { role: string }) => T): T => selector({ role: 'admin' }),
    { getState: () => ({ logout: () => {} }) },
  ),
  getToken: () => null,
  getRefreshToken: () => null,
}));

// 故意给到 5 个工具：超过 MAX_VISIBLE_TOOLS(4)，卡片必须把多出来的
// 折叠成 "+N" Chip，否则只读标识 / +N 这两个行为删掉也没测试会发现。
const diskAgentTools = [
  'query_promql',
  'query_incidents',
  'list_alerts',
  'get_service_health',
  'restart_service',
];
const diskHiddenToolCount = diskAgentTools.length - 4;

const diskAgent = {
  name: 'specialist-sre',
  description: 'SRE 专家：黄金四信号 / SLO / 错误预算。',
  when_to_use: '当任务围绕系统是否健康时派给我。',
  system_prompt: '# SRE 专家\n你是 SRE 专家，优先看黄金四信号。',
  tools: diskAgentTools,
  permission_mode: 'read-only',
  source: 'disk',
};

const userAgent = {
  name: 'my_db_helper',
  description: '我的数据库助手。',
  system_prompt: '你是数据库专家。',
  tools: ['analyze_database_status'],
  source: 'user',
};

// 模型绑定三态 fixture：diskAgent 两字段全空（跟随会话）、userAgent
// 只绑 model、boundAgent 绑 provider+model（详情弹窗完整展示）。
const boundAgent = {
  name: 'my_rca_helper',
  description: '我的根因分析助手。',
  system_prompt: '你是根因分析专家。',
  tools: [],
  source: 'user',
  model: 'deepseek-chat',
  provider: 'deepseek',
};

const listURL = '/api/v1/skills';

// MemoryRouter doesn't expose navigation on its own, so mount a tiny probe
// inside the same router tree to observe pathname changes. No new deps.
function LocationProbe({ onPath }: { onPath: (p: string) => void }) {
  const { pathname } = useLocation();
  useEffect(() => {
    onPath(pathname);
  }, [pathname, onPath]);
  return null;
}

function renderWithRouter(onPath: (p: string) => void) {
  return render(
    <MemoryRouter>
      <AgentsPage />
      <LocationProbe onPath={onPath} />
    </MemoryRouter>,
  );
}

describe('AgentsPage', () => {
  beforeEach(() => {
    localStorage.setItem('opskeeper-locale', 'zh-CN');
    useAgents.setState({ byName: {}, loaded: false, loading: null });
    localStorage.removeItem('opskeeper.recent-agents');
    useRecentAgents.setState({ recent: [] });
    server.use(
      http.get('/api/v1/agents', () =>
        HttpResponse.json({ items: [diskAgent, userAgent], total: 2 }),
      ),
      // AgentEditor 打开时拉工具列表
      http.get(listURL, () => HttpResponse.json({ items: [], total: 0 })),
    );
  });

  it('点击预置助理卡片打开只读详情，编辑入口是「复制为自定义助理」', async () => {
    render(
      <MemoryRouter>
        <AgentsPage />
      </MemoryRouter>,
    );
    // 卡片标题用短名；点击卡片主体打开详情
    await userEvent.click(await screen.findByText('SRE 专家'));

    const dialog = await screen.findByRole('dialog');
    // system prompt 原文完整展示
    expect(within(dialog).getByText(/你是 SRE 专家，优先看黄金四信号/)).toBeInTheDocument();
    // 工具清单
    expect(within(dialog).getByText('query_promql')).toBeInTheDocument();
    // disk source 不可直接编辑 → 提供 fork 入口，没有「编辑」按钮
    expect(within(dialog).getByRole('button', { name: /复制为自定义助理/ })).toBeInTheDocument();
    expect(within(dialog).queryByRole('button', { name: '编辑' })).not.toBeInTheDocument();
  });

  it('点击自定义助理卡片，详情里有「编辑」入口', async () => {
    render(
      <MemoryRouter>
        <AgentsPage />
      </MemoryRouter>,
    );
    // user 助理无短名，name 同时出现在卡片标题和 mono 行；点标题
    await userEvent.click((await screen.findAllByText('my_db_helper'))[0]);

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText(/你是数据库专家/)).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: /编辑/ })).toBeInTheDocument();
    expect(within(dialog).queryByRole('button', { name: /复制为自定义助理/ })).not.toBeInTheDocument();
  });

  it('卡片展示 Agent 头像、工具 Chip 与「开始对话」按钮', async () => {
    renderWithRouter(vi.fn());

    // 档案墙卡片：头像 + 本地化名 + 描述 + 工具 Chip
    await screen.findByText('SRE 专家');
    expect(screen.getAllByTestId('agent-avatar').length).toBeGreaterThan(0);
    // 工具集以 Chip 呈现
    expect(screen.getByText('query_promql')).toBeInTheDocument();
    expect(screen.getByText('query_incidents')).toBeInTheDocument();
    // 「开始对话」CTA
    expect(screen.getAllByText('开始对话').length).toBeGreaterThan(0);
  });

  it('passes the persona avatar through from the store to the gallery-wall card', async () => {
    // 档案墙（Agents）是 spec「各展示位一致渲染」列出的四处之一：
    // store 中同一 persona 的 avatar 必须原样透传到卡片头像。
    useAgents.setState({
      byName: {
        'specialist-sre': { name: 'specialist-sre', description: '', avatar: '📡' },
      },
    });
    renderWithRouter(vi.fn());

    await screen.findByText('SRE 专家');
    const avatars = screen.getAllByTestId('agent-avatar');
    expect(avatars.some((el) => el.textContent?.includes('📡'))).toBe(true);
  });

  // 裁决 §3 要求卡片改造后「保留」这两个行为；它们都是删掉也不影响
  // 其他用例的隐性依赖，所以各自都要有断言兜住。
  it('只读标识保留在卡片上，只对 permission_mode=read-only 的助理出现', async () => {
    renderWithRouter(vi.fn());

    await screen.findByText('SRE 专家');
    expect(screen.getByText('只读')).toBeInTheDocument();
    // userAgent 没有 permission_mode，不应带只读标识 → 全页只 diskAgent 一处
    expect(screen.getAllByText('只读')).toHaveLength(1);
  });

  it('超过上限的工具折叠成 +N Chip', async () => {
    renderWithRouter(vi.fn());

    await screen.findByText('SRE 专家');
    // diskAgent.tools 有 5 个，上限 4 → 折叠出 +1
    expect(screen.getByText(`+${diskHiddenToolCount}`)).toBeInTheDocument();
    // userAgent 只有 1 个工具不该有 +N → 全页只有溢出那张卡带 +1
    expect(screen.getAllByText(`+${diskHiddenToolCount}`)).toHaveLength(1);
  });

  it('开始对话 creates a persona session and navigates to the chat', async () => {
    const onNavigateChange = vi.fn();
    let postedBody: Record<string, unknown> | null = null;
    server.use(
      http.post('/api/v1/chat/sessions', async ({ request }) => {
        postedBody = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json({
          id: 's-new',
          user_id: 1,
          title: 'x',
          agent_id: 'specialist-sre',
        });
      }),
    );
    renderWithRouter(onNavigateChange);
    // 第一张卡是 specialist-sre（按 builtinRank 排在自定义助理之前）
    await userEvent.click((await screen.findAllByText('开始对话'))[0]);
    await waitFor(() => expect(onNavigateChange).toHaveBeenCalledWith('/chat/s-new'));
    // 会话必须绑定被点那张卡的 persona，否则「persona 会话」名不副实
    expect(postedBody).toMatchObject({ agent_id: diskAgent.name });
  });

  it('keeps the user on the page and shows an inline error when the session cannot be created', async () => {
    const onNavigateChange = vi.fn();
    server.use(
      http.post('/api/v1/chat/sessions', () =>
        HttpResponse.json({ message: '创建失败' }, { status: 500 }),
      ),
    );
    renderWithRouter(onNavigateChange);
    await userEvent.click((await screen.findAllByText('开始对话'))[0]);

    expect(await screen.findByText(/失败/)).toBeInTheDocument();
    expect(onNavigateChange).not.toHaveBeenCalledWith('/chat/s-new');
    // 失败时不弹详情：按钮的 stopPropagation 生效，没有误触发卡片的 onView
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});

// agents-gallery delta：模型绑定三态呈现——绑定的 persona 卡/详情显示
// provider/model；未绑定显示「跟随会话」；降级绑定（后端已把失效绑定
// 置空）如实按未绑定渲染，前端不编造值。
describe('AgentsPage 模型绑定呈现', () => {
  beforeEach(() => {
    localStorage.setItem('opskeeper-locale', 'zh-CN');
    useAgents.setState({ byName: {}, loaded: false, loading: null });
    localStorage.removeItem('opskeeper.recent-agents');
    useRecentAgents.setState({ recent: [] });
    server.use(
      http.get('/api/v1/agents', () =>
        HttpResponse.json({ items: [diskAgent, boundAgent], total: 2 }),
      ),
      http.get(listURL, () => HttpResponse.json({ items: [], total: 0 })),
    );
  });

  it('详情弹窗展示 provider/model 绑定', async () => {
    render(
      <MemoryRouter>
        <AgentsPage />
      </MemoryRouter>,
    );
    await userEvent.click((await screen.findAllByText('my_rca_helper'))[0]);

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText('deepseek/deepseek-chat')).toBeInTheDocument();
    expect(within(dialog).queryByText(/跟随会话/)).not.toBeInTheDocument();
  });

  it('未绑定 persona 详情显示「跟随会话」', async () => {
    render(
      <MemoryRouter>
        <AgentsPage />
      </MemoryRouter>,
    );
    await userEvent.click(await screen.findByText('SRE 专家'));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getAllByText(/跟随会话/).length).toBeGreaterThan(0);
    // 未绑定 = 无编造的 provider/model
    expect(within(dialog).queryByText(/deepseek/)).not.toBeInTheDocument();
  });
});


// ---- 最近使用记录（team-memory-and-collaboration 任务 2.2 的钩子）----
//
// 档案墙有两个发起会话的入口：卡片的「开始对话」与详情弹窗的「使用此助理」。
// 两者都在 createSession 成功后记一次使用；失败不记。记录本身的行为在
// store/recentAgents.test.ts 里测，这里只测「这个页面的这两个入口有没有把
// 成功的派发接到记录上」——漏挂一个钩子，用户就会发现自己明明用过的助理
// 没有排到前面。

const sessionURL = '/api/v1/chat/sessions';

describe('AgentsPage：最近使用记录钩子', () => {
  beforeEach(() => {
    localStorage.setItem('opskeeper-locale', 'zh-CN');
    useAgents.setState({ byName: {}, loaded: false, loading: null });
    localStorage.removeItem('opskeeper.recent-agents');
    useRecentAgents.setState({ recent: [] });
    server.use(
      http.get('/api/v1/agents', () =>
        HttpResponse.json({ items: [diskAgent], total: 1 }),
      ),
      http.get(listURL, () => HttpResponse.json({ items: [], total: 0 })),
    );
  });

  it('卡片「开始对话」创建成功后，该 persona 记入最近使用', async () => {
    let created: { agent_id?: string } | undefined;
    server.use(
      http.post(sessionURL, async ({ request }) => {
        created = (await request.json()) as { agent_id?: string };
        return HttpResponse.json({ id: 'sess-new-1', title: 't' });
      }),
    );
    const user = userEvent.setup();
    renderWithRouter(() => {});
    await user.click(await screen.findByRole('button', { name: '开始对话' }));

    await waitFor(() => expect(recentAgentIds()).toContain('specialist-sre'));
    expect(created?.agent_id).toBe('specialist-sre');
  });

  it('详情弹窗「使用此助理」创建成功后同样记入', async () => {
    server.use(
      http.post(sessionURL, () => HttpResponse.json({ id: 'sess-new-2', title: 't' })),
    );
    const user = userEvent.setup();
    renderWithRouter(() => {});
    // 卡片主体打开详情
    await user.click(await screen.findByRole('button', { name: /specialist-sre/ }));

    await user.click(await screen.findByRole('button', { name: '使用此助理' }));

    await waitFor(() => expect(recentAgentIds()).toContain('specialist-sre'));
  });

  it('创建失败时不记：失败的那次不算一次使用', async () => {
    server.use(
      http.post(sessionURL, () => HttpResponse.json({ error: 'boom' }, { status: 500 })),
    );
    const user = userEvent.setup();
    renderWithRouter(() => {});
    await user.click(await screen.findByRole('button', { name: '开始对话' }));

    // 失败路径把 busy 复位，按钮文案从「创建中…」回到「开始对话」。
    await waitFor(() => expect(screen.getByRole('button', { name: '开始对话' })).toBeEnabled());
    expect(recentAgentIds()).toEqual([]);
  });
});

// ---- 档案墙的「最近使用」分组（team-memory-and-collaboration 任务 2.3）----
//
// 档案墙对没用过的助理保留精选顺序（BUILTIN_ORDER：默认 → 诊断 → SRE/Ops →
// 资源三件 → 审核），那是给新用户的分诊导轨，不该被使用习惯冲掉。所以这里
// 不是"整体按最近使用排"，而是：用过的提成最前面一个分组，其余的原序不动。
//
// 刻意用精选序里靠后的 persona（disk / network）当"最近使用"——若实现成了
// 整体重排，它们的位移会一眼看出来；若没生效，分组不会出现。

const roster = ['default', 'specialist-sre', 'specialist-ops', 'specialist-disk', 'specialist-network'].map(
  (name) => ({
    name,
    description: '',
    when_to_use: '',
    system_prompt: '',
    tools: [],
    permission_mode: 'read-only',
    source: 'disk',
  }),
);

describe('AgentsPage：最近使用分组', () => {
  beforeEach(() => {
    localStorage.setItem('opskeeper-locale', 'zh-CN');
    useAgents.setState({ byName: {}, loaded: false, loading: null });
    localStorage.removeItem('opskeeper.recent-agents');
    useRecentAgents.setState({ recent: [] });
    server.use(
      http.get('/api/v1/agents', () => HttpResponse.json({ items: roster, total: roster.length })),
      http.get(listURL, () => HttpResponse.json({ items: [], total: 0 })),
    );
  });

  it('没有记录时不出现分组，顺序即精选序', async () => {
    render(
      <MemoryRouter>
        <AgentsPage />
      </MemoryRouter>,
    );
    await screen.findByText('运维专家');
    expect(screen.queryByText('最近使用')).not.toBeInTheDocument();
    // 精选序（BUILTIN_ORDER）：default → sre → ops → … network → disk。
    expect(namesInOrder()).toEqual(['default', 'specialist-sre', 'specialist-ops', 'specialist-network', 'specialist-disk']);
  });

  it('有记录时最前面出现分组，组内按最近使用；其余保持精选序且不重复', async () => {
    useRecentAgents.setState({
      recent: [
        { id: 'specialist-disk', usedAt: 200 },
        { id: 'specialist-network', usedAt: 100 },
      ],
    });
    render(
      <MemoryRouter>
        <AgentsPage />
      </MemoryRouter>,
    );
    await screen.findByText('最近使用');

    const group = screen.getByTestId('recent-agents-group');
    expect(group.querySelectorAll('[data-agent-card]')).toHaveLength(2);
    expect(namesInOrder(group)).toEqual(['specialist-disk', 'specialist-network']);

    // 分组之外：default / sre / ops 按精选序，disk 与 network 不再出现
    const rest = screen.getByTestId('other-agents-group');
    expect(namesInOrder(rest)).toEqual(['default', 'specialist-sre', 'specialist-ops']);
    // 整页每个助理恰好一张卡
    expect(namesInOrder().filter((n) => n === 'specialist-disk')).toHaveLength(1);
  });

  it('记录里有、后端这次没返回的 persona 不占位', async () => {
    useRecentAgents.setState({ recent: [{ id: 'retired-agent', usedAt: 300 }] });
    render(
      <MemoryRouter>
        <AgentsPage />
      </MemoryRouter>,
    );
    await screen.findByText('运维专家');
    expect(screen.queryByText('最近使用')).not.toBeInTheDocument();
    expect(namesInOrder()).toHaveLength(roster.length);
  });

  it('英文界面下分组与顺序同样正确（双语）', async () => {
    useRecentAgents.setState({ recent: [{ id: 'specialist-disk', usedAt: 200 }] });
    setLocale('en-US');
    try {
      render(
        <MemoryRouter>
          <AgentsPage />
        </MemoryRouter>,
      );
      await screen.findByText('Recent');

      expect(namesInOrder(screen.getByTestId('recent-agents-group'))).toEqual(['specialist-disk']);
      expect(namesInOrder(screen.getByTestId('other-agents-group'))).toEqual([
        'default',
        'specialist-sre',
        'specialist-ops',
        'specialist-network',
      ]);
      // 分组之外的顺序与中文界面下完全一致：语言不参与排序
      expect(screen.getByText('Disk specialist')).toBeInTheDocument();
    } finally {
      setLocale('zh-CN');
    }
  });

  it('搜索时不出现分组：结果按精选序', async () => {
    useRecentAgents.setState({ recent: [{ id: 'specialist-network', usedAt: 300 }] });
    const user = userEvent.setup();
    render(
      <MemoryRouter>
        <AgentsPage />
      </MemoryRouter>,
    );
    await screen.findByText('最近使用');

    await user.type(screen.getByPlaceholderText(/搜索/), '专家');

    await waitFor(() => expect(screen.queryByText('最近使用')).not.toBeInTheDocument());
    expect(namesInOrder()).toEqual(['specialist-sre', 'specialist-ops', 'specialist-network', 'specialist-disk']);
  });
});

/** 按 DOM 顺序取卡片上的 agent name（卡片标题的 title 属性）。 */
function namesInOrder(root: HTMLElement | Document = screen.getByRole('main')): string[] {
  const els = (root as ParentNode).querySelectorAll<HTMLElement>('[data-agent-card]');
  return Array.from(els).map((el) => el.dataset.agentCard ?? '');
}
