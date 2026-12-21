// 价目管理页测试（ai-observability task 4.1 前端）：
//   - 列表渲染：单位标注 / null 单价显示"不计价"而非 0 / 折扣与生效区间
//   - 新建表单提交的 payload 形状（null 与 0 的区分、effective_to 留空 → null）
//   - 区间重叠错误展示在表单上
//   - 空数据态 / 过滤 query / 编辑 / 删除确认 / 权限 gate
//
// 沿 observability.test.tsx 模式：api mock + MemoryRouter。
import { cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import PriceTablesPage from './PriceTables';
import { usePermissions } from '@/store/me';
import { ApiError } from '@/api/client';
import { isPriceOverlapError } from '@/api/priceTables';
import {
  createPrice,
  deletePrice,
  listPrices,
  updatePrice,
  type Price,
} from '@/api/priceTables';

vi.mock('@/store/me', () => ({
  usePermissions: vi.fn(() => ({ isAdmin: true, canMutate: true, isViewer: false, role: 'admin' })),
}));

vi.mock('@/api/priceTables', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/priceTables')>();
  return {
    ...actual,
    listPrices: vi.fn(),
    createPrice: vi.fn(),
    updatePrice: vi.fn(),
    deletePrice: vi.fn(),
  };
});

function priceFixture(overrides: Partial<Price> = {}): Price {
  return {
    id: 1,
    provider_id: 'zhipu',
    model: 'glm-4-plus',
    currency: 'USD',
    window_key: 'standard',
    input_price: 0.7,
    output_price: 2,
    cache_read_price: 0,
    cache_write_price: null,
    discount_multiplier: 0.5,
    // 周日(bit0) + 周六(bit6)；0–8 时不跨午夜
    window_days: (1 << 0) | (1 << 6),
    window_start_hour: 0,
    window_end_hour: 8,
    window_tz: 'UTC',
    effective_from: '2026-12-01T00:00:00Z',
    effective_to: null,
    enabled: true,
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
    ...overrides,
  };
}

function renderPage() {
  return render(
    <MemoryRouter initialEntries={['/admin/observability/prices']}>
      <Routes>
        <Route path="/admin/observability/prices" element={<PriceTablesPage />} />
        <Route path="/admin/observability" element={<div>session page</div>} />
      </Routes>
    </MemoryRouter>,
  );
}

beforeEach(() => {
  vi.mocked(usePermissions).mockReturnValue({ isAdmin: true, canMutate: true, isViewer: false, role: 'admin' } as never);
  vi.mocked(listPrices).mockResolvedValue({ items: [priceFixture()] });
  vi.mocked(createPrice).mockResolvedValue(priceFixture({ id: 9 }));
  vi.mocked(updatePrice).mockResolvedValue(priceFixture());
  vi.mocked(deletePrice).mockResolvedValue(undefined);
});
afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

async function openCreate(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByRole('button', { name: '新建价目' }));
  return screen.getByRole('dialog', { name: '新建价目' });
}

describe('PriceTables（4.1）列表', () => {
  it('渲染价目行：单位标注 / 单价 / 折扣时间窗 / 生效区间至今', async () => {
    renderPage();
    const body = await waitFor(() => screen.getByLabelText('价目列表'));
    // 四类单价单位显眼：表头标"每百万 token"
    expect(screen.getAllByText('每百万 token').length).toBeGreaterThanOrEqual(4);
    expect(within(body).getByText('zhipu')).toBeInTheDocument();
    expect(within(body).getByText('glm-4-plus')).toBeInTheDocument();
    expect(within(body).getByText('USD 0.7')).toBeInTheDocument();
    expect(within(body).getByText('USD 2')).toBeInTheDocument();
    // 生效区间：null effective_to → 至今
    expect(within(body).getByText('2026-12-01 00:00 → 至今')).toBeInTheDocument();
    expect(within(body).getByText('启用')).toBeInTheDocument();
  });

  it('null 单价显示"不计价"而非 0；填 0 的单价显示为 USD 0', async () => {
    renderPage();
    const body = await waitFor(() => screen.getByLabelText('价目列表'));
    const notPriced = within(body).getAllByText('不计价');
    expect(notPriced).toHaveLength(1); // 只有 cache_write 为 null
    expect(within(body).getByText('USD 0')).toBeInTheDocument(); // cache_read 填的是 0
    expect(within(body).queryByText('USD 0.0')).toBeNull();
  });

  it('无折扣 / 停用的价目', async () => {
    vi.mocked(listPrices).mockResolvedValue({
      items: [
        priceFixture({
          id: 2,
          discount_multiplier: null,
          window_days: null,
          window_start_hour: null,
          window_end_hour: null,
          window_tz: null,
          enabled: false,
          effective_to: '2026-12-31T00:00:00Z',
        }),
      ],
    });
    renderPage();
    const body = await waitFor(() => screen.getByLabelText('价目列表'));
    expect(within(body).getByText('无折扣')).toBeInTheDocument();
    expect(within(body).getByText('停用')).toBeInTheDocument();
    expect(within(body).getByText('2026-12-01 00:00 → 2026-12-31 00:00')).toBeInTheDocument();
  });

  it('空数据态：暂无价目，不造 0 价目行', async () => {
    vi.mocked(listPrices).mockResolvedValue({ items: [] });
    renderPage();
    await screen.findByText('暂无价目');
    expect(screen.queryByLabelText('价目列表')).toBeNull();
    expect(screen.queryByText('USD 0')).toBeNull();
  });

  it('items 缺省同样按空数据态处理', async () => {
    vi.mocked(listPrices).mockResolvedValue({});
    renderPage();
    await screen.findByText('暂无价目');
  });

  it('过滤：provider / model 提交进 query', async () => {
    const user = userEvent.setup();
    renderPage();
    await waitFor(() => expect(listPrices).toHaveBeenCalledWith({ provider: '', model: '' }));
    await user.type(screen.getByPlaceholderText('zhipu'), 'zhipu');
    await user.type(screen.getByPlaceholderText('glm-4-plus'), ' glm-4-plus ');
    await user.click(screen.getByRole('button', { name: '应用' }));
    await waitFor(() =>
      expect(listPrices).toHaveBeenCalledWith({ provider: 'zhipu', model: 'glm-4-plus' }),
    );
  });

  it('删除带确认：确认后才调用 DELETE', async () => {
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole('button', { name: '删除 zhipu / glm-4-plus 的价目' }));
    const dialog = await screen.findByRole('dialog', { name: '删除价目？' });
    expect(deletePrice).not.toHaveBeenCalled();
    await user.click(within(dialog).getByRole('button', { name: '确认删除' }));
    await waitFor(() => expect(deletePrice).toHaveBeenCalledWith(1));
  });

  it('非 admin：显示需要管理员权限，不发请求', async () => {
    vi.mocked(usePermissions).mockReturnValue({ isAdmin: false, canMutate: false, isViewer: true, role: 'viewer' } as never);
    renderPage();
    await screen.findByText('需要管理员权限');
    expect(listPrices).not.toHaveBeenCalled();
  });
});

