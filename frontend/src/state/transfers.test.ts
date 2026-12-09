import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from '../api/client';
import type { PartTransport } from '../api/uploads';
import { TARGET, hangingTransport, json, startHangingUpload, stubUploadApi, transferByKey, UPLOAD_ID } from '../test/transferStubs';
import {
  COMPLETED_HISTORY_CAP,
  cancelTransfer,
  clearFinished,
  emaSpeed,
  enqueue,
  getUploads,
  pauseTransfer,
  resumeTransfer,
  retryTransfer
} from './uploads';
import {
  DOWNLOAD_HISTORY_CAP,
  __resetTransfers,
  activeDownloadCount,
  clearCompletedTransfers,
  closeTransferDrawer,
  completedDownloads,
  completedUploads,
  getTransfers,
  openTransferDrawer,
  pendingUploads,
  recordDownload,
  redownload,
  removeDownload,
  setTransferTab,
  subscribeTransfers,
  toggleTransferDrawer,
  updateDownload
} from './transfers';

/** Acknowledges every part PUT at once, so an enqueue finishes without the test driving it. */
const instantTransport: PartTransport = async (url, init) =>
  json({ index: Number(url.split('/').at(-1)), size_bytes: (init.body as Blob).size, sha256: new Headers(init.headers).get('X-Part-SHA256') ?? '' });

function enqueueInstant(name: string) {
  return enqueue({ file: new File(['hello'], name), folderId: TARGET.folderId, driveId: TARGET.driveId, name, transport: instantTransport }).catch(() => undefined);
}

describe('emaSpeed', () => {
  it('returns the instantaneous rate for the first sample and blends every later one', () => {
    expect(emaSpeed(0, { at: 0, bytes: 0 }, 1000, 1000)).toBe(1000);
    // instant 2000 B/s blended at α = 0.35 over the previous 1000 B/s
    expect(emaSpeed(1000, { at: 1000, bytes: 1000 }, 3000, 2000)).toBeCloseTo(1350);
  });

  it('ignores zero-length windows and decays toward zero when no bytes moved', () => {
    expect(emaSpeed(500, { at: 5, bytes: 10 }, 20, 5)).toBe(500);
    expect(emaSpeed(500, { at: 0, bytes: 100 }, 100, 1000)).toBeCloseTo(0.65 * 500);
  });
});

