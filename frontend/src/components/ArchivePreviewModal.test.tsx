import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MAX_EXTRACT_BYTES, type ArchiveEntry, type ArchiveListing } from '../api/zipview';
import type { Item } from '../api/types';
import { __resetI18n } from '../i18n';
import { ArchivePreviewModal } from './ArchivePreviewModal';

const FILE_ID = 'f0e1d2c3-b4a5-4698-8776-655443322110';
const ENTRIES = `/api/files/${FILE_ID}/archive-entries`;
const CONTENT = `${ENTRIES}/content`;

const zip: Item = {
  id: FILE_ID,
  name: '资料包.zip',
  drive_id: 'd1',
  owner_id: 'u1',
  created_at: '',
  modified_at: '',
  parent_id: 'root',
  folder_id: 'root',
  size: 2048,
  type: 'file',
  category: 'Archive',
  etag: '"e1"',
  is_shared: false,
  is_favorite: false
};

function entry(partial: Pick<ArchiveEntry, 'name' | 'path'> & Partial<ArchiveEntry>): ArchiveEntry {
  return { is_dir: false, size_bytes: 0, compressed_bytes: 0, modified_at: '2026-12-08T08:00:00Z', ...partial };
}

const docs: ArchiveEntry = entry({ name: 'docs', path: 'docs/', is_dir: true, modified_at: null });
const readme: ArchiveEntry = entry({ name: 'README.md', path: 'README.md', size_bytes: 12000, compressed_bytes: 4000 });
const report: ArchiveEntry = entry({ name: 'report.pdf', path: 'docs/report.pdf', size_bytes: 12345, compressed_bytes: 4567 });

function listing(prefix: string, entries: ArchiveEntry[], total = entries.length): ArchiveListing {
  return { file_id: FILE_ID, file_name: zip.name, prefix, total_entries: total, entries };
}

