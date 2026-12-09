import { useSyncExternalStore } from 'react';
import { errorMessage } from '../api/client';
import { ResumableUpload, UploadAbort, terminalUpload, type UploadOptions, type UploadPhase, type UploadReceipt } from '../api/uploads';

export interface Transfer {
  key: string;
  /** Display name — the relative path for a directory pick. */
  name: string;
  size: number;
  phase: UploadPhase;
  fraction: number;
  error: string | null;
  upload: ResumableUpload;
  /** Completion hook; survives pause → resume because it is bound to the transfer, not one promise. */
  finish?: (receipt: UploadReceipt) => void;
  /** Target folder — where 「定位所在目录」 navigates back to. */
  folderId: string | null;
  driveId: string | null;
  startedAt: number;
  completedAt: number | null;
  /** Smoothed EMA over (confirmed + sending) byte deltas; 0 whenever no part is in flight. */
  bytesPerSec: number;
  confirmedBytes: number;
  /** The committed file id from the server receipt. */
  targetFileId: string | null;
  /** A failed transfer whose error the server reports as final (expired, cancelled, name conflict…) is not offered 重试. */
  retryable: boolean;
}

export interface UploadsState {
  transfers: Transfer[];
}

/** Finished uploads stay in the session history until the user clears it; only the oldest beyond this cap are dropped. */
export const COMPLETED_HISTORY_CAP = 200;

const SPEED_SAMPLE_MS = 250;
const SPEED_ALPHA = 0.35;

export interface SpeedSample {
  at: number;
  bytes: number;
}

let state: UploadsState = { transfers: [] };
const listeners = new Set<() => void>();
const samples = new Map<string, SpeedSample>();

/** Exponential moving average of one byte-delta sample. `now` is passed in so the arithmetic stays pure and testable. */
export function emaSpeed(previous: number, sample: SpeedSample, bytes: number, now: number, alpha = SPEED_ALPHA): number {
  const elapsed = now - sample.at;
  if (elapsed <= 0) return previous;
  const instant = (Math.max(0, bytes - sample.bytes) / elapsed) * 1000;
  return previous > 0 ? alpha * instant + (1 - alpha) * previous : instant;
}

