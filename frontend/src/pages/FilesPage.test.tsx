import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { Item, Me, ServerConfig } from '../api/types';
import { __resetI18n } from '../i18n';
import { __resetDrives } from '../state/drives';
import { __resetSession, bootstrap } from '../state/session';
import { __resetUploads } from '../state/uploads';
import { FakeRequest, FakeXHR, readInitBody, type RecordedCall } from '../test/httpStubs';
import { FilesPage } from './FilesPage';

const me: Me = { id: 'u1', username: 'alice', email: 'alice@example.com', role: 'owner', is_external: false };

const config: ServerConfig = {
  version: 'test',
  initialized: true,
  features: { web_transfers: 'resumable-v1', wopi: false },
  auth: {
    min_password_length: 8,
    opaque_mode: 'off',
    registration: { enabled: false },
    password: { enabled: true },
    magic_link: { enabled: false },
    oidc: { enabled: false, providers: [] }
  }
};

const ROOT = '11111111-1111-4111-8111-111111111111';

function item(partial: Pick<Item, 'id' | 'name'> & Partial<Item>): Item {
  const defaults: Item = {
    id: '',
    name: '',
    drive_id: 'd1',
    owner_id: 'u1',
    created_at: '2026-12-01T00:00:00Z',
    modified_at: '2026-12-01T00:00:00Z',
    parent_id: ROOT,
    folder_id: ROOT,
    size: 0,
    type: 'file',
    category: 'Text',
    etag: '"e1"',
    is_shared: false,
    is_favorite: false
  };
  return { ...defaults, ...partial };
}

let items: Item[] = [];

const calls: RecordedCall[] = [];
let respond: (call: RecordedCall) => Response | Promise<Response> | undefined;

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

const fetchMock = vi.fn(async (input: RequestInfo | URL, init: RequestInit = {}) => {
  const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://oxi.local');
  const call: RecordedCall = { method: init.method ?? 'GET', path: url.pathname + url.search, body: await readInitBody(init), headers: Object.fromEntries(new Headers(init.headers).entries()) };
  calls.push(call);
  const custom = respond(call);
  if (custom) return custom;
  return route(call);
});

function route(call: RecordedCall): Response {
  const path = call.path.split('?')[0]!;
  switch (call.method) {
    case 'GET':
      if (path === '/api/config') return json(config);
      if (path === '/api/auth/me') return json(me);
      if (path === '/api/drives') return json([{ id: 'd1', kind: 'personal', name: 'Personal', root_folder_id: ROOT, default_for_user: 'u1', used_bytes: 0, quota_bytes: null, policies: {}, caller_role: 'owner', created_at: '', updated_at: '' }]);
      // The Go container envelope nests every item under `resource`; the Stage 2A list read `.name` off the wrapper and rendered nothing.
      if (path === `/api/folders/${ROOT}/resources`) return json({ items: items.map((entry) => ({ resource_type: entry.type, resource: entry })), next_cursor: null });
      if (path === '/api/folders') return json([item({ id: ROOT, name: 'Personal', type: 'folder', category: 'Folder' })]);
      if (path === '/api/files/bundle/archive-entries')
        return json({
          file_id: 'bundle',
          file_name: 'bundle.zip',
          prefix: '',
          total_entries: 1,
          entries: [{ name: 'docs', path: 'docs/', is_dir: true, size_bytes: 0, compressed_bytes: 0, modified_at: null }]
        });
      return json({ error_type: 'not_found', message: 'not found' }, 404);
    case 'POST':
      if (path.endsWith('/upload-preflight')) return json({ supported: true, existing_files: [], existing_folders: [], kind_conflicts: [] });
      if (path === '/api/folders') return json(item({ id: `folder-${calls.length}`, name: (call.body as { name: string }).name, type: 'folder', category: 'Folder' }), 201);
      if (path === '/api/web/uploads') return json(uploadSession(call.body as { size_bytes: number }), 201);
      if (path === '/api/web/archives') return json({ id: 'archive-1', state: 'queued', expires_at: '2099-01-01T00:00:00Z' }, 202);
      return json({ error_type: 'not_found', message: 'not found' }, 404);
    case 'PUT':
      return json({ index: Number(path.split('/').at(-1)), size_bytes: (call.body as { bytes: number }).bytes, sha256: call.headers['x-part-sha256'] ?? '' });
    default:
      return json({ error_type: 'not_found', message: 'not found' }, 404);
  }
}

