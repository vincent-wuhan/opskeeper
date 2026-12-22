// 预算管理页测试（ai-observability task 4.3 前端）：
//   - 列表渲染：进度条 / blocked 标记 / null 上限不显示进度 / 空用量态
//   - 新建表单提交的 payload 形状（null 与 0 的区分、两个上限都留空被拦）
//   - scope+period 重复等校验错误展示在表单上
//   - 删除确认在 blocked 态提示"会解除阻断"
//   - 空数据态 / 编辑 / 权限 gate
//
// 沿 priceTables.test.tsx 模式：api mock + MemoryRouter。
import { cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import BudgetsPage from './Budgets';
import { usePermissions } from '@/store/me';
import { ApiError } from '@/api/client';
import {
  buildBudgetInput,
  emptyBudgetForm,
  getUsageRatio,
  isBudgetConflictError,
  type Budget,
  type BudgetFormState,
  type BudgetUsage,
} from '@/api/budgets';
import {
  createBudget,
  deleteBudget,
  listBudgets,
  updateBudget,
} from '@/api/budgets';

vi.mock('@/store/me', () => ({
  usePermissions: vi.fn(() => ({ isAdmin: true, canMutate: true, isViewer: false, role: 'admin' })),
}));

vi.mock('@/api/budgets', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/budgets')>();
  return {
    ...actual,
    listBudgets: vi.fn(),
    createBudget: vi.fn(),
    updateBudget: vi.fn(),
    deleteBudget: vi.fn(),
  };
});

function budgetFixture(overrides: Partial<Budget> = {}): Budget {
  return {
    id: 1,
    name: '平台组月度',
    scope_type: 'team',
    scope_id: 'team-42',
    period: 'monthly',
    token_limit: 1_000_000,
    cost_limit_usd: 500,
    action: 'alert',
    enabled: true,
    blocked: false,
    usage: {
      tokens: 250_000,
      cost_usd: 100,
      cost_known: true,
      window_start: '2026-12-01T00:00:00Z',
      window_end: '2027-01-01T00:00:00Z',
    },
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
    ...overrides,
  };
}

function renderPage() {
  return render(
    <MemoryRouter initialEntries={['/admin/observability/budgets']}>
      <Routes>
        <Route path="/admin/observability/budgets" element={<BudgetsPage />} />
        <Route path="/admin/observability/prices" element={<div>prices page</div>} />
      </Routes>
    </MemoryRouter>,
  );
}

beforeEach(() => {
  vi.mocked(usePermissions).mockReturnValue({ isAdmin: true, canMutate: true, isViewer: false, role: 'admin' } as never);
  vi.mocked(listBudgets).mockResolvedValue({ items: [budgetFixture()] });
  vi.mocked(createBudget).mockResolvedValue(budgetFixture({ id: 9 }));
  vi.mocked(updateBudget).mockResolvedValue({ ok: true, id: 1 });
  vi.mocked(deleteBudget).mockResolvedValue(undefined);
});
afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

async function openCreate(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole('button', { name: '新建预算' }));
  return screen.getByRole('dialog', { name: '新建预算' });
}

// 填到"可提交"的最小表单。
async function fillMinimal(user: ReturnType<typeof userEvent.setup>, dialog: HTMLElement) {
  await user.type(within(dialog).getByLabelText(/范围 ID（scope_id）/), 'team-42');
  await user.type(within(dialog).getByLabelText(/^Token 上限/), '1000000');
}