describe('PriceTables（4.1）新建表单', () => {
  it('留空 = 不计价（null），不是 0；effective_to 留空传 null', async () => {
    const user = userEvent.setup();
    renderPage();
    const dialog = await openCreate(user);
    await user.type(within(dialog).getByLabelText(/供应商（provider）/), 'zhipu');
    await user.type(within(dialog).getByLabelText(/模型（model）/), 'glm-4-plus');
    await user.type(within(dialog).getByLabelText(/^输入（每百万 token）/), '0.7');
    await user.type(within(dialog).getByLabelText(/^输出（每百万 token）/), '2');
    await user.type(within(dialog).getByLabelText(/^缓存读（每百万 token）/), '0');
    // 缓存写留空；折扣留空；effective_to 留空
    await user.type(within(dialog).getByLabelText(/生效起始/), '2026-12-01T00:00');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));

    await waitFor(() => expect(createPrice).toHaveBeenCalledTimes(1));
    expect(vi.mocked(createPrice).mock.calls[0][0]).toEqual({
      provider_id: 'zhipu',
      model: 'glm-4-plus',
      currency: 'USD',
      input_price: 0.7,
      output_price: 2,
      cache_read_price: 0, // 显式 0 = 免费
      cache_write_price: null, // 留空 = 不计价
      discount_multiplier: null,
      window_days: null,
      window_start_hour: null,
      window_end_hour: null,
      effective_from: '2026-12-01T00:00:00Z',
      effective_to: null, // 留空 = 至今
      enabled: true,
    });
  });

  it('折扣倍率 + 时间窗进 payload；倍率留空时时间窗不提交', async () => {
    const user = userEvent.setup();
    renderPage();
    const dialog = await openCreate(user);
    await user.type(within(dialog).getByLabelText(/供应商（provider）/), 'zhipu');
    await user.type(within(dialog).getByLabelText(/模型（model）/), 'glm-4-plus');
    await user.type(within(dialog).getByLabelText(/生效起始/), '2026-12-01T00:00');
    await user.type(within(dialog).getByLabelText(/折扣倍率/), '0.5');
    await user.click(within(dialog).getByLabelText('仅在指定时间段生效'));
    await user.click(within(dialog).getByLabelText('周六'));
    await user.click(within(dialog).getByLabelText('周日'));
    const endHour = within(dialog).getByLabelText('结束小时');
    await user.clear(endHour);
    await user.type(endHour, '8');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));

    await waitFor(() => expect(createPrice).toHaveBeenCalledTimes(1));
    const body = vi.mocked(createPrice).mock.calls[0][0];
    expect(body.discount_multiplier).toBe(0.5);
    // 星期数组 → 位掩码（bit0=周日 + bit6=周六），时间窗扁平提交
    expect(body.window_days).toBe((1 << 0) | (1 << 6));
    expect(body.window_start_hour).toBe(0);
    expect(body.window_end_hour).toBe(8);
  });

  it('区间重叠错误展示在表单上，弹窗不关闭', async () => {
    const user = userEvent.setup();
    vi.mocked(createPrice).mockRejectedValue(
      new ApiError('生效区间与已有价目重叠：id=1', 409, 'price_overlap', null),
    );
    renderPage();
    const dialog = await openCreate(user);
    await user.type(within(dialog).getByLabelText(/供应商（provider）/), 'zhipu');
    await user.type(within(dialog).getByLabelText(/模型（model）/), 'glm-4-plus');
    await user.type(within(dialog).getByLabelText(/生效起始/), '2026-12-01T00:00');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));

    const alert = await screen.findByTestId('price-overlap-error');
    expect(alert).toHaveTextContent('生效区间与已有价目重叠');
    expect(alert).toHaveTextContent('生效区间与已有价目重叠：id=1'); // 后端明细
    expect(screen.getByRole('dialog', { name: '新建价目' })).toBeInTheDocument();
    expect(screen.queryByRole('status')).toBeNull(); // 不只弹泛化 toast
  });

  it('其它失败展示后端消息；必填缺失不提交', async () => {
    const user = userEvent.setup();
    renderPage();
    const dialog = await openCreate(user);
    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    const err = await screen.findByTestId('price-form-error');
    expect(err).toHaveTextContent('请填写供应商');
    expect(err).toHaveTextContent('请填写模型');
    expect(err).toHaveTextContent('请填写生效起始时间');
    expect(createPrice).not.toHaveBeenCalled();

    vi.mocked(createPrice).mockRejectedValue(new ApiError('boom', 500));
    await user.type(within(dialog).getByLabelText(/供应商（provider）/), 'zhipu');
    await user.type(within(dialog).getByLabelText(/模型（model）/), 'm');
    await user.type(within(dialog).getByLabelText(/生效起始/), '2026-12-01T00:00');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    await waitFor(() => expect(screen.getByTestId('price-form-error')).toHaveTextContent('boom'));
    expect(screen.queryByTestId('price-overlap-error')).toBeNull();
  });

  it('非法单价（负数 / 非数字）不提交', async () => {
    const user = userEvent.setup();
    renderPage();
    const dialog = await openCreate(user);
    await user.type(within(dialog).getByLabelText(/供应商（provider）/), 'zhipu');
    await user.type(within(dialog).getByLabelText(/模型（model）/), 'm');
    await user.type(within(dialog).getByLabelText(/生效起始/), '2026-12-01T00:00');
    await user.type(within(dialog).getByLabelText(/^输入（每百万 token）/), 'abc');
    await user.click(within(dialog).getByRole('button', { name: '保存' }));
    expect(await screen.findByTestId('price-form-error')).toHaveTextContent('输入必须是大于等于 0 的数字');
    expect(createPrice).not.toHaveBeenCalled();
  });
});