function json(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

const calls: string[] = [];
let respond: (path: string) => Response | undefined;

// Routes by folder only: the share id rides along in the query and is asserted separately.
function route(path: string): Response {
  const url = new URL(path, 'http://oxi.local');
  if (url.pathname !== ENTRIES) return json({ error_type: 'not_found', message: 'not found' }, 404);
  switch (url.searchParams.get('prefix')) {
    case null:
      return json(listing('', [docs, readme], 2));
    case 'docs/':
      return json(listing('docs/', [report], 2));
    default:
      return json({ error_type: 'not_found', message: 'not found' }, 404);
  }
}

let anchorClick: ReturnType<typeof vi.spyOn>;

function renderModal(props: Partial<Parameters<typeof ArchivePreviewModal>[0]> = {}) {
  const onClose = vi.fn();
  render(<ArchivePreviewModal file={zip} onClose={onClose} {...props} />);
  return onClose;
}

const rows = () => screen.getAllByTestId('archive-entry');
const anchors = () => anchorClick.mock.instances as HTMLAnchorElement[];

describe('ArchivePreviewModal', () => {
  beforeEach(() => {
    __resetI18n('zh');
    calls.length = 0;
    respond = () => undefined;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://oxi.local');
        calls.push(url.pathname + url.search);
        return respond(url.pathname + url.search) ?? route(url.pathname + url.search);
      })
    );
    anchorClick = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('lists the archive root with folders first and the size, compressed size and ratio of each file', async () => {
    renderModal();
    await screen.findAllByTestId('archive-entry');
    const dialog = screen.getByTestId('archive-preview-dialog');
    expect(calls).toEqual([ENTRIES]);
    expect(dialog).toHaveTextContent('压缩包共 2 个条目');
    const [folder, file] = rows() as [HTMLElement, HTMLElement];
    expect(folder).toHaveAttribute('data-kind', 'dir');
    expect(folder).toHaveTextContent('docs');
    expect(file).toHaveAttribute('data-kind', 'file');
    expect(file).toHaveTextContent('README.md');
    // Baidu-style two-line row: name, then "压缩后 X · 压缩率 Y%", with the original size on the right.
    expect(file).toHaveTextContent('压缩后 3.9 KB · 压缩率 33%');
    expect(file).toHaveTextContent('11.7 KB');
    expect(within(file).getByTestId('archive-extract-btn')).toHaveTextContent('提取下载');
    expect(within(folder).queryByTestId('archive-extract-btn')).toBeNull();
  });

  it('navigates into a folder by prefix and jumps back through the breadcrumb', async () => {
    renderModal();
    await screen.findAllByTestId('archive-entry');
    fireEvent.click(screen.getByText('docs'));
    await waitFor(() => expect(calls).toEqual([ENTRIES, `${ENTRIES}?prefix=docs%2F`]));
    expect(screen.getByText('report.pdf')).toBeInTheDocument();
    expect(screen.queryByText('README.md')).toBeNull();
    const crumbs = screen.getAllByTestId('archive-crumb');
    expect(crumbs).toHaveLength(1);
    expect(crumbs[0]).toHaveTextContent('docs');
    expect(screen.getByTestId('archive-crumb-root')).toHaveTextContent('资料包.zip');

    fireEvent.click(screen.getByTestId('archive-crumb-root'));
    await waitFor(() => expect(calls).toHaveLength(3));
    expect(calls[2]).toBe(ENTRIES);
    expect(await screen.findByText('README.md')).toBeInTheDocument();
  });

  it('extracts one member and downloads the whole archive through native anchors', async () => {
    renderModal();
    await screen.findAllByTestId('archive-entry');
    fireEvent.click(screen.getByText('docs'));
    const reportRow = (await screen.findByText('report.pdf')).closest('[data-testid="archive-entry"]') as HTMLElement;
    fireEvent.click(within(reportRow).getByTestId('archive-extract-btn'));
    await waitFor(() => expect(anchorClick).toHaveBeenCalledTimes(1));
    const extract = anchors()[0]!;
    expect(extract.getAttribute('href')).toBe(`${CONTENT}?path=docs%2Freport.pdf`);
    expect(extract.getAttribute('download')).toBe('report.pdf');

    fireEvent.click(screen.getByTestId('archive-download-all-btn'));
    await waitFor(() => expect(anchorClick).toHaveBeenCalledTimes(2));
    const whole = anchors()[1]!;
    expect(whole.getAttribute('href')).toBe(`/api/files/${FILE_ID}?original=true`);
    expect(whole.getAttribute('download')).toBe('资料包.zip');
  });

  it('carries the share id on both routes and leaves the whole-archive download to the page', async () => {
    const onDownloadArchive = vi.fn();
    renderModal({ share: 'link-1', onDownloadArchive });
    await screen.findAllByTestId('archive-entry');
    expect(calls).toEqual([`${ENTRIES}?share=link-1`]);
    fireEvent.click(within(rows()[1]!).getByTestId('archive-extract-btn'));
    await waitFor(() => expect(anchorClick).toHaveBeenCalledTimes(1));
    expect(anchors()[0]!.getAttribute('href')).toBe(`${CONTENT}?path=README.md&share=link-1`);

    fireEvent.click(screen.getByTestId('archive-download-all-btn'));
    expect(onDownloadArchive).toHaveBeenCalledWith(zip);
    expect(anchorClick).toHaveBeenCalledTimes(1);
  });

  it('hides every download action when downloads are unavailable', async () => {
    renderModal({ canDownload: false });
    await screen.findAllByTestId('archive-entry');
    expect(screen.queryByTestId('archive-extract-btn')).toBeNull();
    // Astryx Button expresses isDisabled as aria-disabled, not the native attribute.
    expect(screen.getByTestId('archive-download-all-btn')).toHaveAttribute('aria-disabled', 'true');
    expect(anchorClick).not.toHaveBeenCalled();
  });

  it('refuses to extract a member over the server limit and says why, without a request', async () => {
    respond = (path) => (path === ENTRIES ? json(listing('', [entry({ name: 'huge.bin', path: 'huge.bin', size_bytes: MAX_EXTRACT_BYTES + 1, compressed_bytes: 1024 })])) : undefined);
    renderModal();
    const file = await screen.findByTestId('archive-entry');
    expect(file).toHaveTextContent('256 MB');
    expect(within(file).getByTestId('archive-extract-blocked')).toHaveTextContent('超过 256 MiB，无法在线提取，请下载整包');
    expect(within(file).queryByTestId('archive-extract-btn')).toBeNull();
    expect(anchorClick).not.toHaveBeenCalled();
  });

  it.each([
    [422, 'not_a_zip', '这不是有效的 ZIP 压缩包，无法在线预览'],
    [422, 'too_many_entries', '压缩包内条目超过 10000 个，无法在线预览'],
    [429, 'busy', '服务器繁忙，请稍后重试'],
    [403, 'forbidden', '无法浏览此压缩包：当前访问权限仅支持预览']
  ] as const)('explains a %d %s refusal and retries on request', async (status, errorType, message) => {
    respond = () => json({ error_type: errorType, message: 'server text' }, status);
    const onClose = renderModal();
    const alert = await screen.findByTestId('archive-error');
    expect(alert).toHaveTextContent(message);
    expect(alert).not.toHaveTextContent('server text');
    expect(screen.getByTestId('archive-download-all-btn')).not.toHaveAttribute('aria-disabled', 'true');

    respond = () => undefined;
    fireEvent.click(screen.getByTestId('archive-retry-btn'));
    expect(await screen.findByText('README.md')).toBeInTheDocument();
    expect(calls).toHaveLength(2);

    fireEvent.click(screen.getByTestId('archive-preview-close-btn'));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('tells an empty folder apart from an archive with nothing to preview', async () => {
    renderModal();
    await screen.findAllByTestId('archive-entry');
    respond = (path) => (new URL(path, 'http://oxi.local').searchParams.get('prefix') === 'docs/' ? json(listing('docs/', [], 2)) : undefined);
    fireEvent.click(screen.getByText('docs'));
    expect(await screen.findByTestId('archive-empty')).toHaveTextContent('此文件夹为空');

    respond = () => json(listing('', []));
    fireEvent.click(screen.getByTestId('archive-crumb-root'));
    await waitFor(() => expect(screen.getByTestId('archive-empty')).toHaveTextContent('压缩包内没有可预览的文件'));
  });

  it('renders nothing once closed', async () => {
    const { rerender } = render(<ArchivePreviewModal file={zip} onClose={() => undefined} />);
    await screen.findByTestId('archive-preview-dialog');
    rerender(<ArchivePreviewModal file={null} onClose={() => undefined} />);
    await waitFor(() => expect(screen.queryByTestId('archive-preview-dialog')).toBeNull());
  });
});