describe('Budgets（4.3）列表', () => {
  it('渲染预算行：范围 / 周期 / 上限 / 动作 / 启用 / 用量进度', async () => {
    renderPage();
    const body = await waitFor(() => screen.getByLabelText('预算列表'));
    expect(within(body).getByText('平台组月度')).toBeInTheDocument();
    expect(within(body).getByText('团队')).toBeInTheDocument();
    expect(within(body).getByText('team-42')).toBeInTheDocument();
    expect(within(body).getByText('每月（monthly）')).toBeInTheDocument();
    expect(within(body).getByText('1,000,000')).toBeInTheDocument();
    expect(within(body).getByText('500')).toBeInTheDocument();
    expect(within(body).getByText('仅告警（alert）')).toBeInTheDocument();
    expect(within(body).getByText('启用')).toBeInTheDocument();
    // 250,000 / 1,000,000 = 25%；100 / 500 = 20%
    expect(within(body).getByText('25.0%')).toBeInTheDocument();
    expect(within(body).getByText('20.0%')).toBeInTheDocument();
    expect(within(body).queryByText('已阻断')).toBeNull();
    expect(within(body).queryByText(/超限/)).toBeNull(); // 前端不自己判超限
  });

  it('block 且 blocked：显示"已阻断"，不显示"超限"字样', async () => {
    vi.mocked(listBudgets).mockResolvedValue({
      items: [
        budgetFixture({
          id: 2,
          action: 'block',
          blocked: true,
          // 后端的 wire 形状：cost_usd 恒是数字，"没有成本数据"由
          // cost_known=false 表达。把它当 0 去除以上限会得到 0%。
          usage: {
            tokens: 1_200_000,
            cost_usd: 0,
            cost_known: false,
            window_start: '2026-12-01T00:00:00Z',
            window_end: '2027-01-01T00:00:00Z',
          },
        }),
      ],
    });
    renderPage();
    const body = await waitFor(() => screen.getByLabelText('预算列表'));
    expect(within(body).getByText('可断流（block）')).toBeInTheDocument();
    expect(within(body).getByText('已阻断')).toBeInTheDocument();
    // 120% 只展示百分比，不造"已超限"
    expect(within(body).getByText('120.0%')).toBeInTheDocument();
    expect(within(body).queryByText(/已?超限/)).toBeNull();
    // 有调用但没有成本数据 → "无成本数据"，与"暂无用量"区分开；
    // 绝不能把 cost_known=false 的 0 画成 0%
    expect(within(body).getByText(/无成本数据 \/ 500/)).toBeInTheDocument();
    expect(within(body).queryByText(/暂无用量 \/ 500/)).toBeNull();
    expect(within(body).queryByText('0.0%')).toBeNull();
  });

  it('null 上限的那项不显示进度；usage 缺省时显示暂无用量', async () => {
    vi.mocked(listBudgets).mockResolvedValue({
      items: [
        budgetFixture({ id: 3, token_limit: null, cost_limit_usd: 12.5, usage: undefined }),
      ],
    });
    renderPage();
    const body = await waitFor(() => screen.getByLabelText('预算列表'));
    // token 未设上限：两处"不设上限"只有成本列不该出现
    const tokenBars = within(body).queryAllByRole('progressbar', { name: 'Token' });
    const costBars = within(body).queryAllByRole('progressbar', { name: /成本/ });
    expect(tokenBars).toHaveLength(0);
    expect(costBars).toHaveLength(1);
    expect(costBars[0]).not.toHaveAttribute('aria-valuenow'); // 缺数据不读成 0%
    expect(within(body).getByText(/暂无用量 \/ 12\.5/)).toBeInTheDocument();
    expect(within(body).getAllByText('不设上限')).toHaveLength(1);
    expect(within(body).queryByText('0.0%')).toBeNull();
  });

  it('停用 + 无名称的预算：名称显示占位符', async () => {
    vi.mocked(listBudgets).mockResolvedValue({
      items: [budgetFixture({ id: 4, name: '', enabled: false, usage: null })],
    });
    renderPage();
    const body = await waitFor(() => screen.getByLabelText('预算列表'));
    expect(within(body).getByText('停用')).toBeInTheDocument();
    expect(within(body).getByText('—')).toBeInTheDocument();
  });

  it('空数据态：暂无预算，不造行', async () => {
    vi.mocked(listBudgets).mockResolvedValue({ items: [] });
    renderPage();
    await screen.findByText('暂无预算');
    expect(screen.queryByLabelText('预算列表')).toBeNull();
    expect(screen.queryByText('0.0%')).toBeNull();
  });

  it('items 缺省同样按空数据态处理', async () => {
    vi.mocked(listBudgets).mockResolvedValue({});
    renderPage();
    await screen.findByText('暂无预算');
  });

  it('删除带确认：确认后才调用 DELETE；非 blocked 不提示解除阻断', async () => {
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole('button', { name: '删除预算 平台组月度' }));
    const dialog = await screen.findByRole('dialog', { name: '删除预算？' });
    expect(within(dialog).queryByText(/解除阻断/)).toBeNull();
    expect(deleteBudget).not.toHaveBeenCalled();
    await user.click(within(dialog).getByRole('button', { name: '确认删除' }));
    await waitFor(() => expect(deleteBudget).toHaveBeenCalledWith(1));
  });

  it('删除已阻断的预算：确认文案提示会解除阻断', async () => {
    const user = userEvent.setup();
    vi.mocked(listBudgets).mockResolvedValue({ items: [budgetFixture({ action: 'block', blocked: true })] });
    renderPage();
    await user.click(await screen.findByRole('button', { name: '删除预算 平台组月度' }));
    const dialog = await screen.findByRole('dialog', { name: '删除预算？' });
    expect(within(dialog).getByRole('alert')).toHaveTextContent('删除会解除阻断');
    expect(deleteBudget).not.toHaveBeenCalled();
  });

  it('列表失败展示错误', async () => {
    vi.mocked(listBudgets).mockRejectedValue(new ApiError('boom', 500));
    renderPage();
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('boom'));
  });

  it('非 admin：显示需要管理员权限，不发请求', async () => {
    vi.mocked(usePermissions).mockReturnValue({ isAdmin: false, canMutate: false, isViewer: true, role: 'viewer' } as never);
    renderPage();
    await screen.findByText('需要管理员权限');
    expect(listBudgets).not.toHaveBeenCalled();
  });

  it('与价目管理 / 会话 / 供应商观测互链', async () => {
    renderPage();
    await waitFor(() => screen.getByLabelText('预算列表'));
    expect(screen.getByRole('link', { name: '价目管理' })).toHaveAttribute('href', '/admin/observability/prices');
    expect(screen.getByRole('link', { name: '← 会话观测' })).toHaveAttribute('href', '/admin/observability');
    expect(screen.getByRole('link', { name: '供应商观测' })).toHaveAttribute('href', '/admin/observability/providers');
  });
});

