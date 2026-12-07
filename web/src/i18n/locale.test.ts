// locale.test.ts — 单元测试 i18n 模块（路径 A 阶段 2 任务 2.12）。
//
// 覆盖：tr / setLocale / getLocale / useI18n / autoDetect
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { renderHook, act } from '@testing-library/react';
import {
  tr,
  getLocale,
  setLocale,
  useI18n,
  type Locale,
  LOCALE_CHANGE_EVENT,
} from './locale';

describe('tr', () => {
  it('returns Chinese when locale is zh-CN', () => {
    setLocale('zh-CN');
    expect(tr('你好', 'Hello')).toBe('你好');
  });

  it('returns English when locale is en-US', () => {
    setLocale('en-US');
    expect(tr('你好', 'Hello')).toBe('Hello');
  });
});

describe('setLocale / getLocale', () => {
  it('persists to localStorage and is readable', () => {
    setLocale('en-US');
    expect(getLocale()).toBe('en-US');
    expect(localStorage.getItem('opskeeper-locale')).toBe('en-US');
  });

  it('falls back to zh-CN (not en-US) when storage empty + no zh language', () => {
    localStorage.clear();
    // 时区已不再是信号：非 zh 浏览器语言（含 UTC CI runner）也默认中文。
    Object.defineProperty(navigator, 'language', { value: '', configurable: true });
    expect(getLocale()).toBe('zh-CN');
    Object.defineProperty(navigator, 'language', { value: 'en-US', configurable: true });
    expect(getLocale()).toBe('zh-CN');
  });

  it('dispatches change event on switch', () => {
    setLocale('zh-CN');
    const handler = vi.fn();
    window.addEventListener(LOCALE_CHANGE_EVENT, handler);
    act(() => setLocale('en-US'));
    expect(handler).toHaveBeenCalledTimes(1);
    const ev = handler.mock.calls[0][0] as CustomEvent<Locale>;
    expect(ev.detail).toBe('en-US');
    window.removeEventListener(LOCALE_CHANGE_EVENT, handler);
  });

  it('reflects on documentElement.lang for accessibility', () => {
    setLocale('en-US');
    expect(document.documentElement.lang).toBe('en-US');
    setLocale('zh-CN');
    expect(document.documentElement.lang).toBe('zh-CN');
  });
});

describe('useI18n', () => {
  it('provides current locale and a translator that reacts to change', () => {
    setLocale('zh-CN');
    const { result } = renderHook(() => useI18n());
    expect(result.current.locale).toBe('zh-CN');
    expect(result.current.tr('保存', 'Save')).toBe('保存');

    act(() => result.current.setLocale('en-US'));
    expect(result.current.locale).toBe('en-US');
    expect(result.current.tr('保存', 'Save')).toBe('Save');
  });

  it('toggleLocale flips between zh-CN and en-US', () => {
    setLocale('zh-CN');
    const { result } = renderHook(() => useI18n());
    expect(result.current.locale).toBe('zh-CN');
    act(() => result.current.toggleLocale());
    expect(result.current.locale).toBe('en-US');
    act(() => result.current.toggleLocale());
    expect(result.current.locale).toBe('zh-CN');
  });
});

describe('autoDetect (browser language only — no timezone signal)', () => {
  const originalLang = navigator.language;

  afterEach(() => {
    Object.defineProperty(navigator, 'language', { value: originalLang, configurable: true });
  });

  it('returns zh-CN when browser language starts with zh', () => {
    localStorage.clear();
    Object.defineProperty(navigator, 'language', { value: 'zh-TW', configurable: true });
    expect(getLocale()).toBe('zh-CN');
  });

  it('returns zh-CN (not en-US) when browser language has no zh prefix', () => {
    localStorage.clear();
    // PR #162 CI 事故的钉子：UTC runner / en-US 浏览器也必须渲染中文默认。
    Object.defineProperty(navigator, 'language', { value: 'en-US', configurable: true });
    expect(getLocale()).toBe('zh-CN');
  });

  it('returns zh-CN when navigator.language is empty/undefined', () => {
    localStorage.clear();
    Object.defineProperty(navigator, 'language', { value: '', configurable: true });
    expect(getLocale()).toBe('zh-CN');
  });

  it('user-explicit choice wins over auto-detect', () => {
    setLocale('en-US');
    Object.defineProperty(navigator, 'language', { value: 'zh-CN', configurable: true });
    expect(getLocale()).toBe('en-US');
  });
});
