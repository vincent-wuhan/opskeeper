import '@testing-library/jest-dom';
import { afterAll, afterEach, beforeEach, beforeAll } from 'vitest';
import { server } from './msw-server';
import { LOCALE_STORAGE_KEY, setLocale } from '@/i18n/locale';

// Node 22+ 自带的实验性 webstorage 全局会盖掉 jsdom 的 localStorage——
// 没有 --localstorage-file 时它的 getItem 是 undefined，导致任何
// 走 useI18n()/getLocale() 的组件测试在 render 时抛
// "localStorage.getItem is not a function"。这里换成内存实现兜底。
if (typeof globalThis.localStorage?.getItem !== 'function') {
  const mem = new Map<string, string>();
  const stub: Storage = {
    get length() {
      return mem.size;
    },
    clear: () => mem.clear(),
    getItem: (k: string) => mem.get(k) ?? null,
    key: (i: number) => [...mem.keys()][i] ?? null,
    removeItem: (k: string) => void mem.delete(k),
    setItem: (k: string, v: string) => void mem.set(k, String(v)),
  };
  Object.defineProperty(globalThis, 'localStorage', { value: stub, configurable: true });
}

// 组件测试断言的文案按 tr() 的中文形态写死（"审计视图"/"会话聚合"…）。
// tr() 在 localStorage 为空时走 autoDetectLocale()——历史上按 runner 时区 +
// 浏览器语言猜 locale，CI（UTC、无 zh）曾渲染 en-US 导致中文断言挂
// （PR #162 第四轮事故）；时区信号已删除，现在浏览器语言无 zh 也默认
// zh-CN。仍把测试环境钉在 zh-CN（与断言一致）消灭环境分叉；单个测试要测
// 环境的 locale 钉在 zh-CN（与断言一致）消灭这层环境分叉；单个测试要测
// en-US 文案时自行 setLocale('en-US')。afterEach 恢复是因为被测组件可能
// 在交互中改写 locale（语言切换器路径）。
beforeAll(() => setLocale('zh-CN'));
afterEach(() => {
  localStorage.setItem(LOCALE_STORAGE_KEY, 'zh-CN');
});
// afterEach 不够：有的测试在 beforeEach 里 localStorage.clear()（清掉
// beforeAll 钉的键），随后 render 时 tr() 又走 auto-detect 回到 en-US。
// 用 after each + before each 双保险把键钉住——clear 无法再撕开窗口。
beforeEach(() => {
  localStorage.setItem(LOCALE_STORAGE_KEY, 'zh-CN');
});

// onUnhandledRequest:'error' so any test forgetting a handler fails
// loudly instead of silently hanging on a real fetch.
beforeAll(() => server.listen({ onUnhandledRequest: 'error' }));
afterEach(() => server.resetHandlers());
afterAll(() => server.close());
