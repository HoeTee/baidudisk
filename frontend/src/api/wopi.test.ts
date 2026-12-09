import { afterEach, describe, expect, it, vi } from 'vitest';
import { WopiDisabledError, getEditorUrl, hostPageUrl, supportedExtensions, wopiEnabled } from './wopi';

function stubFetch() {
  const fn = vi.fn(async () => new Response(JSON.stringify({ editor_url: 'https://office/x', access_token: 't', access_token_ttl: 1000 }), { status: 200 }));
  vi.stubGlobal('fetch', fn);
  return fn;
}

describe('WOPI gate', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('treats anything but an explicit true as off', () => {
    expect(wopiEnabled(undefined)).toBe(false);
    expect(wopiEnabled({ features: {} })).toBe(false);
    expect(wopiEnabled({ features: { wopi: false } })).toBe(false);
    expect(wopiEnabled({ features: { wopi: 'true' } })).toBe(false);
    expect(wopiEnabled({ features: { wopi: true } })).toBe(true);
  });

  it('NEVER fires /api/wopi/* when the feature is false', async () => {
    const fn = stubFetch();
    await expect(getEditorUrl({ features: { wopi: false } }, 'file-1')).rejects.toBeInstanceOf(WopiDisabledError);
    await expect(supportedExtensions({ features: {} })).rejects.toBeInstanceOf(WopiDisabledError);
    expect(() => hostPageUrl({ features: { wopi: false } }, 'file-1')).toThrow(WopiDisabledError);
    expect(fn).not.toHaveBeenCalled();
  });

  it('requests the editor URL only when enabled', async () => {
    const fn = stubFetch();
    const { data } = await getEditorUrl({ features: { wopi: true } }, 'file-1', 'view');
    expect(data.editor_url).toBe('https://office/x');
    expect(fn).toHaveBeenCalledTimes(1);
    const [url] = fn.mock.calls[0]! as unknown as [string];
    expect(url).toBe('/api/wopi/editor-url?file_id=file-1&action=view');
  });
});