describe('upload tracking', () => {
  beforeEach(() => {
    __resetTransfers();
    stubUploadApi();
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('records folder, drive and confirmed bytes, and smooths speed from (confirmed + sending) deltas', async () => {
    let clock = 1_000_000;
    vi.spyOn(Date, 'now').mockImplementation(() => clock);
    const hanging = hangingTransport();
    const { transfer } = await startHangingUpload(hanging.transport, 'photos/trip.jpg');
    await vi.waitFor(() => expect(hanging.parts.length).toBeGreaterThan(0));
    expect(transfer()).toMatchObject({
      name: 'photos/trip.jpg',
      size: 5,
      phase: 'uploading',
      folderId: TARGET.folderId,
      driveId: TARGET.driveId,
      startedAt: clock,
      completedAt: null,
      bytesPerSec: 0,
      confirmedBytes: 0,
      targetFileId: null
    });

    // 5-byte file: sending = round(fraction × 5). The phase change seeded the sample; 1s later 3 bytes are in flight.
    hanging.progress(0.2);
    clock += 1000;
    hanging.progress(0.6);
    expect(transfer()).toMatchObject({ bytesPerSec: 3, confirmedBytes: 0, fraction: 0.6 });
    clock += 1000;
    hanging.progress(1);
    // instant 2 B/s over the previous 3 B/s: 0.35 × 2 + 0.65 × 3
    expect(transfer().bytesPerSec).toBeCloseTo(2.65);
    expect(transfer().fraction).toBe(1);
  });

  it('pauses, resumes through a server status read, and completes the same row', async () => {
    const api = stubUploadApi();
    const hanging = hangingTransport();
    const { run, transfer } = await startHangingUpload(hanging.transport);
    const key = transfer().key;

    pauseTransfer(key);
    await vi.waitFor(() => expect(transfer().phase).toBe('paused'));
    expect(transfer().bytesPerSec).toBe(0);
    await run;
    expect(getUploads().transfers).toHaveLength(1);

    const resumed = resumeTransfer(key).catch(() => undefined);
    await vi.waitFor(() => expect(hanging.parts).toHaveLength(2));
    expect(transfer().phase).toBe('uploading');
    expect(api.calls.filter((call) => call.method === 'GET' && call.path === `/api/web/uploads/${UPLOAD_ID}`)).toHaveLength(1);
    expect(getUploads().transfers.map((item) => item.key)).toEqual([key]);

    hanging.progress(1);
    hanging.ackPart();
    await resumed;
    expect(transfer()).toMatchObject({ phase: 'done', fraction: 1, error: null, key });
  });

  it('keeps a finished upload in the completed history until the user clears it', async () => {
    // Regression pin: the strip used to remove a done upload 3.5s after its receipt, which silently emptied the transfer history.
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    const hanging = hangingTransport();
    const { run, transfer } = await startHangingUpload(hanging.transport, '报告.pdf');
    hanging.progress(1);
    hanging.ackPart();
    await vi.waitFor(() => expect(transfer().phase).toBe('done'));
    await run;

    expect(transfer()).toMatchObject({
      phase: 'done',
      fraction: 1,
      error: null,
      bytesPerSec: 0,
      confirmedBytes: 5,
      targetFileId: TARGET.fileId,
      folderId: TARGET.folderId,
      driveId: TARGET.driveId
    });
    expect(transfer().completedAt).toBeGreaterThan(0);

    vi.advanceTimersByTime(60_000);
    expect(getUploads().transfers).toHaveLength(1);
    expect(completedUploads(getUploads().transfers).map((item) => item.key)).toEqual([transfer().key]);
    expect(pendingUploads(getUploads().transfers)).toEqual([]);

    clearFinished();
    expect(getUploads().transfers).toEqual([]);
  });

  it('cancels: aborts the part, deletes the server session and drops the row', async () => {
    const api = stubUploadApi();
    const hanging = hangingTransport();
    const { run, key } = await startHangingUpload(hanging.transport);
    expect(transferByKey(key).phase).toBe('uploading');

    await cancelTransfer(key);
    expect(api.calls.some((call) => call.method === 'DELETE' && call.path === `/api/web/uploads/${UPLOAD_ID}`)).toBe(true);
    expect(getUploads().transfers).toEqual([]);
    expect(() => transferByKey(key)).toThrow('no transfer');
    await run;
  });

  it('reports a failure, offers 重试 only for non-terminal errors, and a retry re-reads the missing ranges', async () => {
    const api = stubUploadApi();
    const hanging = hangingTransport();
    const { key, transfer } = await startHangingUpload(hanging.transport);

    hanging.fail(new ApiError(500, 'server_error', `/api/web/uploads/${UPLOAD_ID}/parts/0`, 'boom'));
    await vi.waitFor(() => expect(transfer().phase).toBe('error'));
    expect(transfer()).toMatchObject({ error: 'boom', retryable: true, bytesPerSec: 0 });

    const retried = retryTransfer(key).catch(() => undefined);
    await vi.waitFor(() => expect(transfer().phase).toBe('uploading'));
    expect(transfer().error).toBeNull();
    expect(api.calls.filter((call) => call.method === 'GET' && call.path === `/api/web/uploads/${UPLOAD_ID}`)).toHaveLength(1);

    hanging.fail(new ApiError(410, 'upload_expired', `/api/web/uploads/${UPLOAD_ID}`, 'Upload expired'));
    await vi.waitFor(() => expect(transfer().retryable).toBe(false));
    expect(transfer()).toMatchObject({ phase: 'error', error: 'Upload expired' });
    await retried;
    await expect(retryTransfer(key)).rejects.toThrow('upload is not retryable');
  });

  it('caps the completed history at the cap and keeps the newest rows', async () => {
    const total = COMPLETED_HISTORY_CAP + 5;
    for (let index = 0; index < total; index += 1) await enqueueInstant(`file-${String(index).padStart(3, '0')}.txt`);
    const done = getUploads().transfers.filter((item) => item.phase === 'done');
    expect(done).toHaveLength(COMPLETED_HISTORY_CAP);
    const names = new Set(done.map((item) => item.name));
    expect(names.has('file-004.txt')).toBe(false);
    expect(names.has('file-005.txt')).toBe(true);
    expect(names.has(`file-${String(total - 1).padStart(3, '0')}.txt`)).toBe(true);
  });
});

describe('downloads', () => {
  let anchorClick: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    __resetTransfers();
    stubUploadApi();
    anchorClick = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined);
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('records a native single-file download as done with its origin and URL', () => {
    const listener = vi.fn();
    subscribeTransfers(listener);
    const task = recordDownload({ kind: 'file', name: 'alpha.txt', status: 'done', size: 5, fileId: 'f1', downloadUrl: '/api/files/f1?original=true', folderId: 'folder-1', driveId: 'drive-1' });
    expect(getTransfers().downloads).toEqual([task]);
    expect(task).toMatchObject({ kind: 'file', status: 'done', size: 5, fileId: 'f1', folderId: 'folder-1', driveId: 'drive-1', archiveId: null, error: null });
    expect(task.completedAt).toBe(task.createdAt);
    expect(activeDownloadCount(getTransfers().downloads)).toBe(0);
    expect(listener).toHaveBeenCalledTimes(1);
  });

  it('tracks a ZIP packing job preparing → ready → done and re-triggers the download from the drawer', () => {
    const { key } = recordDownload({ kind: 'archive', name: '设计稿.zip', status: 'preparing', folderId: 'folder-1', driveId: 'drive-1' });
    expect(activeDownloadCount(getTransfers().downloads)).toBe(1);
    expect(pendingUploads([])).toEqual([]);

    updateDownload(key, { archiveId: 'a1', status: 'ready', downloadUrl: '/api/web/archives/a1/content', size: 2048 });
    expect(getTransfers().downloads[0]).toMatchObject({ status: 'ready', archiveId: 'a1', downloadUrl: '/api/web/archives/a1/content', size: 2048, completedAt: null });
    expect(activeDownloadCount(getTransfers().downloads)).toBe(1);

    expect(redownload(key)).toBe(true);
    const link = anchorClick.mock.instances[0] as HTMLAnchorElement;
    expect(link.getAttribute('href')).toBe('/api/web/archives/a1/content');
    expect(getTransfers().downloads[0]).toMatchObject({ status: 'done' });
    expect(activeDownloadCount(getTransfers().downloads)).toBe(0);
    expect(completedDownloads(getTransfers().downloads).map((task) => task.key)).toEqual([key]);
    expect(redownload('missing')).toBe(false);

    updateDownload(key, { status: 'done' });
    expect(getTransfers().downloads[0]!.completedAt).toBeGreaterThan(0);
    expect(completedDownloads(getTransfers().downloads)).toHaveLength(1);
    removeDownload(key);
    expect(getTransfers().downloads).toEqual([]);
  });

  it('keeps downloads newest first and caps the done history at the cap', () => {
    for (let index = 0; index < DOWNLOAD_HISTORY_CAP + 3; index += 1) recordDownload({ kind: 'file', name: `f${index}.txt`, status: 'done' });
    recordDownload({ kind: 'archive', name: 'live.zip', status: 'preparing' });
    const { downloads } = getTransfers();
    expect(downloads).toHaveLength(DOWNLOAD_HISTORY_CAP + 1);
    expect(downloads[0]!.name).toBe('live.zip');
    expect(downloads[1]!.name).toBe(`f${DOWNLOAD_HISTORY_CAP + 2}.txt`);
    expect(downloads.at(-1)!.name).toBe('f3.txt');
  });

  it('clearCompletedTransfers drops done uploads and downloads but keeps active and failed work', async () => {
    const failed = recordDownload({ kind: 'archive', name: 'x.zip', status: 'error', error: 'boom' });
    const packing = recordDownload({ kind: 'archive', name: 'y.zip', status: 'preparing' });
    recordDownload({ kind: 'file', name: 'a.txt', status: 'done' });
    await enqueueInstant('done.txt');
    const hanging = hangingTransport();
    await startHangingUpload(hanging.transport, 'live.txt');

    clearCompletedTransfers();

    expect(getTransfers().downloads.map((task) => task.key)).toEqual([packing.key, failed.key]);
    expect(getUploads().transfers.map((item) => item.name)).toEqual(['live.txt']);
  });
});

describe('transfer drawer state', () => {
  beforeEach(() => {
    __resetTransfers();
    stubUploadApi();
  });

  afterEach(() => vi.unstubAllGlobals());

  it('toggle opens on the requested tab, remembers it, and closes', () => {
    expect(getTransfers()).toMatchObject({ drawerOpen: false, activeTab: 'uploading' });

    toggleTransferDrawer('downloading');
    expect(getTransfers()).toMatchObject({ drawerOpen: true, activeTab: 'downloading' });

    setTransferTab('completed');
    expect(getTransfers()).toMatchObject({ drawerOpen: true, activeTab: 'completed' });

    toggleTransferDrawer();
    expect(getTransfers()).toMatchObject({ drawerOpen: false, activeTab: 'completed' });
    toggleTransferDrawer();
    expect(getTransfers()).toMatchObject({ drawerOpen: true, activeTab: 'completed' });

    closeTransferDrawer();
    expect(getTransfers().drawerOpen).toBe(false);
    openTransferDrawer();
    expect(getTransfers()).toMatchObject({ drawerOpen: true, activeTab: 'completed' });
  });

  it('notifies subscribers on open, tab change and close', () => {
    const listener = vi.fn();
    const unsubscribe = subscribeTransfers(listener);
    openTransferDrawer('uploading');
    setTransferTab('uploading');
    setTransferTab('completed');
    closeTransferDrawer();
    expect(listener).toHaveBeenCalledTimes(3);
    unsubscribe();
    openTransferDrawer();
    expect(listener).toHaveBeenCalledTimes(3);
  });
});
