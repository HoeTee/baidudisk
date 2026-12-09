import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  DEFAULT_LOCALE,
  LANGUAGES,
  LOCALE_STORAGE_KEY,
  SUPPORTED_LOCALES,
  __resetI18n,
  getLocale,
  hasKey,
  initI18n,
  interpolate,
  isLocale,
  onLocalePersisted,
  resolveBrowserLocale,
  setLocale,
  subscribe,
  t,
  toggleLocale
} from './index';

describe('resolveBrowserLocale', () => {
  it('maps every zh variant to zh', () => {
    for (const tag of ['zh', 'zh-CN', 'zh-TW', 'zh-HK', 'zh-Hant', 'zh-Hans-CN', 'zh-CN,en;q=0.9'.split(',')[0]!]) {
      expect(resolveBrowserLocale([tag])).toBe('zh');
    }
  });

  it('maps every en variant to en', () => {
    for (const tag of ['en', 'en-US', 'en-GB', 'en-AU']) {
      expect(resolveBrowserLocale([tag])).toBe('en');
    }
  });

  it('falls back to zh (the Baidu default) for unsupported or empty lists', () => {
    expect(resolveBrowserLocale([])).toBe('zh');
    expect(resolveBrowserLocale(['fr', 'de', 'ja'])).toBe('zh');
    expect(resolveBrowserLocale([''])).toBe('zh');
    expect(DEFAULT_LOCALE).toBe('zh');
  });

  it('picks the first supported language in preference order', () => {
    expect(resolveBrowserLocale(['fr-FR', 'en-US', 'zh-CN'])).toBe('en');
    expect(resolveBrowserLocale(['ja', 'zh-TW', 'en'])).toBe('zh');
  });

  it('exposes exactly two locales, zh first', () => {
    expect(SUPPORTED_LOCALES).toEqual(['zh', 'en']);
    expect(LANGUAGES).toEqual([
      { code: 'zh', name: '简体中文' },
      { code: 'en', name: 'English' }
    ]);
  });
});

describe('interpolate', () => {
  it('replaces {{name}} placeholders', () => {
    expect(interpolate('已用 {{used}} / 总容量 {{total}}', { used: '1 GB', total: '2 GB' })).toBe('已用 1 GB / 总容量 2 GB');
    expect(interpolate('{{count}} items', { count: 3 })).toBe('3 items');
  });

  it('tolerates whitespace inside braces and leaves unknown params untouched', () => {
    expect(interpolate('{{ a }}-{{b}}', { a: 1, c: 2 })).toBe('1-{{b}}');
  });

  it('returns the template unchanged without params', () => {
    expect(interpolate('plain')).toBe('plain');
  });
});

describe('t()', () => {
  beforeEach(() => {
    __resetI18n('zh');
    localStorage.clear();
    document.documentElement.lang = '';
  });

  it('resolves nested keys from the bundled zh dictionary', () => {
    expect(t('nav.netdisk')).toBe('网盘');
    expect(t('category.sharedWithMe')).toBe('收到的共享');
  });

  it('switches dictionary on setLocale and persists + sets <html lang dir=ltr>', () => {
    expect(t('nav.netdisk')).toBe('网盘');
    setLocale('en');
    expect(getLocale()).toBe('en');
    expect(t('nav.netdisk')).toBe('Files');
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('en');
    expect(document.documentElement.lang).toBe('en');
    expect(document.documentElement.dir).toBe('ltr');
  });

  it('notifies subscribers on locale change only', () => {
    let calls = 0;
    const unsubscribe = subscribe(() => {
      calls += 1;
    });
    setLocale('en');
    setLocale('en');
    setLocale('zh');
    expect(calls).toBe(2);
    unsubscribe();
    setLocale('en');
    expect(calls).toBe(2);
  });

  it('fires the persisted-locale hook for an explicit switch', () => {
    const seen: string[] = [];
    const off = onLocalePersisted((locale) => seen.push(locale));
    toggleLocale();
    toggleLocale();
    expect(seen).toEqual(['en', 'zh']);
    off();
  });

  it('interpolates params through t()', () => {
    expect(t('storage.used', { used: '10 MB', total: '1 TB' })).toBe('已用 10 MB / 总容量 1 TB');
  });

  it('falls back to zh, then the explicit fallback, then the key', () => {
    __resetI18n('en');
    expect(t('category.all')).toBe('All files');
    expect(t('does.not.exist', undefined, 'fallback text')).toBe('fallback text');
    expect(t('does.not.exist')).toBe('does.not.exist');
    expect(hasKey('nav.netdisk')).toBe(true);
    expect(hasKey('nav.nope')).toBe(false);
  });

  it('ignores invalid locales', () => {
    setLocale('fr' as never);
    expect(getLocale()).toBe('zh');
    expect(isLocale('en')).toBe(true);
    expect(isLocale('ja')).toBe(false);
  });
});

describe('initI18n', () => {
  beforeEach(() => {
    __resetI18n('zh');
    localStorage.clear();
    document.documentElement.lang = '';
  });

  it('aligns <html lang> with the persisted locale', () => {
    localStorage.setItem(LOCALE_STORAGE_KEY, 'en');
    __resetI18n(resolveBrowserLocale(['en-US']));
    initI18n();
    expect(document.documentElement.lang).toBe('en');
  });

  it('hydrates the served locale file over the bundled strings', async () => {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({ nav: { netdisk: '网盘（服务端）' } }), { status: 200 }));
    vi.stubGlobal('fetch', fetchMock);
    try {
      initI18n();
      await vi.waitFor(() => expect(t('nav.netdisk')).toBe('网盘（服务端）'));
      expect(fetchMock).toHaveBeenCalledWith('/locales/zh.json', expect.anything());
      expect(t('nav.admin')).toBe('管理');
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
