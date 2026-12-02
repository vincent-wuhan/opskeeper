// SessionTrace 测试 —— 审计视图的渲染接线（tasks 4.5）：
//   - 聚合数值渲染（含缓存命中率与 token 分段图例）
//   - 缓存命中率缺省态：显示"无数据"，绝不显示 0%（spec"无缓存数据不造假"）
//   - capabilities.can_read_dump=false：无 dump 入口（spec"开关关闭时入口
//     隐藏，非置灰"）；true 时入口出现且打开抽屉拉 dump
//   - 子代理下钻：children 点击 → 以子代理 session_id 重新请求；面包屑返回
//   - 无数据态：旧会话 NULL 列显示"—"占位而非 0
//
// 沿 ChatThread.test.tsx 的模式：api mock + MemoryRouter 直挂路由。
import { cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import SessionTracePage from './SessionTrace';
import {
  getDump,
  getTrace,
  type SessionTraceData,
} from '@/api/chatTrace';

vi.mock('@/store/me', () => ({
  usePermissions: () => ({ isAdmin: true, canMutate: true, isViewer: false, role: 'admin' }),
}));

vi.mock('@/api/chatTrace', () => ({
  getTrace: vi.fn(),
  getDump: vi.fn(),
}));

function traceFixture(overrides: Partial<SessionTraceData> = {}): SessionTraceData {
  return {
    session_id: 's-root',
    turns: [
      {
        seq: 1,
        message_id: 'm1',
        role: 'assistant',
        model: 'glm-4-plus',
        tokens: { input: 1200, output: 300, cache_read: 5000, cache_write: 200, reported_total: 6700 },
        cost_usd: 0.0123,
        duration_ms: 820,
        started_at: '2026-12-02T10:00:00Z',
        request_id: 'req-abc123',
        tool_calls: [
          { id: 't1', name: 'cloud_bash', status: 'success', duration_ms: 120, error: null },
        ],
      },
      {
        seq: 2,
        message_id: 'm2',
        role: 'assistant',
        model: 'glm-4-plus',
        tokens: { input: 900, output: 150, cache_read: null, cache_write: null, reported_total: null },
        cost_usd: null,
        duration_ms: null,
        request_id: null,
      },
    ],
    aggregates: {
      turns: 2,
      llm_calls: 2,
      tool_calls: 1,
      tokens_total: { input: 2100, output: 450, cache_read: 5000, cache_write: 200, reported_total: 7750 },
      // cache_hit_ratio = 5000 / (2100 + 5000 + 200) ≈ 68.5% → 68%
      cache_hit_ratio: 0.6849,
      cost_total: 0.0123,
      wall_ms: 940,
    },
    children: [],
    capabilities: { dump_enabled: true, can_read_dump: true },
    ...overrides,
  };
}

function renderAt(entry: string) {
  return render(
    <MemoryRouter initialEntries={[entry]}>
      <Routes>
        <Route path="/chat/:sessionId/trace" element={<SessionTracePage />} />
      </Routes>
    </MemoryRouter>,
  );
}

// 聚合条 section（role/aria-label 定位，断言作用域收窄到聚合条内部）。
function aggregatesSection() {
  return screen.getByLabelText('会话聚合');
}

beforeEach(() => {
  vi.mocked(getTrace).mockResolvedValue(traceFixture());
  vi.mocked(getDump).mockResolvedValue({
    dump_id: 'd1',
    session_id: 's-root',
    message_id: 'm1',
    provider: 'zhipu',
    model: 'glm-4-plus',
    transport_meta: { method: 'POST', url: 'https://api.example/v1/chat', status_code: 200, duration_ms: 820 },
    payload: '{"messages":[{"role":"user","content":"hi"}]}',
    payload_sha256: 'deadbeef',
    truncated: false,
  });
});
afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

describe('SessionTrace 聚合条渲染', () => {
  it('渲染头部聚合数值与 token 分段图例', async () => {
    renderAt('/chat/s-root/trace');
    const agg = await waitFor(() => aggregatesSection());
    const stats = within(agg).getAllByText('2');
    expect(stats.length).toBeGreaterThanOrEqual(1); // turns（2）与其他含"2"的统计值
    expect(within(agg).getByText('68%')).toBeInTheDocument(); // cache_hit_ratio
    expect(within(agg).getByText('$0.0123')).toBeInTheDocument();
    expect(within(agg).getByText('940ms')).toBeInTheDocument(); // wall_ms
    // 四段图例数值（未折叠口径）
    expect(within(agg).getByText('5,000')).toBeInTheDocument(); // cache_read
    expect(within(agg).getByText('7,750')).toBeInTheDocument(); // reported_total
  });

  it('逐轮行渲染模型 / 耗时 / request_id 与工具调用计数', async () => {
    renderAt('/chat/s-root/trace');
    // 两轮同模型 → 至少出现一次
    expect((await screen.findAllByText('glm-4-plus')).length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText('#1')).toBeInTheDocument();
    expect(screen.getByText('#2')).toBeInTheDocument();
    // request_id 可见（≤12 字符原样显示）
    expect(screen.getByText('req-abc123')).toBeInTheDocument();
    // 耗时列（m1 有值；m2 NULL → 占位"—"）
    expect(screen.getByText('820ms')).toBeInTheDocument();
  });
});

describe('无数据态（4.4）', () => {
  it('旧会话 NULL 列显示占位而非 0；缓存命中率缺省显示"无数据"', async () => {
    vi.mocked(getTrace).mockResolvedValue(
      traceFixture({
        aggregates: {
          turns: 2,
          llm_calls: 2,
          tool_calls: 1,
          // 全 NULL token + 缺省 cache_hit_ratio（字段不出现）
          tokens_total: null,
          cost_total: null,
          wall_ms: null,
        },
        turns: [
          {
            seq: 1,
            message_id: 'old-1',
            role: 'assistant',
            model: null,
            tokens: null,
            cost_usd: null,
            duration_ms: null,
            request_id: null,
          },
        ],
      }),
    );
    renderAt('/chat/s-root/trace');
    const agg = await waitFor(() => aggregatesSection());
    expect(within(agg).getByText('无数据')).toBeInTheDocument();
    // cost / wall 占位
    const dashes = within(agg).getAllByText('—');
    expect(dashes.length).toBeGreaterThanOrEqual(2);
    // 逐轮行：无 token 数据占位 + 无 request_id 占位
    expect(screen.getByText('token 无数据')).toBeInTheDocument();
    expect(screen.getByText('无 request_id')).toBeInTheDocument();
  });
});

describe('dump 抽屉入口（4.2）', () => {
  it('capabilities.can_read_dump=false 时入口不渲染（隐藏，非置灰）', async () => {
    vi.mocked(getTrace).mockResolvedValue(
      traceFixture({ capabilities: { dump_enabled: false, can_read_dump: false } }),
    );
    renderAt('/chat/s-root/trace');
    await waitFor(() => expect(screen.getByText('#1')).toBeInTheDocument());
    expect(screen.queryByLabelText('查看原始请求')).toBeNull();
  });

  it('can_read_dump=true 时入口渲染，点击后拉取 dump 并展示传输元数据', async () => {
    renderAt('/chat/s-root/trace');
    const entries = await screen.findAllByLabelText('查看原始请求');
    await userEvent.click(entries[0]);
    await waitFor(() => expect(getDump).toHaveBeenCalledWith('s-root', 'm1'));
    const dialog = await screen.findByRole('dialog', { name: '原始请求' });
    expect(within(dialog).getByText('https://api.example/v1/chat')).toBeInTheDocument();
    expect(within(dialog).getByText('zhipu')).toBeInTheDocument();
    // payload 美化后可见
    expect(within(dialog).getByText(/"content": "hi"/)).toBeInTheDocument();
  });
});

describe('子代理下钻（4.3）', () => {
  it('children 点击 → 以子代理 session_id 重新请求；面包屑返回父会话', async () => {
    const childTrace = traceFixture({ session_id: 's-child' });
    childTrace.children = [];
    vi.mocked(getTrace).mockImplementation(async (id) =>
      String(id) === 's-child'
        ? childTrace
        : traceFixture({
            children: [
              { session_id: 's-child', agent: 'net-diag', title: '网络排查', status: 'success' },
            ],
          }),
    );
    const user = userEvent.setup();
    renderAt('/chat/s-root/trace');

    // 子代理列表出现，点击下钻
    const drill = await screen.findByRole('button', { name: /net-diag/ });
    await user.click(drill);
    await waitFor(() => {
      expect(getTrace).toHaveBeenCalledWith('s-child');
    });

    // 面包屑出现（父会话 + 当前子代理），点击父层返回
    await screen.findByText('net-diag');
    const parentLink = screen.getByRole('button', { name: '父会话' });
    await user.click(parentLink);
    await waitFor(() => {
      // popTo(0) 后栈只剩入口层，重新拉父会话
      expect(getTrace).toHaveBeenLastCalledWith('s-root');
    });
  });

  it('无 children 时不渲染子代理区块', async () => {
    renderAt('/chat/s-root/trace');
    await waitFor(() => expect(screen.getByText('#1')).toBeInTheDocument());
    expect(screen.queryByLabelText('子代理会话')).toBeNull();
  });
});