describe('Budgets（4.3）新建表单', () => {
  it('默认值：alert + monthly + user + 启用；留空 = null 不是 0；name 留空传空串', async () => {
    const user = userEvent.setup();
    renderPage();
    const dialog = await openCreate(user);
    expect(within(dialog).getByRole('radio', { name: '仅告警（alert）' })).toBeChecked();
    await fillMinimal(user, dialog);
    await user.selectOptions(within(dialog).getByLabelText(/周期（period）/), 'weekly');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));

    await waitFor(() => expect(createBudget).toHaveBeenCalledTimes(1));
    expect(vi.mocked(createBudget).mock.calls[0][0]).toEqual({
      name: '',
      scope_type: 'user',
      scope_id: 'team-42',
      period: 'weekly',
      token_limit: 1000000,
      cost_limit_usd: null, // 留空 = 不设上限
      action: 'alert',
      enabled: true,
    });
  });

  it('成本上限填 0 是显式 0，与留空（null）区分', async () => {
    const user = userEvent.setup();
    renderPage();
    const dialog = await openCreate(user);
    await user.type(within(dialog).getByLabelText(/范围 ID（scope_id）/), 'team-42');
    await user.type(within(dialog).getByLabelText(/成本上限（USD）/), '0');
    await user.type(within(dialog).getByLabelText(/名称（可选）/), ' x ');
    await user.click(within(dialog).getByRole('radio', { name: '可断流（block）' }));
    await user.click(within(dialog).getByLabelText('启用'));
    await user.click(within(dialog).getByRole('button', { name: '保存' }));

    await waitFor(() => expect(createBudget).toHaveBeenCalledTimes(1));
    expect(vi.mocked(createBudget).mock.calls[0][0]).toEqual({
      name: 'x', // trim
      scope_type: 'user',
      scope_id: 'team-42',
      period: 'monthly',
      token_limit: null,
      cost_limit_usd: 0,
      action: 'block',
      enabled: false,
    });
  });

  it('两个上限都留空：表单上提示且不提交', async () => {
    const user = userEvent.setup();
    renderPage();
    const dialog = await openCreate(user);
    await user.type(within(dialog).getByLabelText(/范围 ID（scope_id）/), 'team-42');
    expect(within(dialog).getByTestId('budget-limits-hint')).toHaveTextContent('至少填一个');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    const err = await screen.findByTestId('budget-form-error');
    expect(err).toHaveTextContent('Token 上限与成本上限至少填一个');
    expect(createBudget).not.toHaveBeenCalled();
  });

  it('scope_id 必填；非法上限（负数 / 小数 token）不提交', async () => {
    const user = userEvent.setup();
    renderPage();
    const dialog = await openCreate(user);
    await user.type(within(dialog).getByLabelText(/^Token 上限/), '10');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    expect(await screen.findByTestId('budget-form-error')).toHaveTextContent('请填写范围 ID');
    expect(createBudget).not.toHaveBeenCalled();

    await user.type(within(dialog).getByLabelText(/范围 ID（scope_id）/), 'team-42');
    await user.clear(within(dialog).getByLabelText(/^Token 上限/));
    await user.type(within(dialog).getByLabelText(/^Token 上限/), '-5');
    await user.type(within(dialog).getByLabelText(/成本上限（USD）/), '1.5');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    expect(await screen.findByTestId('budget-form-error')).toHaveTextContent('Token 上限必须是不小于 0 的整数');
    expect(createBudget).not.toHaveBeenCalled();

    await user.clear(within(dialog).getByLabelText(/^Token 上限/));
    await user.type(within(dialog).getByLabelText(/^Token 上限/), '100');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    await waitFor(() => expect(createBudget).toHaveBeenCalledTimes(1));
    expect(vi.mocked(createBudget).mock.calls[0][0]).toMatchObject({ token_limit: 100, cost_limit_usd: 1.5 });
  });

  it('scope+period 重复：后端校验错误贴在表单上，弹窗不关闭', async () => {
    const user = userEvent.setup();
    vi.mocked(createBudget).mockRejectedValue(
      new ApiError('scope team/team-42 已存在 monthly 预算', 409, 'budget_conflict', null),
    );
    renderPage();
    const dialog = await openCreate(user);
    await fillMinimal(user, dialog);
    await user.click(within(dialog).getByRole('button', { name: '保存' }));

    const alert = await screen.findByTestId('budget-conflict-error');
    expect(alert).toHaveTextContent('同一范围在同一周期内已有预算');
    expect(alert).toHaveTextContent('已存在 monthly 预算'); // 后端明细
    expect(screen.getByRole('dialog', { name: '新建预算' })).toBeInTheDocument();
    expect(screen.queryByRole('status')).toBeNull(); // 不只弹泛化 toast
  });

  it('其它校验错误原样展示后端消息（如"两个上限至少一个"由后端兜底）', async () => {
    const user = userEvent.setup();
    vi.mocked(createBudget).mockRejectedValue(new ApiError('token_limit and cost_limit_usd cannot both be null', 400));
    renderPage();
    const dialog = await openCreate(user);
    await fillMinimal(user, dialog);
    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    const err = await screen.findByTestId('budget-form-error');
    expect(err).toHaveTextContent('token_limit and cost_limit_usd cannot both be null');
    expect(screen.queryByTestId('budget-conflict-error')).toBeNull();
    expect(screen.getByRole('dialog', { name: '新建预算' })).toBeInTheDocument();
  });
});

