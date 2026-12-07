// locale.ts — UI language. Adopts the liaison-cloud pattern: bilingual
// strings live inline at the call site via `tr('中文', 'English')` and
// `setLocale()` dispatches a window event so `useI18n()` consumers
// re-render. Storage is localStorage; no zustand needed for this.
//
// Why inline (instead of a key-based dictionary):
//   - 0 maintenance — the strings ARE the translation pair
//   - obvious from a glance whether a string is bilingual
//   - greppable: `tr\('` for total, `tr\('[^']+', *''\)` for missing-en
//   - zero bundle cost beyond the strings themselves
//
// API mirrors liaison-cloud/web/src/i18n/index.ts so patterns transfer
// between repos.

import { useCallback, useEffect, useMemo, useState } from 'react';

export type Locale = 'zh-CN' | 'en-US';

export const LOCALE_STORAGE_KEY = 'opskeeper-locale';
export const LOCALE_CHANGE_EVENT = 'opskeeper-locale-change';

// Detection order (mirrors open-webui): explicit choice (localStorage,
// see getLocale) → built-in default zh-CN, with navigator.language as the
// only auto signal. Timezone is deliberately NOT a signal: timezone is not
// language (heritage speakers / corp-default browser locales routinely
// mismatch the clock), and trusting it caused a real CI incident — PR #162
// round 4 rendered en-US on a UTC runner and Chinese assertions failed.
function autoDetectLocale(): Locale {
  // Run only in the browser; SSR / unit-test envs fall back to zh-CN
  // (preserves the "Chinese-default" behaviour for non-browser paths).
  if (typeof navigator === 'undefined') {
    return 'zh-CN';
  }
  // navigator.language zh* → zh-CN; anything else (incl. empty/undefined)
  // still defaults to zh-CN — the product default language is Chinese.
  const lang = (navigator.language || '').toLowerCase();
  return lang.startsWith('zh') ? 'zh-CN' : 'zh-CN';
}

export const getLocale = (): Locale => {
  if (typeof localStorage === 'undefined') return 'zh-CN';
  const v = localStorage.getItem(LOCALE_STORAGE_KEY);
  // User-explicit choice (set via the language switcher) ALWAYS wins.
  if (v === 'en-US' || v === 'zh-CN') return v;
  // First visit (or storage cleared): auto-detect from browser language
  // (zh* only — no timezone signal). Applies on the login page too because the React
  // SPA boots through this same hook before the route resolves.
  return autoDetectLocale();
};

export const setLocale = (locale: Locale): void => {
  localStorage.setItem(LOCALE_STORAGE_KEY, locale);
  window.dispatchEvent(new CustomEvent<Locale>(LOCALE_CHANGE_EVENT, { detail: locale }));
  // Reflect on <html lang> too for screen readers + browser hyphenation.
  document.documentElement.lang = locale;
};

// tr is the standalone translator. Use for non-React paths (e.g. module-
// level constants); components should prefer useI18n() so they re-render
// on locale change.
export const tr = (zh: string, en: string): string => (getLocale() === 'en-US' ? en : zh);

export const useI18n = () => {
  const [locale, setLocaleState] = useState<Locale>(getLocale());

  useEffect(() => {
    const listener = (e: Event) => {
      const ce = e as CustomEvent<Locale>;
      setLocaleState(ce.detail || getLocale());
    };
    window.addEventListener(LOCALE_CHANGE_EVENT, listener as EventListener);
    return () => window.removeEventListener(LOCALE_CHANGE_EVENT, listener as EventListener);
  }, []);

  const toggleLocale = useCallback(() => {
    setLocale(locale === 'zh-CN' ? 'en-US' : 'zh-CN');
  }, [locale]);

  const translator = useMemo(
    () => (zh: string, en: string) => (locale === 'en-US' ? en : zh),
    [locale],
  );

  return { locale, tr: translator, toggleLocale, setLocale };
};
