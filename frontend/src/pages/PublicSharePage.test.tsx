import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Drive, Item, ShareLink } from '../api/types';
import { __resetI18n } from '../i18n';
import { __resetDrives } from '../state/drives';
import { __resetSession } from '../state/session';
import { FakeRequest, FakeXHR, readInitBody, type RecordedCall } from '../test/httpStubs';
import { PublicSharePage } from './PublicSharePage';

const calls: RecordedCall[] = [];
let unlocked = false;
let signedIn = false;
let saveStatus = 201;
let respond: (call: RecordedCall) => Response | undefined;

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

const link = (partial: Partial<ShareLink> & Pick<ShareLink, 'id' | 'item_id' | 'item_type' | 'item_name'>): ShareLink => ({
  has_password: false,
  created_at: '2026-12-01T00:00:00Z',
  access_count: 0,
  max_downloads: null,
  download_count: 0,
  preview_only: false,
  mode: 'download',
  ...partial
});

const boxLink = link({ id: 'link-box', item_id: 'folder-box', item_type: 'folder', item_name: '收集箱', mode: 'upload_only', has_password: true });
const fileLink = link({ id: 'link-file', item_id: 'f1', item_type: 'file', item_name: '图片.png' });
const folderLink = link({ id: 'link-folder', item_id: 'folder-1', item_type: 'folder', item_name: '项目资料' });
const previewLink = link({ id: 'link-preview', item_id: 'p1', item_type: 'file', item_name: '预览.pdf', preview_only: true });

const fileItem = (id: string, name: string): Item => ({
  id,
  name,
  drive_id: 'd1',
  owner_id: 'u1',
  created_at: '',
  modified_at: '',
  folder_id: 'folder-1',
  size: 3,
  type: 'file',
  category: 'Unknown',
  etag: '"e"',
  is_shared: false,
  is_favorite: false
});

const folderItem = (id: string, name: string, parent = ''): Item => ({ ...fileItem(id, name), folder_id: parent, type: 'folder', category: 'Folder', size: 0 });

const drive: Drive = {
  id: 'd1',
  kind: 'personal',
  name: 'Personal',
  root_folder_id: 'root-1',
  default_for_user: 'u1',
  used_bytes: 0,
  quota_bytes: null,
  policies: {},
  caller_role: 'owner',
  created_at: '',
  updated_at: ''
};

const saveResult = { target_folder_id: 'root-1', target_drive_id: 'd1', saved_count: 1, items: [{ id: 'copy-1', name: '图片.png', type: 'file' }] };

const fetchMock = vi.fn(async (input: RequestInfo | URL, init: RequestInit = {}) => {
  const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://oxi.local');
  const call: RecordedCall = { method: init.method ?? 'GET', path: url.pathname + url.search, body: await readInitBody(init), headers: Object.fromEntries(new Headers(init.headers).entries()) };
  calls.push(call);
  const custom = respond?.(call);
  if (custom) return custom;
  const path = url.pathname;
  if (call.method === 'GET') {
    if (path === '/api/s/tok1') return unlocked ? json(boxLink) : json({ error: 'Password required', requiresPassword: true }, 401);
    if (path === '/api/s/file1') return json(fileLink);
    if (path === '/api/s/folder1') return json(folderLink);
    if (path === '/api/s/preview1') return json(previewLink);
    if (path === '/api/config') return json({ initialized: true });
    if (path === '/api/auth/me') return signedIn ? json({ id: 'u1', username: 'alice', email: 'alice@example.com', role: 'user', is_external: false }) : json({ error_type: 'unauthenticated' }, 401);
    if (path === '/api/drives') return json([drive]);
    if (path === '/api/folders') return json([folderItem('root-1', 'Personal')]);
    if (path === '/api/folders/root-1/resources') return json({ items: [folderItem('sub-1', 'Documents', 'root-1')], next_cursor: null });
    if (path === '/api/folders/folder-1/resources') return json({ items: [{ resource_type: 'file', resource: fileItem('a', '说明.txt') }], next_cursor: null });
    return json({ error_type: 'not_found' }, 404);
  }
  if (call.method === 'POST') {
    if (path === '/api/auth/refresh') return json({ error_type: 'unauthenticated' }, 401);
    if (path === '/api/s/tok1/verify') {
      const password = (call.body as { password: string }).password;
      if (password !== 'secret') return json({ error: 'Password required', requiresPassword: true }, 401);
      unlocked = true;
      return json(boxLink);
    }
    if (path === '/api/s/tok1/uploads') {
      const body = call.body as { name: string; size_bytes: number };
      const id = `up-${calls.length}`;
      return json({ id, state: 'uploading', part_size: 4194304, size_bytes: body.size_bytes, sha256: '', expires_at: '', parts: [], missing_ranges: body.size_bytes ? [{ first: 0, last: 0 }] : [], confirmed_bytes: 0 }, 201);
    }
    if (path.endsWith('/complete')) {
      const name = nameFor(call.path);
      return json({ file: fileItem('new', name === '原件.txt' ? '原件 (2).txt' : name), version_id: 'v1', size_bytes: 1, sha256: '' });
    }
    if (path === '/api/s/file1/save') return saveStatus === 201 ? json(saveResult, 201) : json({ error_type: 'quota_exceeded', message: 'Saving would exceed the storage quota' }, saveStatus);
    if (path === '/api/s/file1/downloads') return json({ id: 'intent-1', url: '/api/files/f1?share=link-file&intent=intent-1', expires_at: '' });
    if (path === '/api/web/archives') return json({ id: 'arch-1', state: 'ready', expires_at: '2099-01-01T00:00:00Z' });
    return json({ error_type: 'not_found' }, 404);
  }
  if (call.method === 'PUT') return json({ index: 0, size_bytes: (call.body as { bytes: number }).bytes, sha256: call.headers['x-part-sha256'] ?? '' });
  return json({ error_type: 'not_found' }, 404);
});