describe('Budgets（4.3）编辑', () => {
  it('点编辑回填表单；null 上限为空输入；保存走 PUT 整体替换且保持 null', async () => {
    const user = userEvent.setup();
    vi.mocked(listBudgets).mockResolvedValue({
      items: [budgetFixture({ token_limit: 0, cost_limit_usd: null, name: 'x' })],
    });
    renderPage();
    await user.click(await screen.findByRole('button', { name: '编辑预算 x' }));
    const dialog = await screen.findByRole('dialog', { name: '编辑预算' });
    expect(within(dialog).getByLabelText(/范围类型（scope_type）/)).toHaveValue('team');
    expect(within(dialog).getByLabelText(/范围 ID（scope_id）/)).toHaveValue('team-42');
    expect(within(dialog).getByLabelText(/周期（period）/)).toHaveValue('monthly');
    expect(within(dialog).getByLabelText(/名称（可选）/)).toHaveValue('x');
    expect(within(dialog).getByLabelText(/^Token 上限/)).toHaveValue('0'); // 显式 0
    expect(within(dialog).getByLabelText(/成本上限（USD）/)).toHaveValue(''); // null → 空
    expect(within(dialog).getByRole('radio', { name: '仅告警（alert）' })).toBeChecked();
    expect(within(dialog).getByLabelText('启用')).toBeChecked();

    await user.clear(within(dialog).getByLabelText(/^Token 上限/)); // 0 → 不设上限
    await user.type(within(dialog).getByLabelText(/成本上限（USD）/), '20');
    await user.selectOptions(within(dialog).getByLabelText(/周期（period）/), 'daily');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));

    await waitFor(() => expect(updateBudget).toHaveBeenCalledWith(1, expect.anything()));
    const body = vi.mocked(updateBudget).mock.calls[0][1];
    // 整体替换：所有键显式出现，不含 id / blocked / usage
    expect(body).toEqual({
      name: 'x',
      scope_type: 'team',
      scope_id: 'team-42',
      period: 'daily',
      token_limit: null,
      cost_limit_usd: 20,
      action: 'alert',
      enabled: true,
    });
    expect(createBudget).not.toHaveBeenCalled();
  });
});

