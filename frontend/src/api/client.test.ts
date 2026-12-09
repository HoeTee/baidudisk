import { afterEach, describe, expect, it, vi } from 'vitest';
import { ApiError, apiDelete, apiGet, apiPost, buildHeaders, parseError, request, setUnauthorizedHandler, withQuery } from './client';

function mockFetch(response: Response) {
  const fn = vi.fn(async () => response);
  vi.stubGlobal('fetch', fn);
  return fn;
}

describe('withQuery', () => {
  it('drops null/undefined and keeps falsy values', () => {
    expect(withQuery('/a', { b: 1, c: undefined, d: null, e: false, f: '', g: 'x y' })).toBe('/a?b=1&e=false&f=&g=x+y');
    expect(withQuery('/a')).toBe('/a');
  });
});

describe('buildHeaders (CSRF + content type)', () => {
  afterEach(() => {
    document.cookie = 'oxicloud_csrf=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/';
  });

  it('attaches X-CSRF-Token from the oxicloud_csrf cookie on mutating methods only', () => {
    document.cookie = 'oxicloud_csrf=abc123; path=/';
    for (const method of ['POST', 'PUT', 'PATCH', 'DELETE']) {
      expect(buildHeaders(method, null).get('X-CSRF-Token')).toBe('abc123');
    }
    expect(buildHeaders('GET', null).has('X-CSRF-Token')).toBe(false);
    expect(buildHeaders('HEAD', null).has('X-CSRF-Token')).toBe(false);
  });

  it('sets application/json for object/string bodies and leaves an explicit Content-Type alone', () => {
    expect(buildHeaders('POST', '{"a":1}').get('Content-Type')).toBe('application/json');
    expect(buildHeaders('PUT', new Blob([new Uint8Array([1])]), { 'Content-Type': 'application/octet-stream' }).get('Content-Type')).toBe(
      'application/octet-stream'
    );
    expect(buildHeaders('POST', new FormData()).has('Content-Type')).toBe(false);
    expect(buildHeaders('POST', null).has('Content-Type')).toBe(false);
  });
});

describe('request', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    document.cookie = 'oxicloud_csrf=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/';
  });

  it('always sends credentials: include and prefixes /api', async () => {
    document.cookie = 'oxicloud_csrf=tok; path=/';
    const fn = mockFetch(new Response(JSON.stringify({ ok: true }), { status: 200 }));
    const { data } = await request<{ ok: boolean }>('/drives', { method: 'POST', body: { a: 1 } });
    expect(data).toEqual({ ok: true });
    const [url, init] = fn.mock.calls[0]! as unknown as [string, RequestInit];
    expect(url).toBe('/api/drives');
    expect(init.credentials).toBe('include');
    expect((init.headers as Headers).get('X-CSRF-Token')).toBe('tok');
    expect(init.body).toBe('{"a":1}');
  });

  it('returns undefined for 204 and parses JSON otherwise', async () => {
    mockFetch(new Response(null, { status: 204 }));
    expect((await request<void>('/x', { method: 'DELETE' })).data).toBeUndefined();
    mockFetch(new Response('', { status: 200 }));
    expect((await request<void>('/x')).data).toBeUndefined();
  });

  it('throws ApiError(status, errorType, message) for the Go envelope', async () => {
    mockFetch(new Response(JSON.stringify({ error_type: 'invalid_credentials', message: 'Invalid username or password' }), { status: 401 }));
    const error = await apiPost('/auth/login', {}).catch((e: unknown) => e);
    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({ status: 401, errorType: 'invalid_credentials', message: 'Invalid username or password', path: '/auth/login' });
  });

  it('keeps extra envelope fields on details (share password gate)', async () => {
    mockFetch(new Response(JSON.stringify({ error: 'Password required', requiresPassword: true }), { status: 401 }));
    const error = (await apiGet('/s/token').catch((e: unknown) => e)) as ApiError;
    expect(error.errorType).toBe('Password required');
    expect(error.details).toEqual({ error: 'Password required', requiresPassword: true });
  });

  it('derives an error type from status when the body is not the envelope', async () => {
    expect(await parseError(new Response('nope', { status: 404 }), '/x')).toMatchObject({ status: 404, errorType: 'not_found', message: 'nope' });
    expect(await parseError(new Response('', { status: 403 }), '/x')).toMatchObject({ status: 403, errorType: 'forbidden' });
    expect(await parseError(new Response('', { status: 502 }), '/x')).toMatchObject({ status: 502, errorType: 'request_failed' });
  });

  it('notifies the session layer on a 401 outside auth routes', async () => {
    mockFetch(new Response(JSON.stringify({ error_type: 'unauthenticated', message: 'Sign in' }), { status: 401 }));
    const handler = vi.fn();
    setUnauthorizedHandler(handler);
    try {
      await expect(apiGet('/drives')).rejects.toBeInstanceOf(ApiError);
      expect(handler).toHaveBeenCalledTimes(1);
      await expect(apiPost('/auth/login', {})).rejects.toBeInstanceOf(ApiError);
      await expect(apiDelete('/s/tok')).rejects.toBeInstanceOf(ApiError);
      expect(handler).toHaveBeenCalledTimes(1);
    } finally {
      setUnauthorizedHandler(undefined);
    }
  });
});