const declared = new Map<string, string>();
function nameFor(uploadPath: string): string {
  const id = uploadPath.split('/').at(-2) ?? '';
  return declared.get(id) ?? 'notes.txt';
}

let anchorClick: ReturnType<typeof vi.spyOn>;

function LocationProbe() {
  const location = useLocation();
  return <output data-testid="location-probe">{location.pathname + location.search}</output>;
}

async function visit(token: string) {
  render(
    <MemoryRouter initialEntries={[`/s/${token}`]}>
      <LocationProbe />
      <Routes>
        <Route path="/s/:token" element={<PublicSharePage />} />
        <Route path="/login" element={<div>login page</div>} />
      </Routes>
    </MemoryRouter>
  );
}

describe('PublicSharePage', () => {
  beforeEach(() => {
    __resetI18n('zh');
    __resetSession();
    __resetDrives();
    unlocked = false;
    signedIn = false;
    saveStatus = 201;
    calls.length = 0;
    declared.clear();
    respond = () => undefined;
    vi.stubGlobal('fetch', fetchMock);
    vi.stubGlobal('Request', FakeRequest);
    vi.stubGlobal('XMLHttpRequest', FakeXHR);
    anchorClick = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    document.cookie = 'oxicloud_csrf=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/';
  });

  it('unlocks a password-protected collection box and uploads every file, surfacing auto-renamed receipts', async () => {
    respond = (call) => {
      if (call.path === '/api/s/tok1/uploads') declared.set(`up-${calls.length}`, (call.body as { name: string }).name);
      return undefined;
    };
    await visit('tok1');
    const password = await screen.findByTestId('public-password-input');
    fireEvent.change(password, { target: { value: 'wrong' } });
    fireEvent.click(screen.getByTestId('public-unlock-btn'));
    expect(await screen.findByTestId('public-error')).toHaveTextContent('提取码不正确');

    fireEvent.change(screen.getByTestId('public-password-input'), { target: { value: 'secret' } });
    fireEvent.click(screen.getByTestId('public-unlock-btn'));
    const box = await screen.findByTestId('public-collection-box');
    expect(box).toBeInTheDocument();
    expect(screen.getByTestId('public-box-dropzone')).toBeInTheDocument();
    expect(calls.some((call) => call.path.startsWith('/api/folders/'))).toBe(false);

    const files = [new File(['dropped'], '原件.txt'), new File([], 'notes.txt')];
    fireEvent.change(screen.getByTestId('public-box-file-input'), { target: { files } });
    await waitFor(() => expect(screen.getAllByTestId('public-box-receipt')).toHaveLength(2));
    const receipts = screen.getAllByTestId('public-box-receipt');
    expect(receipts.map((node) => node.textContent)).toEqual(['已接收：原件 (2).txt', '已接收：notes.txt']);
    const declarations = calls.filter((call) => call.path === '/api/s/tok1/uploads').map((call) => call.body);
    expect(declarations).toEqual([
      { name: '原件.txt', size_bytes: 7, sha256: expect.stringMatching(/^[0-9a-f]{64}$/) },
      { name: 'notes.txt', size_bytes: 0, sha256: 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855' }
    ]);
    expect(calls.filter((call) => call.method === 'PUT' && call.path.includes('?share=link-box'))).toHaveLength(1);
    expect(calls.filter((call) => call.path.endsWith('/complete?share=link-box'))).toHaveLength(2);
    expect(within(screen.getByTestId('public-box-list')).getAllByTestId('public-box-item')).toHaveLength(2);
  });

  it('offers a native download for a single-file share', async () => {
    await visit('file1');
    expect(await screen.findByTestId('public-item-name')).toHaveTextContent('图片.png');
    fireEvent.click(screen.getByTestId('public-download-btn'));
    await waitFor(() => expect(anchorClick).toHaveBeenCalled());
    expect(calls.find((call) => call.path === '/api/s/file1/downloads')?.body).toMatchObject({ file_id: 'f1' });
    expect((anchorClick.mock.instances[0] as HTMLAnchorElement).getAttribute('href')).toContain('/api/files/f1?share=link-file');
  });

  it('browses a shared folder and downloads a ZIP with the share selection on every archive request', async () => {
    await visit('folder1');
    expect(await screen.findByTestId('说明.txt')).toBeInTheDocument();
    expect(calls.find((call) => call.path.startsWith('/api/folders/folder-1/resources'))?.path).toContain('share=link-folder');
    fireEvent.click(screen.getByTestId('public-zip-btn'));
    await waitFor(() => expect(anchorClick).toHaveBeenCalled());
    expect(calls.find((call) => call.path.startsWith('/api/web/archives'))?.path).toBe('/api/web/archives?share=link-folder');
    expect((anchorClick.mock.instances[0] as HTMLAnchorElement).getAttribute('href')).toBe('/api/web/archives/arch-1/content?share=link-folder');
  });

  it('renders a friendly card for a missing link', async () => {
    respond = () => json({ error_type: 'not_found', message: 'gone' }, 404);
    await visit('nope');
    expect(await screen.findByText('链接不存在或已失效')).toBeInTheDocument();
  });

  // Regression pins for "save to my drive". The server needs a session and
  // this browser's share visit at once: an anonymous visitor is sent to sign
  // in and come back to the very share, a signed-in one picks a folder, and
  // the confirmation links straight into it.
  it('sends an anonymous visitor to sign in and come back to the share', async () => {
    await visit('file1');
    fireEvent.click(await screen.findByTestId('public-save-to-drive-btn'));
    await waitFor(() => expect(screen.getByTestId('location-probe')).toHaveTextContent('/login?next=%2Fs%2Ffile1'));
    expect(calls.some((call) => call.path === '/api/auth/me')).toBe(true);
    expect(calls.some((call) => call.path.endsWith('/save'))).toBe(false);
  });

  it('saves into the chosen folder and links straight to it', async () => {
    signedIn = true;
    document.cookie = 'oxicloud_csrf=fixture-csrf-token; path=/';
    await visit('file1');
    fireEvent.click(await screen.findByTestId('public-save-to-drive-btn'));
    const dialog = await screen.findByTestId('save-to-drive-dialog');
    expect(dialog).toHaveTextContent('「图片.png」将保存到所选位置');
    // The picker opens inside the personal drive and lists its subfolders.
    expect(await within(dialog).findByTestId('save-to-drive-folder-row')).toHaveTextContent('Documents');
    expect(calls.find((call) => call.path.startsWith('/api/folders/root-1/resources'))).toBeDefined();
    fireEvent.click(screen.getByTestId('save-to-drive-confirm'));
    const save = await waitFor(() => {
      const hit = calls.find((call) => call.path === '/api/s/file1/save');
      if (!hit) throw new Error('no save request');
      return hit;
    });
    expect(save.body).toEqual({ target_folder_id: 'root-1' });
    expect(save.headers['idempotency-key']).toMatch(/^[0-9a-f-]{36}$/);
    expect(save.headers['x-csrf-token']).toBe('fixture-csrf-token');
    const banner = await screen.findByTestId('public-save-banner');
    expect(banner).toHaveTextContent('已将「图片.png」保存到「Personal」');
    await waitFor(() => expect(screen.queryByTestId('save-to-drive-dialog')).toBeNull());
    expect(screen.getByTestId('public-save-goto-btn')).toHaveAttribute('href', '/files?drive=d1&folder=root-1');
  });

  it('keeps a refusal inline and replays the same key on retry', async () => {
    signedIn = true;
    saveStatus = 507;
    await visit('file1');
    fireEvent.click(await screen.findByTestId('public-save-to-drive-btn'));
    await screen.findByTestId('save-to-drive-dialog');
    fireEvent.click(await screen.findByTestId('save-to-drive-confirm'));
    await waitFor(() => expect(screen.getByTestId('save-to-drive-dialog')).toHaveTextContent('Saving would exceed the storage quota'));
    expect(screen.queryByTestId('public-save-banner')).toBeNull();
    saveStatus = 201;
    fireEvent.click(screen.getByTestId('save-to-drive-confirm'));
    await screen.findByTestId('public-save-banner');
    const keys = calls.filter((call) => call.path === '/api/s/file1/save').map((call) => call.headers['idempotency-key']);
    expect(keys).toHaveLength(2);
    expect(keys[0]).toMatch(/^[0-9a-f-]{36}$/);
    expect(keys[1]).toBe(keys[0]);
  });

  it('offers no save on a collection box or a preview-only link', async () => {
    unlocked = true;
    await visit('tok1');
    await screen.findByTestId('public-collection-box');
    expect(screen.queryByTestId('public-save-to-drive-btn')).toBeNull();
    cleanup();
    await visit('preview1');
    await screen.findByTestId('public-item-name');
    expect(screen.queryByTestId('public-save-to-drive-btn')).toBeNull();
  });
});