describe('budgets DTO 辅助（budgets.ts）', () => {
  const tr = (zh: string) => zh;
  const base: BudgetFormState = { ...emptyBudgetForm(), scope_id: 'u1', token_limit: '5' };

  // 完整的 usage，字段与后端 wire 一致（cost_usd 恒为数字，"没有成本
  // 数据"由 cost_known=false 表达，不是 cost_usd 为 null）。
  const usage = (o: Partial<BudgetUsage>): BudgetUsage => ({
    tokens: 0,
    cost_usd: 0,
    cost_known: true,
    window_start: '2026-12-01T00:00:00Z',
    window_end: '2027-01-01T00:00:00Z',
    ...o,
  });

  it('getUsageRatio：只算比例，不判超限', () => {
    const b = budgetFixture({ token_limit: 100, cost_limit_usd: null });
    expect(getUsageRatio({ ...b, usage: usage({ tokens: 100 }) }, 'tokens')).toEqual({ kind: 'ok', used: 100, limit: 100, percent: 100 });
    expect(getUsageRatio({ ...b, usage: usage({ tokens: 150 }) }, 'tokens')).toEqual({ kind: 'ok', used: 150, limit: 100, percent: 150 });
    expect(getUsageRatio(b, 'cost')).toEqual({ kind: 'no_limit' });
    expect(getUsageRatio({ ...b, token_limit: null }, 'tokens')).toEqual({ kind: 'no_limit' });
    expect(getUsageRatio({ ...b, usage: null }, 'tokens')).toEqual({ kind: 'no_data', limit: 100 });
    expect(getUsageRatio({ ...b, usage: undefined }, 'tokens')).toEqual({ kind: 'no_data', limit: 100 });
    // 上限为 0 无法算比例 → 按缺数据处理，不产出 Infinity
    expect(getUsageRatio({ ...b, token_limit: 0, usage: usage({ tokens: 0 }) }, 'tokens')).toEqual({ kind: 'no_data', limit: 0 });
  });

  it('getUsageRatio：成本已知才算比例；cost_known=false 不是 0%', () => {
    const b = budgetFixture({ token_limit: null, cost_limit_usd: 100 });
    expect(getUsageRatio({ ...b, usage: usage({ cost_usd: 40, cost_known: true }) }, 'cost')).toEqual({
      kind: 'ok',
      used: 40,
      limit: 100,
      percent: 40,
    });
    // 后端在"窗口内没有带成本的行"时回 cost_usd=0 + cost_known=false。
    // 当成 0 去除以上限会得到一个看起来很健康的 0%。
    expect(getUsageRatio({ ...b, usage: usage({ cost_usd: 0, cost_known: false }) }, 'cost')).toEqual({
      kind: 'cost_unknown',
      limit: 100,
    });
    // usage 整个缺省是"未测量"，不是"没有成本数据"——两者文案不同。
    expect(getUsageRatio({ ...b, usage: null }, 'cost')).toEqual({ kind: 'no_data', limit: 100 });
    // cost_known 缺省（旧后端或部分响应）同样不能当成已知。
    expect(getUsageRatio({ ...b, usage: usage({ cost_usd: 40, cost_known: undefined }) }, 'cost')).toEqual({
      kind: 'cost_unknown',
      limit: 100,
    });
    // token 一侧不看 cost_known：调用是有的。
    const withTok = budgetFixture({ token_limit: 100, cost_limit_usd: null });
    expect(getUsageRatio({ ...withTok, usage: usage({ tokens: 30, cost_known: false }) }, 'tokens')).toEqual({
      kind: 'ok',
      used: 30,
      limit: 100,
      percent: 30,
    });
  });

  it('buildBudgetInput：留空 → null；0 保持 0；两者皆空报错', () => {
    expect(buildBudgetInput(base, tr).input).toMatchObject({ token_limit: 5, cost_limit_usd: null });
    expect(buildBudgetInput({ ...base, token_limit: '', cost_limit_usd: '0' }, tr).input).toMatchObject({ token_limit: null, cost_limit_usd: 0 });
    const both = buildBudgetInput({ ...base, token_limit: '' }, tr);
    expect(both.input).toBeNull();
    expect(both.errors).toEqual(['Token 上限与成本上限至少填一个']);
    // 有别的错误时不再叠加"至少填一个"
    expect(buildBudgetInput({ ...base, scope_id: ' ' }, tr).errors).toEqual(['请填写范围 ID']);
  });

  it('isBudgetConflictError：409 / conflict 码 / 重复字样', () => {
    expect(isBudgetConflictError(new ApiError('conflict', 409))).toBe(true);
    expect(isBudgetConflictError(new ApiError('dup', 400, 'budget_conflict'))).toBe(true);
    expect(isBudgetConflictError(new ApiError('scope 已存在同一周期的预算', 422))).toBe(false); // 非冲突字样，按普通表单错误
    expect(isBudgetConflictError(new ApiError('boom', 500))).toBe(false);
    expect(isBudgetConflictError(new Error('x'))).toBe(false);
  });
});
