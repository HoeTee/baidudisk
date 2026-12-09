import { useCallback, useSyncExternalStore } from 'react';
import enJson from '../../public/locales/en.json';
import zhJson from '../../public/locales/zh.json';

export const SUPPORTED_LOCALES = ['zh', 'en'] as const;
export type Locale = (typeof SUPPORTED_LOCALES)[number];

export const LANGUAGES: ReadonlyArray<{ code: Locale; name: string }> = [
  { code: 'zh', name: '简体中文' },
  { code: 'en', name: 'English' }
];

export const DEFAULT_LOCALE: Locale = 'zh';
export const LOCALE_STORAGE_KEY = 'oxi-locale';

type Dictionary = Record<string, string>;
type Tree = { [key: string]: string | Tree };

function flatten(tree: Tree, prefix = ''): Dictionary {
  const out: Dictionary = {};
  for (const [key, value] of Object.entries(tree)) {
    const path = prefix ? `${prefix}.${key}` : key;
    if (typeof value === 'string') out[path] = value;
    else Object.assign(out, flatten(value, path));
  }
  return out;
}

export function isLocale(value: unknown): value is Locale {
  return typeof value === 'string' && (SUPPORTED_LOCALES as readonly string[]).includes(value);
}

/** Any `zh*` tag (zh-CN, zh-TW, zh-Hant…) → zh; any `en*` → en; otherwise the default. */
export function resolveBrowserLocale(langs: readonly string[]): Locale {
  for (const raw of langs) {
    if (typeof raw !== 'string' || !raw) continue;
    const tag = raw.toLowerCase().split('-')[0]?.trim();
    if (tag === 'zh') return 'zh';
    if (tag === 'en') return 'en';
  }
  return DEFAULT_LOCALE;
}

export function interpolate(template: string, params?: Record<string, string | number>): string {
  if (!params) return template;
  return template.replace(/\{\{\s*(\w+)\s*\}\}/g, (match, name: string) => {
    const value = params[name];
    return value === undefined || value === null ? match : String(value);
  });
}

const BUNDLED: Record<Locale, Dictionary> = {
  zh: flatten(zhJson as Tree),
  en: flatten(enJson as Tree)
};
const loaded: Record<Locale, Dictionary> = { zh: BUNDLED.zh, en: BUNDLED.en };

function readStored(): Locale | undefined {
  try {
    const stored = localStorage.getItem(LOCALE_STORAGE_KEY);
    return isLocale(stored) ? stored : undefined;
  } catch {
    return undefined;
  }
}

export function hasStoredLocale(): boolean {
  return readStored() !== undefined;
}

function browserLocales(): readonly string[] {
  if (typeof navigator === 'undefined') return [];
  return navigator.languages?.length ? navigator.languages : [navigator.language];
}

let current: Locale = readStored() ?? resolveBrowserLocale(browserLocales());
const listeners = new Set<() => void>();
const persistHooks = new Set<(locale: Locale) => void>();
const fetched = new Set<Locale>();

function emit() {
  for (const listener of listeners) listener();
}

function applyDocument(locale: Locale) {
  if (typeof document === 'undefined') return;
  document.documentElement.lang = locale;
  document.documentElement.dir = 'ltr';
}

function persist(locale: Locale) {
  try {
    localStorage.setItem(LOCALE_STORAGE_KEY, locale);
  } catch {
    // Storage may be unavailable (private mode); the in-memory locale still applies.
  }
}

async function hydrate(locale: Locale) {
  // The served copy can be edited by operators without a rebuild; bundled strings
  // render instantly so this only ever adds or refines keys.
  try {
    const response = await fetch(`/locales/${locale}.json`, { cache: 'no-cache' });
    if (!response.ok) return;
    const tree = (await response.json()) as Tree;
    loaded[locale] = { ...BUNDLED[locale], ...flatten(tree) };
    fetched.add(locale);
    if (locale === current) emit();
  } catch {
    // Offline: bundled strings stay in effect.
  }
}

export function getLocale(): Locale {
  return current;
}

export function t(key: string, params?: Record<string, string | number>, fallback?: string): string {
  const template = loaded[current][key] ?? BUNDLED[current][key] ?? BUNDLED[DEFAULT_LOCALE][key] ?? fallback ?? key;
  return interpolate(template, params);
}

export function hasKey(key: string): boolean {
  return key in loaded[current] || key in BUNDLED[current];
}

export function messages(): Readonly<Dictionary> {
  return loaded[current];
}

/** Register a hook fired on every *explicit* locale change (used to sync the user profile). */
export function onLocalePersisted(hook: (locale: Locale) => void): () => void {
  persistHooks.add(hook);
  return () => persistHooks.delete(hook);
}

export function setLocale(locale: Locale): void {
  if (!isLocale(locale) || locale === current) return;
  current = locale;
  persist(locale);
  applyDocument(locale);
  emit();
  if (!fetched.has(locale)) void hydrate(locale);
  for (const hook of persistHooks) hook(locale);
}

export function toggleLocale(): Locale {
  setLocale(current === 'zh' ? 'en' : 'zh');
  return current;
}

export function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Call once at boot: align <html lang>, hydrate the served copy, keep storage-change tabs in sync. */
export function initI18n(): void {
  applyDocument(current);
  void hydrate(current);
  if (typeof window !== 'undefined') {
    window.addEventListener('storage', (event) => {
      if (event.key === LOCALE_STORAGE_KEY && isLocale(event.newValue) && event.newValue !== current) {
        current = event.newValue;
        applyDocument(current);
        emit();
      }
    });
  }
}

/** Force a reload of the served locale file (admin edited it at runtime). */
export async function reloadLocale(locale: Locale = current): Promise<void> {
  await hydrate(locale);
}

export function useLocale(): Locale {
  return useSyncExternalStore(subscribe, getLocale, getLocale);
}

/** Re-rendering `t` bound to the live locale. Keyed lookups stay stable across renders. */
export function useT() {
  useLocale();
  return useCallback((key: string, params?: Record<string, string | number>, fallback?: string) => t(key, params, fallback), []);
}

/** For tests and SSR: reset module state to the bundled strings. */
export function __resetI18n(locale: Locale = DEFAULT_LOCALE): void {
  current = locale;
  loaded.zh = BUNDLED.zh;
  loaded.en = BUNDLED.en;
  fetched.clear();
  listeners.clear();
  persistHooks.clear();
}