function set(next: UploadsState) {
  state = next;
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function getUploads(): UploadsState {
  return state;
}

export function useUploads(): UploadsState {
  return useSyncExternalStore(subscribe, getUploads, getUploads);
}

function patch(key: string, changes: Partial<Transfer>) {
  set({ transfers: state.transfers.map((transfer) => (transfer.key === key ? { ...transfer, ...changes } : transfer)) });
}

function sample(key: string, bytes: number, previous: number): number {
  const now = Date.now();
  const last = samples.get(key);
  if (!last) {
    samples.set(key, { at: now, bytes });
    return previous;
  }
  if (now - last.at < SPEED_SAMPLE_MS) return previous;
  samples.set(key, { at: now, bytes });
  return emaSpeed(previous, last, bytes, now);
}

/** Drop the oldest finished uploads beyond the cap. Ties on `completedAt` break on list position (oldest first), so a burst never evicts the newest rows. */
function capHistory() {
  const done = state.transfers
    .map((transfer, index) => ({ transfer, index }))
    .filter(({ transfer }) => transfer.phase === 'done')
    .sort((a, b) => (a.transfer.completedAt ?? 0) - (b.transfer.completedAt ?? 0) || a.index - b.index);
  const overflow = done.length - COMPLETED_HISTORY_CAP;
  if (overflow <= 0) return;
  const oldest = new Set(done.slice(0, overflow).map(({ transfer }) => transfer.key));
  set({ transfers: state.transfers.filter((transfer) => !oldest.has(transfer.key)) });
}

export function removeTransfer(key: string) {
  samples.delete(key);
  set({ transfers: state.transfers.filter((transfer) => transfer.key !== key) });
}

/** Drop every upload that is neither running nor paused (done, failed, cancelled). */
export function clearFinished() {
  for (const transfer of state.transfers) {
    if (transfer.upload.isRunning || transfer.phase === 'paused') continue;
    samples.delete(transfer.key);
  }
  set({ transfers: state.transfers.filter((transfer) => transfer.upload.isRunning || transfer.phase === 'paused') });
}

/** Drop only the finished-OK history; failed uploads stay in the 正在上传 tab until they are removed individually. */
export function clearCompletedUploads() {
  set({ transfers: state.transfers.filter((transfer) => transfer.phase !== 'done') });
}

export function activeTransferCount(transfers: Transfer[]): number {
  return transfers.filter((transfer) => transfer.upload.isRunning || transfer.phase === 'paused').length;
}

export function pauseTransfer(key: string) {
  state.transfers.find((transfer) => transfer.key === key)?.upload.pause();
}

function fail(key: string, error: unknown) {
  if (error instanceof UploadAbort) return;
  samples.delete(key);
  patch(key, { error: errorMessage(error), bytesPerSec: 0, retryable: !terminalUpload(error) });
}

function launch(transfer: Transfer, run: Promise<UploadReceipt>): Promise<UploadReceipt> {
  patch(transfer.key, { error: null, retryable: true });
  run.then(
    (receipt) => transfer.finish?.(receipt),
    (error: unknown) => fail(transfer.key, error)
  );
  return run;
}

export function resumeTransfer(key: string): Promise<UploadReceipt> {
  const transfer = state.transfers.find((item) => item.key === key);
  if (!transfer) return Promise.reject(new Error('unknown transfer'));
  return launch(transfer, transfer.upload.resume());
}

/** Start a failed transfer over from the server's `missing_ranges`; only the lost parts are re-sent. */
export function retryTransfer(key: string): Promise<UploadReceipt> {
  const transfer = state.transfers.find((item) => item.key === key);
  if (!transfer || transfer.phase !== 'error' || !transfer.retryable) return Promise.reject(new Error('upload is not retryable'));
  return launch(transfer, transfer.upload.start());
}

export async function cancelTransfer(key: string): Promise<void> {
  const transfer = state.transfers.find((item) => item.key === key);
  if (!transfer) return;
  await transfer.upload.cancel();
  removeTransfer(key);
}

export interface EnqueueOptions extends UploadOptions {
  name?: string;
  /** Drive of the target folder, so 「定位所在目录」 can restore the exact workspace. */
  driveId?: string | null;
  /** Fires once when the server receipt lands, including after a pause → resume cycle. */
  onDone?: (receipt: UploadReceipt) => void;
}

/** Register a resumable upload in the global transfer center and start it. Resolves with the receipt. */
export function enqueue(options: EnqueueOptions): Promise<UploadReceipt> {
  const folderId = options.folderId ?? null;
  const driveId = options.driveId ?? null;
  const upload = new ResumableUpload({
    ...options,
    onProgress: (progress) => {
      options.onProgress?.(progress);
      const changes: Partial<Transfer> = { phase: progress.phase, fraction: progress.fraction, confirmedBytes: progress.confirmed };
      if (progress.phase === 'uploading') {
        const current = state.transfers.find((transfer) => transfer.key === upload.key);
        changes.bytesPerSec = sample(upload.key, progress.confirmed + progress.sending, current?.bytesPerSec ?? 0);
      } else {
        samples.delete(upload.key);
        changes.bytesPerSec = 0;
      }
      patch(upload.key, changes);
    }
  });
  const transfer: Transfer = {
    key: upload.key,
    name: options.name ?? options.file.name,
    size: options.file.size,
    phase: 'idle',
    fraction: 0,
    error: null,
    upload,
    folderId,
    driveId,
    startedAt: Date.now(),
    completedAt: null,
    bytesPerSec: 0,
    confirmedBytes: 0,
    targetFileId: null,
    retryable: true
  };
  const settle = (receipt: UploadReceipt) => {
    samples.delete(upload.key);
    patch(upload.key, {
      phase: 'done',
      fraction: 1,
      error: null,
      bytesPerSec: 0,
      confirmedBytes: upload.file.size,
      completedAt: Date.now(),
      targetFileId: receipt.file?.id ?? null,
      folderId: receipt.file?.folder_id ?? receipt.file?.parent_id ?? folderId,
      driveId: receipt.file?.drive_id ?? driveId
    });
    options.onDone?.(receipt);
    capHistory();
  };
  transfer.finish = settle;
  set({ transfers: [...state.transfers, transfer] });
  const run = upload.start().then(
    (result) => {
      settle(result);
      return result;
    },
    (error: unknown) => {
      fail(upload.key, error);
      throw error;
    }
  );
  // The transfer center owns progress; a rejected pause/cancel must never surface as an unhandled rejection.
  run.catch(() => undefined);
  return run;
}

/** Test helper. */
export function __resetUploads(): void {
  samples.clear();
  state = { transfers: [] };
  listeners.clear();
}
