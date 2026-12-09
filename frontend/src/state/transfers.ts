import { useSyncExternalStore } from 'react';
import { startNativeDownload } from '../api/archives';
import { uuid } from '../api/client';
import { clearCompletedUploads, useUploads, __resetUploads, type Transfer } from './uploads';

export type DownloadKind = 'file' | 'archive';
/** `preparing` → `ready` → `done` for a server ZIP; a native single-file download lands as `done` at once. */
export type DownloadStatus = 'preparing' | 'ready' | 'done' | 'error';
export type TransferTab = 'uploading' | 'downloading' | 'completed';

export interface DownloadTask {
  key: string;
  kind: DownloadKind;
  name: string;
  size: number | null;
  status: DownloadStatus;
  /** Folder the selection came from — where 「定位所在目录」 navigates back to. */
  folderId: string | null;
  driveId: string | null;
  createdAt: number;
  completedAt: number | null;
  archiveId: string | null;
  /** Same-origin URL the browser fetched (or is about to fetch); kept so the drawer can re-trigger the download. */
  downloadUrl: string | null;
  fileId: string | null;
  error: string | null;
}

export interface DownloadEntry {
  kind: DownloadKind;
  name: string;
  status: DownloadStatus;
  size?: number | null;
  folderId?: string | null;
  driveId?: string | null;
  archiveId?: string | null;
  downloadUrl?: string | null;
  fileId?: string | null;
  error?: string | null;
}

export type DownloadChanges = Partial<Pick<DownloadTask, 'status' | 'size' | 'archiveId' | 'downloadUrl' | 'error'>>;

export interface TransfersState {
  downloads: DownloadTask[];
  drawerOpen: boolean;
  activeTab: TransferTab;
}

export const DOWNLOAD_HISTORY_CAP = 200;
export const TRANSFER_TABS: readonly TransferTab[] = ['uploading', 'downloading', 'completed'];

let state: TransfersState = { downloads: [], drawerOpen: false, activeTab: 'uploading' };
const listeners = new Set<() => void>();

function set(next: TransfersState) {
  state = next;
  for (const listener of listeners) listener();
}

export function subscribeTransfers(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function getTransfers(): TransfersState {
  return state;
}

export function useTransfers(): TransfersState {
  return useSyncExternalStore(subscribeTransfers, getTransfers, getTransfers);
}

/** Drop the oldest done tasks beyond the cap. Ties on `completedAt` break on list position (newest first), so a burst never evicts the newest rows. */
function capDownloads(downloads: DownloadTask[]): DownloadTask[] {
  const done = downloads
    .map((task, index) => ({ task, index }))
    .filter(({ task }) => task.status === 'done')
    .sort((a, b) => (a.task.completedAt ?? 0) - (b.task.completedAt ?? 0) || b.index - a.index);
  const overflow = done.length - DOWNLOAD_HISTORY_CAP;
  if (overflow <= 0) return downloads;
  const oldest = new Set(done.slice(0, overflow).map(({ task }) => task.key));
  return downloads.filter((task) => !oldest.has(task.key));
}

/** Newest first. */
function byNewest<T extends { createdAt: number }>(a: T, b: T): number {
  return b.createdAt - a.createdAt;
}

/** Register a download (or a ZIP packing job) in the transfer center. Resolves with the stored task. */
export function recordDownload(entry: DownloadEntry): DownloadTask {
  const now = Date.now();
  const task: DownloadTask = {
    key: uuid(),
    kind: entry.kind,
    name: entry.name,
    size: entry.size ?? null,
    status: entry.status,
    folderId: entry.folderId ?? null,
    driveId: entry.driveId ?? null,
    createdAt: now,
    completedAt: entry.status === 'done' ? now : null,
    archiveId: entry.archiveId ?? null,
    downloadUrl: entry.downloadUrl ?? null,
    fileId: entry.fileId ?? null,
    error: entry.error ?? null
  };
  set({ ...state, downloads: capDownloads([task, ...state.downloads]) });
  return task;
}

/** Patch a task; landing on `done` stamps `completedAt` exactly once. */
export function updateDownload(key: string, changes: DownloadChanges): void {
  const now = Date.now();
  set({
    ...state,
    downloads: capDownloads(
      state.downloads.map((task) =>
        task.key === key
          ? {
              ...task,
              ...changes,
              completedAt: changes.status === 'done' ? (task.completedAt ?? now) : task.completedAt
            }
          : task
      )
    )
  });
}

export function removeDownload(key: string) {
  set({ ...state, downloads: state.downloads.filter((task) => task.key !== key) });
}

/** Fire the native download for a recorded task again (the ZIP URL stays valid until the server expires it). */
export function redownload(key: string): boolean {
  const task = state.downloads.find((item) => item.key === key);
  if (!task?.downloadUrl) return false;
  startNativeDownload(task.downloadUrl, task.kind === 'file' ? task.name : undefined);
  if (task.status === 'ready') updateDownload(key, { status: 'done' });
  return true;
}

export function clearCompletedDownloads() {
  set({ ...state, downloads: state.downloads.filter((task) => task.status !== 'done') });
}

/** 「清空记录」: finished-OK uploads and downloads. Active, paused and failed work is left alone. */
export function clearCompletedTransfers() {
  clearCompletedUploads();
  clearCompletedDownloads();
}

export function openTransferDrawer(tab: TransferTab = state.activeTab) {
  set({ ...state, drawerOpen: true, activeTab: tab });
}

export function closeTransferDrawer() {
  set({ ...state, drawerOpen: false });
}

export function toggleTransferDrawer(tab?: TransferTab) {
  if (state.drawerOpen) closeTransferDrawer();
  else openTransferDrawer(tab);
}

export function setTransferTab(tab: TransferTab) {
  if (state.activeTab === tab) return;
  set({ ...state, activeTab: tab });
}

export function activeDownloadCount(downloads: DownloadTask[]): number {
  return downloads.filter((task) => task.status === 'preparing' || task.status === 'ready').length;
}

/** Everything still shown in 正在上传: queued, running, paused and failed (not done/cancelled). */
export function pendingUploads(transfers: Transfer[]): Transfer[] {
  return transfers.filter((transfer) => transfer.phase !== 'done' && transfer.phase !== 'cancelled');
}

/** Reverse chronological. */
export function completedUploads(transfers: Transfer[]): Transfer[] {
  return transfers.filter((transfer) => transfer.phase === 'done').sort((a, b) => (b.completedAt ?? 0) - (a.completedAt ?? 0));
}

/** Reverse chronological. */
export function completedDownloads(downloads: DownloadTask[]): DownloadTask[] {
  return downloads.filter((task) => task.status === 'done').sort(byNewest);
}

/** Everything the drawer needs from both stores, re-rendered on either. */
export function useTransferCenter() {
  const { transfers } = useUploads();
  const { downloads, drawerOpen, activeTab } = useTransfers();
  return { transfers, downloads, drawerOpen, activeTab };
}

/** Test helper: clears uploads, downloads and the drawer state. */
export function __resetTransfers(): void {
  __resetUploads();
  state = { downloads: [], drawerOpen: false, activeTab: 'uploading' };
  listeners.clear();
}
