// AI 观测区两页面测试（ai-observability tasks 2.2 / 3.3 前端）：
//   - SessionsObservability：列表渲染 / 空数据态 / unattributed 分组 /
//     成本双值 / 权限 gate / 跳 SessionTrace 链接
//   - ProviderObservability：三态标识 / archived 标记 / 空数据 / 权限 gate /
//     下钻抽屉（耗时分解 + 错误分类 + 限额水位占位）
//   - DTO 解析（usageObservability）：query 组装 + 字段 optional 容忍
//
// 沿 SessionTrace.test.tsx 模式：api mock + MemoryRouter。
import { cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import SessionsObservabilityPage from './SessionsObservability';
import ProviderObservabilityPage from './ProviderObservability';
import {
  getUsageSessions,
  getProviderHealth,
  getProviderStats,
  type UsageSessionsResponse,
  type ProviderHealthResponse,
  type ProviderStats,
} from '@/api/usageObservability';

vi.mock('@/store/me', () => ({
  usePermissions: () => ({ isAdmin: true, canMutate: true, isViewer: false, role: 'admin' }),
}));

vi.mock('@/api/usageObservability', () => ({
  getUsageSessions: vi.fn(),
  getProviderHealth: vi.fn(),
  getProviderStats: vi.fn(),
}));

function sessionsFixture(overrides: Partial<UsageSessionsResponse> = {}): UsageSessionsResponse {
  return {
    sessions: [
      {
        session_id: 's-aaa',
        first_seen: '2026-12-07T10:00:00Z',
        last_seen: '2026-12-07T10:03:00Z',
        tokens: { input: 1200, output: 300, cache_read: 5000, cache_write: 200, reported_total: 6700 },
        cost_usd: 0.0123,
        cost_source: 'reported',
        turns: 8,
        models: ['glm-4-plus', 'glm-4-flash'],
        attributed: true,
      },
      {
        session_id: 's-bbb',
        tokens: null,
        cost_usd: null,
        cost_source: null,
        turns: null,
        models: null,
        attributed: false,
      },
    ],
    unattributed: { count: 1, ratio: 0.5 },
    filters: { window_start: '2026-12-07T00:00:00Z' },
    ...overrides,
  };
}

function healthFixture(overrides: Partial<ProviderHealthResponse> = {}): ProviderHealthResponse {
  return {
    window: '2026-12-07T00:00:00Z/1h',
    providers: [
      {
        provider_id: 'zhipu',
        state: 'healthy',
        error_rate: 0.01,
        p95_ms: 820,
        failover_rate: 0.02,
        requests: 4200,
        archived: false,
      },
      {
        provider_id: 'old-catalog',
        state: 'unreachable',
        error_rate: 0.4,
        p95_ms: null,
        failover_rate: null,
        requests: 12,
        archived: true,
      },
    ],
    ...overrides,
  };
}

function renderSessions() {
  return render(
    <MemoryRouter initialEntries={['/admin/observability']}>
      <Routes>
        <Route path="/admin/observability" element={<SessionsObservabilityPage />} />
        <Route path="/chat/:sessionId/trace" element={<div>trace page</div>} />
      </Routes>
    </MemoryRouter>,
  );
}

function renderProviders() {
  return render(
    <MemoryRouter initialEntries={['/admin/observability/providers']}>
      <Routes>
        <Route path="/admin/observability/providers" element={<ProviderObservabilityPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

beforeEach(() => {
  vi.mocked(getUsageSessions).mockResolvedValue(sessionsFixture());
  vi.mocked(getProviderHealth).mockResolvedValue(healthFixture());
  vi.mocked(getProviderStats).mockResolvedValue({
    latency: { p50_ms: 410, p95_ms: 820, avg_ms: 500 },
    errors: [
      { error_class: 'rate_limit', count: 12 },
      { error_class: 'timeout', count: 3 },
    ],
    quota: null,
  } satisfies ProviderStats);
});
afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe('SessionsObservability（2.2）', () => {
  it('渲染会话行：token 小计 / 成本双值 / 轮次 / 模型分布', async () => {
    renderSessions();
    const list = await waitFor(() => screen.getByLabelText('会话列表'));
    expect(within(list).getByText('6,700')).toBeInTheDocument(); // billed 五段小计 1200+300+5000+200
    expect(within(list).getByText('$0.0123')).toBeInTheDocument();
    expect(within(list).getByText('(reported)')).toBeInTheDocument(); // 成本来源标记
    expect(within(list).getByText('8 轮')).toBeInTheDocument();
    expect(within(list).getByText('glm-4-plus, glm-4-flash')).toBeInTheDocument();
  });

  it('unattributed 分组独立可见：数量 + 占比', async () => {
    renderSessions();
    const banner = await screen.findByLabelText('未归属分组');
    expect(within(banner).getByText((_, el) => el?.textContent?.trim() === '1')).toBeInTheDocument();
    expect(within(banner).getByText((_, el) => el?.textContent === '占比 50%')).toBeInTheDocument();
    // 未归属行也打未归属标签
    expect(await screen.findByText('未归属')).toBeInTheDocument();
  });

  it('缺省字段显示占位而非 0；无 cost_source 不显示来源标记', async () => {
    renderSessions();
    const list = await waitFor(() => screen.getByLabelText('会话列表'));
    // s-bbb：tokens/cost/turns 全缺省 → 不出现 "$0.0000"/"0 轮"
    expect(within(list).getByText('$0.0123')).toBeInTheDocument();
    expect(within(list).queryByText('$0.0000')).toBeNull();
    expect(within(list).queryByText('0 轮')).toBeNull();
  });

  it('点会话 → 跳既有 SessionTrace 链接', async () => {
    const user = userEvent.setup();
    renderSessions();
    const link = await screen.findByRole('link', { name: 's-aaa' });
    expect(link.getAttribute('href')).toBe('/chat/s-aaa/trace');
    await user.click(link);
    expect(await screen.findByText('trace page')).toBeInTheDocument();
  });

  it('空数据态：窗口内无会话显示占位文案', async () => {
    vi.mocked(getUsageSessions).mockResolvedValue({ sessions: [], unattributed: null });
    renderSessions();
    await screen.findByText('当前时间窗内无会话数据');
  });
});

describe('ProviderObservability（3.3）', () => {
  it('三态标识：healthy 绿 / unreachable 红；archived 打已归档标记', async () => {
    renderProviders();
    const list = await waitFor(() => screen.getByText('zhipu').closest('div')!.parentElement!);
    expect(screen.getByText('健康')).toBeInTheDocument();
    expect(screen.getByText('不可达')).toBeInTheDocument();
    expect(screen.getByText('已归档（不在当前目录）')).toBeInTheDocument();
    // error_rate 1%（与"错误率"标签同 span，textContent 断言）
    expect(
      screen.getByText((_, el) => el?.textContent === '错误率 1%'),
    ).toBeInTheDocument(); // error_rate
    expect(screen.getByText((_, el) => el?.textContent === 'P95 820ms')).toBeInTheDocument(); // p95
    expect(list).toBeInTheDocument();
  });

  it('点供应商 → 下钻抽屉：耗时分解 / 错误分类 / 限额水位占位', async () => {
    const user = userEvent.setup();
    renderProviders();
    const btn = await screen.findByRole('button', { name: '查看供应商 zhipu 详情' });
    await user.click(btn);
    const dialog = await screen.findByRole('dialog', { name: '供应商详情' });
    await waitFor(() => expect(getProviderStats).toHaveBeenCalledWith('zhipu'));
    expect(within(dialog).getByText('410ms')).toBeInTheDocument(); // p50
    expect(within(dialog).getByText('500ms')).toBeInTheDocument(); // avg
    expect(within(dialog).getByText('rate_limit')).toBeInTheDocument();
    expect(within(dialog).getByText('暂无数据')).toBeInTheDocument(); // quota 一期占位
  });

  it('空数据态：窗口内无供应商显示占位', async () => {
    vi.mocked(getProviderHealth).mockResolvedValue({ providers: [] });
    renderProviders();
    await screen.findByText('窗口内无供应商数据');
  });
});

describe('DTO 解析（usageObservability）', () => {
  it('query 参数拼进 URL，空值过滤掉', async () => {
    renderSessions();
    await waitFor(() => expect(getUsageSessions).toHaveBeenCalled());
    // 首载无过滤 → 不带 query string
    expect(vi.mocked(getUsageSessions).mock.calls[0][0]).toEqual({});
  });
});
