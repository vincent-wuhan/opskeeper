import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import Agent from './Agent';
import { setLocale } from '@/i18n/locale';
import { server } from '@/test/msw-server';

// The Agent settings page carries two fail-safe gates, both backed by the
// generic system-settings store under category "agent":
//
//   - write_enabled — the assistant may use write/mutating tools
//   - ai_usage_ledger_enabled — model calls go into the usage ledger
//
// The two differ in when a change takes effect (per turn vs at next boot),
// and the page has to say so. The server treats an absent row as DISABLED,
// so a fresh install must render both switches OFF — not "unknown".

const settingsURL = '/api/v1/system-settings';

let writes: { key: string; value: string }[] = [];

function rows(pairs: Record<string, string>) {
  return Object.entries(pairs).map(([key, value]) => ({
    category: 'agent',
    key,
    value,
    sensitive: false,
    updated_at: '2026-12-24T00:00:00Z',
  }));
}

beforeEach(() => {
  setLocale('zh-CN');
  writes = [];
  server.use(
    http.get(settingsURL, () => HttpResponse.json({ items: rows({}), total: 0 })),
    http.put(`${settingsURL}/agent/:key`, async ({ request, params }) => {
      const body = (await request.json()) as { value: string };
      writes.push({ key: String(params.key), value: body.value });
      return HttpResponse.json({
        category: 'agent',
        key: String(params.key),
        value: body.value,
        sensitive: false,
        updated_at: '2026-12-24T00:00:00Z',
      });
    }),
  );
});

afterEach(() => {
  vi.clearAllMocks();
});

describe('SettingsAgent', () => {
  it('renders both switches OFF when no rows exist (fail-safe default)', async () => {
    render(<Agent />);
    const write = await screen.findByRole('switch', { name: /允许 Agent 执行写操作/ });
    const ledger = screen.getByRole('switch', { name: /记录 AI 用量账本/ });
    expect(write).toHaveAttribute('aria-checked', 'false');
    expect(ledger).toHaveAttribute('aria-checked', 'false');
  });

  it('reflects stored values for each gate independently', async () => {
    server.use(
      http.get(settingsURL, () =>
        HttpResponse.json({
          items: rows({ write_enabled: 'false', ai_usage_ledger_enabled: 'true' }),
          total: 2,
        }),
      ),
    );
    render(<Agent />);
    const ledger = await screen.findByRole('switch', { name: /记录 AI 用量账本/ });
    expect(ledger).toHaveAttribute('aria-checked', 'true');
    expect(
      screen.getByRole('switch', { name: /允许 Agent 执行写操作/ }),
    ).toHaveAttribute('aria-checked', 'false');
  });

  it('toggling the ledger switch writes ai_usage_ledger_enabled=true', async () => {
    render(<Agent />);
    const ledger = await screen.findByRole('switch', { name: /记录 AI 用量账本/ });
    await userEvent.click(ledger);

    await waitFor(() => expect(writes).toEqual([{ key: 'ai_usage_ledger_enabled', value: 'true' }]));
    expect(ledger).toHaveAttribute('aria-checked', 'true');
  });

  it('toggling write_enabled is still wired to its own key', async () => {
    render(<Agent />);
    const write = await screen.findByRole('switch', { name: /允许 Agent 执行写操作/ });
    await userEvent.click(write);

    await waitFor(() => expect(writes).toEqual([{ key: 'write_enabled', value: 'true' }]));
  });

  it('reverts the switch when the write fails', async () => {
    server.use(
      http.put(`${settingsURL}/agent/:key`, () =>
        HttpResponse.json({ error: 'nope' }, { status: 500 }),
      ),
    );
    render(<Agent />);
    const ledger = await screen.findByRole('switch', { name: /记录 AI 用量账本/ });
    await userEvent.click(ledger);

    await waitFor(() => expect(ledger).toHaveAttribute('aria-checked', 'false'));
    expect(await screen.findByText(/nope/)).toBeInTheDocument();
  });

  it('says the ledger switch takes effect after a restart, not immediately', async () => {
    render(<Agent />);
    await screen.findByRole('switch', { name: /记录 AI 用量账本/ });
    expect(screen.getByText(/重启 opskeeper 服务才生效/)).toBeInTheDocument();
  });
});
