import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Item, ServerConfig } from '../api/types';
import { __resetI18n } from '../i18n';
import { __resetTransfers, getTransfers, subscribeTransfers } from '../state/transfers';
import { downloadSelection } from './downloads';

const file = (id: string, name: string): Item => ({
  id,
  name,
  drive_id: 'd',
  owner_id: 'u',
  created_at: '',
  modified_at: '',
  size: 1,
  type: 'file',
  category: 'Text',
  etag: '"e"',
  is_shared: false,
  is_favorite: false
});
const folder = (id: string, name: string): Item => ({ ...file(id, name), type: 'folder', category: 'Folder', size: 0 });

const config: Pick<ServerConfig, 'features'> = { features: { web_transfers: 'resumable-v1' } };

let anchorClick: ReturnType<typeof vi.spyOn>;
const bodies: unknown[] = [];
let polls = 0;

const fetchMock = vi.fn(async (_input: RequestInfo | URL, init: RequestInit = {}) => {
  if (init.method === 'POST') {
    bodies.push(JSON.parse(String(init.body)));
    return new Response(JSON.stringify({ id: 'a1', state: 'queued', expires_at: '2099-01-01T00:00:00Z' }), { status: 202 });
  }
  polls += 1;
  return new Response(JSON.stringify({ id: 'a1', state: polls >= 2 ? 'ready' : 'preparing', expires_at: '2099-01-01T00:00:00Z' }), { status: 200, headers: { 'Retry-After': '0' } });
});

describe('downloadSelection', () => {
  beforeEach(() => {
    __resetI18n('zh');
    __resetTransfers();
    bodies.length = 0;
    polls = 0;
    vi.stubGlobal('fetch', fetchMock);
    anchorClick = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('fires a native anchor on the original bytes for exactly one file and records it as done', async () => {
    const outcome = await downloadSelection([file('f1', 'alpha.txt')], { config, folderId: 'root', driveId: 'drive-9' });
    expect(outcome.kind).toBe('file');
    const link = anchorClick.mock.instances[0] as HTMLAnchorElement;
    expect(link.getAttribute('href')).toBe('/api/files/f1?original=true');
    expect(link.getAttribute('download')).toBe('alpha.txt');
    expect(bodies).toEqual([]);
    expect(getTransfers().downloads).toHaveLength(1);
    expect(getTransfers().downloads[0]).toMatchObject({
      kind: 'file',
      name: 'alpha.txt',
      status: 'done',
      size: 1,
      fileId: 'f1',
      downloadUrl: '/api/files/f1?original=true',
      folderId: 'root',
      driveId: 'drive-9'
    });
    expect(getTransfers().downloads[0]!.completedAt).not.toBeNull();
  });

  it('queues a server archive for several items or any folder, polls until ready, and tracks the job preparing → ready → done', async () => {
    // Regression pin: the ZIP job must be visible in the transfer center from the moment it is queued, not only once the download fires.
    const statuses: string[] = [];
    subscribeTransfers(() => {
      const status = getTransfers().downloads[0]?.status;
      if (status && statuses.at(-1) !== status) statuses.push(status);
    });

    await downloadSelection([file('f1', 'a.txt'), file('f2', 'b.txt')], { config, folderId: 'root' });
    expect(bodies).toEqual([{ file_ids: ['f1', 'f2'], folder_ids: [] }]);
    expect(polls).toBeGreaterThanOrEqual(2);
    expect((anchorClick.mock.instances[0] as HTMLAnchorElement).getAttribute('href')).toBe('/api/web/archives/a1/content');
    expect(statuses).toEqual(['preparing', 'ready', 'done']);
    expect(getTransfers().downloads).toHaveLength(1);
    expect(getTransfers().downloads[0]).toMatchObject({
      kind: 'archive',
      name: '2 个项目.zip',
      status: 'done',
      archiveId: 'a1',
      downloadUrl: '/api/web/archives/a1/content',
      folderId: 'root'
    });

    anchorClick.mockClear();
    polls = 0;
    await downloadSelection([folder('d1', 'dir')], { config });
    expect(bodies.at(-1)).toEqual({ file_ids: [], folder_ids: ['d1'] });
    expect(anchorClick).toHaveBeenCalledTimes(1);
    expect(getTransfers().downloads[0]).toMatchObject({ name: 'dir.zip', status: 'done', folderId: null });
  });

  it('records a failed archive as an error and drops an aborted job instead of parking it', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (_input: RequestInfo | URL, init: RequestInit = {}) =>
        init.method === 'POST'
          ? new Response(JSON.stringify({ id: 'a1', state: 'queued', expires_at: '2099-01-01T00:00:00Z' }), { status: 202 })
          : new Response(JSON.stringify({ id: 'a1', state: 'failed', expires_at: '2099-01-01T00:00:00Z', error_type: 'archive_failed' }), { status: 200 })
      )
    );
    const pair = [file('f1', 'a.txt'), file('f2', 'b.txt')];
    await expect(downloadSelection(pair, { config })).rejects.toThrow('Archive failed');
    expect(getTransfers().downloads).toHaveLength(1);
    expect(getTransfers().downloads[0]).toMatchObject({ kind: 'archive', status: 'error', error: 'Archive failed', archiveId: 'a1', downloadUrl: null });
    expect(anchorClick).not.toHaveBeenCalled();

    const controller = new AbortController();
    controller.abort();
    await expect(downloadSelection(pair, { config, signal: controller.signal })).rejects.toThrow();
    expect(getTransfers().downloads).toHaveLength(1);
    expect(getTransfers().downloads[0]!.status).toBe('error');
  });
});
