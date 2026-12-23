import { en } from './locales/en';
import { zhHant, type MessageKey } from './locales/zh-Hant';

export type Locale = 'zh-Hant' | 'en';
export type { MessageKey };

export const SUPPORTED_LOCALES: readonly Locale[] = ['zh-Hant', 'en'];
const STORAGE_KEY = 'rtmp-relay-locale';

const MESSAGES: Record<Locale, Record<MessageKey, string>> = {
  'zh-Hant': zhHant,
  en
};

function isLocale(value: unknown): value is Locale {
  return value === 'zh-Hant' || value === 'en';
}

function detectInitialLocale(): Locale {
  if (typeof window !== 'undefined') {
    try {
      const stored = window.localStorage.getItem(STORAGE_KEY);
      if (isLocale(stored)) return stored;
    } catch {
      // Ignore storage access errors (private browsing, sandboxed iframes, etc.)
    }
  }
  if (typeof navigator !== 'undefined') {
    const primary =
      (Array.isArray(navigator.languages) && navigator.languages.length > 0
        ? navigator.languages[0]
        : navigator.language) ?? '';
    if (primary) {
      return /^zh(?:[-_]|$)/i.test(primary) ? 'zh-Hant' : 'en';
    }
  }
  return 'zh-Hant';
}

function applyHtmlLang(next: Locale): void {
  if (typeof document !== 'undefined' && document.documentElement) {
    document.documentElement.lang = next;
  }
}

const initialLocale = detectInitialLocale();
const state = $state<{ locale: Locale }>({ locale: initialLocale });
applyHtmlLang(initialLocale);

export const i18n = {
  get locale(): Locale {
    return state.locale;
  }
};

export function getLocale(): Locale {
  return state.locale;
}

export function getIntlLocale(): string {
  return state.locale === 'zh-Hant' ? 'zh-TW' : 'en-US';
}

export function setLocale(next: Locale): void {
  if (!isLocale(next)) return;
  if (state.locale !== next) {
    state.locale = next;
  }
  applyHtmlLang(next);
  if (typeof window !== 'undefined') {
    try {
      window.localStorage.setItem(STORAGE_KEY, next);
    } catch {
      // Ignore storage write errors
    }
  }
}

export function t(key: MessageKey, params?: Record<string, string | number>): string {
  const dict = MESSAGES[state.locale] ?? zhHant;
  const template = dict[key] ?? zhHant[key] ?? key;
  if (!params) return template;
  return template.replace(/\{([a-zA-Z0-9_]+)\}/g, (match, name: string) =>
    Object.prototype.hasOwnProperty.call(params, name) ? String(params[name]) : match
  );
}

export function tPlural(
  count: number,
  oneKey: MessageKey,
  otherKey: MessageKey,
  params: Record<string, string | number> = {}
): string {
  const key = count === 1 ? oneKey : otherKey;
  return t(key, { count, ...params });
}
