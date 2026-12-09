import { afterEach, describe, expect, it, vi } from 'vitest';
import { getDrivePolicyDrift } from './drives';
import { listVersions } from './history';
import { listAdminUsers, searchDirectory } from './team';

/**
 * Live-shape pins. The Stage 2A client typed these endpoints from the old Rust
 * contract; the Go server answers with other envelopes and the admin pages
 * crashed on `undefined.length` / `undefined.slice` until the adapters below.
 */
const replies: Record<string, unknown> = {};

function stubApi() {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://oxi.local');
      const key = url.pathname + url.search;
      const body = replies[key] ?? replies[url.pathname];
      if (body === undefined) return new Response(JSON.stringify({ error_type: 'not_found' }), { status: 404 });
      return new Response(JSON.stringify(body), { status: 200 });
    })
  );
}

describe('Go envelope adapters', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('flattens admin users rows into AdminUser items', async () => {
    replies['/api/admin/users?limit=200'] = {
      limit: 200,
      offset: 0,
      total: 1,
      users: [{ user: { id: 'u1', username: 'lin', email: 'lin@example.test', role: 'owner', is_external: false }, active: true, has_password: true, storage_used_bytes: 118, storage_quota_bytes: 1099511627776 }]
    };
    stubApi();
    const { data } = await listAdminUsers({ limit: 200 });
    expect(data.items[0]).toMatchObject({ id: 'u1', username: 'lin', active: true, used_bytes: 118, quota_bytes: 1099511627776 });
    expect(data.total).toBe(1);
  });

  it('splits the current revision from the retained ones', async () => {
    replies['/api/files/f1/versions'] = { current: { version_id: 'v2', size_bytes: 2, mime_type: 'text/plain', created_at: '2026-12-08T00:00:00Z' }, retained: [{ version_id: 'v1', size_bytes: 1, mime_type: 'text/plain' }], next_cursor: null };
    stubApi();
    const { data } = await listVersions('f1');
    expect(data.items.map((version) => [version.id, version.file_id])).toEqual([
      ['v2', 'f1'],
      ['v1', 'f1']
    ]);
  });

  it('reads policy drift as a bare array and directory cards as picker users', async () => {
    replies['/api/admin/drive-policies/drift'] = [{ id: 'd1', name: 'Team', drift: ['read_only'] }];
    replies['/api/address-books/system/contacts'] = [{ id: 'u9', full_name: 'Mia', email: [{ email: 'mia@example.test', is_primary: true }] }];
    stubApi();
    expect((await getDrivePolicyDrift()).data).toEqual([{ id: 'd1', name: 'Team', drift: ['read_only'] }]);
    const { data } = await searchDirectory('mi');
    expect(data.items).toEqual([{ id: 'u9', username: 'Mia', email: 'mia@example.test' }]);
  });
});