function uploadSession(body: { size_bytes: number; name?: string }) {
  const parts = Math.ceil(body.size_bytes / (4 * 1024 * 1024));
  return {
    id: 'upload-1',
    state: 'uploading',
    part_size: 4 * 1024 * 1024,
    size_bytes: body.size_bytes,
    sha256: '',
    expires_at: '2099-01-01T00:00:00Z',
    parts: [],
    missing_ranges: parts === 0 ? [] : [{ first: 0, last: parts - 1 }],
    confirmed_bytes: 0
  };
}

let anchorClick: ReturnType<typeof vi.spyOn>;

async function renderFiles() {
  render(
    <MemoryRouter initialEntries={['/files']}>
      <Routes>
        <Route path="/files" element={<FilesPage />} />
        <Route path="/files/:folderId" element={<FilesPage />} />
      </Routes>
    </MemoryRouter>
  );
  await act(async () => {
    await bootstrap();
  });
  await screen.findByTestId(items[0]!.name);
}

const fileInput = () => screen.getByTestId('files-upload-file-input');
const folderInput = () => screen.getByTestId('files-upload-folder-input');

function picked(name: string, content: string, relativePath = ''): File {
  const file = new File([content], name, { type: 'text/plain' });
  Object.defineProperty(file, 'webkitRelativePath', { value: relativePath });
  return file;
}