describe('PriceTables（4.1）编辑', () => {
  it('点编辑回填表单；null 单价为空输入；保存走 PUT 且保持 null', async () => {
    const user = userEvent.setup();
    renderPage();
    await user.click(await screen.findByRole('button', { name: '编辑 zhipu / glm-4-plus 的价目' }));
    const dialog = await screen.findByRole('dialog', { name: '编辑价目' });
    expect(within(dialog).getByLabelText(/供应商（provider）/)).toHaveValue('zhipu');
    expect(within(dialog).getByLabelText(/^输入（每百万 token）/)).toHaveValue('0.7');
    expect(within(dialog).getByLabelText(/^缓存读（每百万 token）/)).toHaveValue('0');
    expect(within(dialog).getByLabelText(/^缓存写（每百万 token）/)).toHaveValue(''); // null → 空
    expect(within(dialog).getByLabelText(/生效结束/)).toHaveValue(''); // 至今 → 空
    expect(within(dialog).getByLabelText(/折扣倍率/)).toHaveValue('0.5');

    await user.clear(within(dialog).getByLabelText(/^输出（每百万 token）/)); // 2 → 不计价
    await user.click(within(dialog).getByRole('button', { name: '保存' }));

    await waitFor(() => expect(updatePrice).toHaveBeenCalledWith(1, expect.anything()));
    const body = vi.mocked(updatePrice).mock.calls[0][1];
    expect(body.output_price).toBeNull();
    expect(body.cache_read_price).toBe(0);
    expect(body.cache_write_price).toBeNull();
    expect(body.effective_to).toBeNull();
    // 星期数组 → 位掩码（bit0=周日 + bit6=周六），时间窗扁平提交
    expect(body.window_days).toBe((1 << 0) | (1 << 6));
    expect(body.window_start_hour).toBe(0);
    expect(body.window_end_hour).toBe(8);
    expect(createPrice).not.toHaveBeenCalled();
  });
});

describe('isPriceOverlapError（priceTables DTO）', () => {
  it.each([
    new ApiError('conflict', 409),
    new ApiError('range overlaps price 3', 400, 'price_overlap'),
    new ApiError('生效区间与已有价目重叠', 422),
  ])('识别为重叠错误：%s', (e) => {
    expect(isPriceOverlapError(e)).toBe(true);
  });
  it.each([new ApiError('boom', 500), new ApiError('bad request', 400, 'invalid-argument'), new Error('x')])(
    '不误判：%s',
    (e) => {
      expect(isPriceOverlapError(e)).toBe(false);
    },
  );
});