describe('FilesPage compat contract', () => {
  beforeEach(() => {
    __resetI18n('zh');
    __resetSession();
    __resetDrives();
    __resetUploads();
    localStorage.clear();
    calls.length = 0;
    respond = () => undefined;
    items = [item({ id: 'f1', name: 'alpha.txt', size: 5 }), item({ id: 'f2', name: 'beta.txt', size: 3 }), item({ id: 'doc', name: 'gate.docx', category: 'Unknown' })];
    vi.stubGlobal('fetch', fetchMock);
    vi.stubGlobal('Request', FakeRequest);
    vi.stubGlobal('XMLHttpRequest', FakeXHR);
    anchorClick = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('keeps the hidden pickers attached and the list view default with per-row checkboxes', async () => {
    await renderFiles();
    expect(fileInput()).toHaveAttribute('type', 'file');
    expect(fileInput()).toHaveAttribute('multiple');
    expect(folderInput()).toHaveAttribute('webkitdirectory');
    expect(screen.getByTestId('display-mode-view-toggle-btn')).toBeInTheDocument();
    expect(screen.getByTestId('resource-list-select-all-checkbox')).toBeInTheDocument();
    const row = screen.getByTestId('alpha.txt');
    expect(within(row).getByRole('checkbox')).toHaveProperty('type', 'checkbox');
    expect(calls.some((call) => call.path.startsWith('/api/wopi/'))).toBe(false);
  });

  it('runs preflight → session → part → empty-body complete for a picked file', async () => {
    await renderFiles();
    fireEvent.change(fileInput(), { target: { files: [picked('alpha.txt', 'hello')] } });
    await waitFor(() => expect(calls.some((call) => call.path === '/api/web/uploads/upload-1/complete')).toBe(true));
    const preflight = calls.find((call) => call.path === `/api/folders/${ROOT}/upload-preflight`);
    expect(preflight?.body).toEqual({ paths: ['alpha.txt'] });
    const session = calls.find((call) => call.path === '/api/web/uploads');
    expect(session?.body).toMatchObject({ folder_id: ROOT, name: 'alpha.txt', size_bytes: 5, conflict: 'fail' });
    const part = calls.find((call) => call.method === 'PUT');
    expect(part?.path).toBe('/api/web/uploads/upload-1/parts/0');
    expect(part?.headers['x-part-sha256']).toHaveLength(64);
    const complete = calls.find((call) => call.path === '/api/web/uploads/upload-1/complete')!;
    expect(complete.body).toBeNull();
    expect(complete.headers['idempotency-key']).toBe('upload-1');
    expect(fileInput()).toHaveProperty('value', '');
  });

  it('defaults the same-name dialog to skip and only uploads on keep-both', async () => {
    respond = (call) => {
      if (call.path.endsWith('/upload-preflight')) return json({ supported: true, existing_files: [{ ...items[0], relative_path: 'alpha.txt', can_update: true }], existing_folders: [], kind_conflicts: [] });
      if (call.path.endsWith('/complete')) return json({ file: items[0], version_id: 'v2', size_bytes: 5, sha256: '' });
      return undefined;
    };
    await renderFiles();
    fireEvent.change(fileInput(), { target: { files: [picked('alpha.txt', 'other')] } });
    const dialog = await screen.findByTestId('upload-conflict-dialog');
    expect(within(dialog).getByRole('radio', { name: /跳过/ })).toBeChecked();
    fireEvent.click(screen.getByTestId('upload-conflict-confirm'));
    await waitFor(() => expect(screen.queryByTestId('upload-conflict-dialog')).toBeNull());
    expect(calls.some((call) => call.path.startsWith('/api/web/uploads'))).toBe(false);

    fireEvent.change(fileInput(), { target: { files: [picked('alpha.txt', 'other')] } });
    await screen.findByTestId('upload-conflict-dialog');
    fireEvent.click(screen.getByTestId('upload-conflict-choice-keep-both'));
    fireEvent.click(screen.getByTestId('upload-conflict-confirm'));
    await waitFor(() => expect(calls.some((call) => call.path.endsWith('/complete'))).toBe(true));
    expect(calls.find((call) => call.path === '/api/web/uploads')?.body).toMatchObject({ conflict: 'keep_both' });
  });

  it('creates nested folders top-down and uploads every leaf, including a 0-byte file', async () => {
    await renderFiles();
    const files = [picked('中文.txt', 'x', 'folder-input/nested/中文.txt'), picked('empty.txt', '', 'folder-input/empty.txt')];
    fireEvent.change(folderInput(), { target: { files } });
    await waitFor(() => expect(calls.filter((call) => call.path.endsWith('/complete')).length).toBe(2));
    const creates = calls.filter((call) => call.path === '/api/folders');
    expect(creates.map((call) => (call.body as { name: string; parent_id: string }).name)).toEqual(['folder-input', 'nested']);
    expect((creates[0]!.body as { parent_id: string }).parent_id).toBe(ROOT);
    const sessions = calls.filter((call) => call.path === '/api/web/uploads').map((call) => call.body as { name: string; folder_id: string });
    expect(sessions.map((session) => session.name).sort()).toEqual(['empty.txt', '中文.txt']);
    expect(sessions.every((session) => session.folder_id !== ROOT)).toBe(true);
    const empty = calls.find((call) => call.path === '/api/web/uploads' && (call.body as { name: string }).name === 'empty.txt')!;
    expect(empty.body).toMatchObject({ size_bytes: 0 });
    expect(calls.filter((call) => call.method === 'PUT').length).toBe(1);
  });

  it('opens the viewer on a single row click and fires zero WOPI requests while wopi is off', async () => {
    await renderFiles();
    fireEvent.click(screen.getByTestId('gate.docx'));
    const dialog = await screen.findByTestId('file-viewer-dialog');
    expect(dialog).toBeInTheDocument();
    expect(calls.filter((call) => call.path.startsWith('/api/wopi/') || call.path.startsWith('/wopi/'))).toEqual([]);
    fireEvent.click(screen.getByTestId('file-viewer-close-btn'));
    await waitFor(() => expect(screen.queryByTestId('file-viewer-dialog')).toBeNull());
  });

  // A .zip used to land in the viewer's "cannot preview" card; it now opens the
  // read-only archive browser, and no viewer is mounted alongside it.
  it('opens a ZIP in the archive browser instead of the unsupported-preview viewer', async () => {
    items = [...items, item({ id: 'bundle', name: 'bundle.zip', size: 2048, category: 'Archive' })];
    await renderFiles();
    fireEvent.click(screen.getByTestId('bundle.zip'));
    const dialog = await screen.findByTestId('archive-preview-dialog');
    expect(dialog).toHaveTextContent('bundle.zip');
    expect(await within(dialog).findByText('docs')).toBeInTheDocument();
    expect(screen.queryByTestId('file-viewer-dialog')).toBeNull();
    expect(calls.some((call) => call.path === '/api/files/bundle/archive-entries')).toBe(true);
    fireEvent.click(screen.getByTestId('archive-preview-close-btn'));
    await waitFor(() => expect(screen.queryByTestId('archive-preview-dialog')).toBeNull());
  });

  it('downloads one selected file through a native anchor and a multi-selection through a polled archive', async () => {
    respond = (call) => {
      if (call.path === '/api/web/archives/archive-1') return json({ id: 'archive-1', state: 'ready', expires_at: '2099-01-01T00:00:00Z' });
      return undefined;
    };
    await renderFiles();
    const alpha = screen.getByTestId('alpha.txt');
    fireEvent.click(within(alpha).getByRole('checkbox'));
    fireEvent.click(await screen.findByTestId('files-batch-download-btn'));
    await waitFor(() => expect(anchorClick).toHaveBeenCalled());
    const single = anchorClick.mock.instances[0] as HTMLAnchorElement;
    expect(single.getAttribute('href')).toBe('/api/files/f1?original=true');
    expect(single.getAttribute('download')).toBe('alpha.txt');
    anchorClick.mockClear();

    fireEvent.click(screen.getByTestId('resource-list-select-all-checkbox'));
    fireEvent.click(await screen.findByTestId('files-batch-download-btn'));
    await waitFor(() => expect(anchorClick).toHaveBeenCalled());
    const archive = calls.find((call) => call.path === '/api/web/archives')!;
    expect(archive.body).toEqual({ file_ids: ['f1', 'f2', 'doc'], folder_ids: [] });
    expect(calls.some((call) => call.path === '/api/web/archives/archive-1')).toBe(true);
    const zip = anchorClick.mock.instances[0] as HTMLAnchorElement;
    expect(zip.getAttribute('href')).toBe('/api/web/archives/archive-1/content');
  });

  it('offers a folder ZIP from the right-click menu', async () => {
    items = [item({ id: 'folder-input', name: 'folder-input', type: 'folder', category: 'Folder' })];
    respond = (call) => (call.path === '/api/web/archives/archive-1' ? json({ id: 'archive-1', state: 'ready', expires_at: '2099-01-01T00:00:00Z' }) : undefined);
    await renderFiles();
    fireEvent.contextMenu(screen.getByTestId('folder-input'), { clientX: 120, clientY: 240 });
    fireEvent.click(await screen.findByTestId('files-ctx-download-zip-item'));
    await waitFor(() => expect(anchorClick).toHaveBeenCalled());
    expect(calls.find((call) => call.path === '/api/web/archives')?.body).toEqual({ file_ids: [], folder_ids: ['folder-input'] });
    expect((anchorClick.mock.instances[0] as HTMLAnchorElement).getAttribute('href')).toBe('/api/web/archives/archive-1/content');
  });
});
