import { ApiError, buildHeaders, parseError, uuid } from './client';
import type { ServerConfig } from './types';

export const ARCHIVES_PATH = '/api/web/archives';
export const DOWNLOADS_PATH = '/api/web/downloads';

export type ArchiveState = 'queued' | 'preparing' | 'ready' | 'failed' | 'expired';

export interface ArchiveStatus {
  id: string;
  state: ArchiveState;
  expires_at: string;
  size_bytes?: number;
  etag?: string;
  download_url?: string;
  error_type?: string;
}

export interface ArchiveSelection {
  file_ids?: string[];
  folder_ids?: string[];
}

export interface DownloadIntent {
  id: string;
  url: string;
  expires_at: string;
}

function sleep(ms: number, signal: AbortSignal | undefined): Promise<void> {
  if (!signal) {
    return new Promise((resolve) => setTimeout(resolve, ms));
  }
  signal.throwIfAborted();
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', abort);
      resolve();
    }, ms);
    const abort = () => {
      clearTimeout(timer);
      reject(signal.reason);
    };
    signal.addEventListener('abort', abort, { once: true });
  });
}

function retryMs(response: Response): number {
  const value = response.headers.get('Retry-After');
  if (!value) return 0;
  const seconds = /^\d+$/.test(value) ? Number(value) : (Date.parse(value) - Date.now()) / 1000;
  return Math.max(500, Number.isFinite(seconds) ? seconds * 1000 : 0);
}

export interface ArchiveOptions {
  /** `?share=<link id>` — selects one entry of a visitor's multi-link ring. */
  share?: string;
}

function archiveQuery(path: string, share: string | undefined): string {
  return share ? `${path}?${new URLSearchParams({ share }).toString()}` : path;
}

/** POST /api/web/archives — queue a ZIP of the selection. Idempotent per key. */
export function createArchive(selection: ArchiveSelection, key = uuid(), signal?: AbortSignal, options: ArchiveOptions = {}) {
  return fetch(archiveQuery(ARCHIVES_PATH, options.share), {
    method: 'POST',
    headers: buildHeaders('POST', JSON.stringify(selection), { 'Idempotency-Key': key }),
    credentials: 'include',
    body: JSON.stringify({ file_ids: selection.file_ids ?? [], folder_ids: selection.folder_ids ?? [] }),
    signal
  }).then(async (response) => {
    if (!response.ok) throw await parseError(response, ARCHIVES_PATH);
    return (await response.json()) as ArchiveStatus;
  });
}

/** GET /api/web/archives/{id} */
export function getArchive(id: string, signal?: AbortSignal, options: ArchiveOptions = {}) {
  return fetch(archiveQuery(`${ARCHIVES_PATH}/${encodeURIComponent(id)}`, options.share), {
    credentials: 'include',
    cache: 'no-store',
    signal
  }).then(async (response) => {
    if (!response.ok) throw await parseError(response, `${ARCHIVES_PATH}/${id}`);
    return { status: (await response.json()) as ArchiveStatus, retryMs: retryMs(response), pending: response.status === 202 };
  });
}

/** Native ZIP download URL. */
export function archiveContentUrl(id: string, share?: string) {
  return archiveQuery(`${ARCHIVES_PATH}/${encodeURIComponent(id)}/content`, share);
}

/** POST /api/web/downloads — mint a one-shot download intent (when download_intents is on). */
export function mintDownloadIntent(target: { file_id: string } | { archive_id: string }, key = uuid(), signal?: AbortSignal) {
  return fetch(DOWNLOADS_PATH, {
    method: 'POST',
    headers: buildHeaders('POST', JSON.stringify(target), { 'Idempotency-Key': key }),
    credentials: 'include',
    body: JSON.stringify(target),
    signal
  }).then(async (response) => {
    if (!response.ok) throw await parseError(response, DOWNLOADS_PATH);
    return (await response.json()) as DownloadIntent;
  });
}

export interface PreparedArchive {
  archive: ArchiveStatus;
  /** Same-origin URL to navigate to for the native download. */
  url: string;
}

/** Create + poll until ready, then hand back a native download URL. */
export async function prepareArchive(
  selection: ArchiveSelection,
  config: Pick<ServerConfig, 'features'>,
  signal?: AbortSignal,
  onStatus?: (status: ArchiveStatus) => void,
  options: ArchiveOptions = {}
): Promise<PreparedArchive> {
  const key = uuid();
  let status = await createArchive(selection, key, signal, options);
  onStatus?.(status);
  for (;;) {
    signal?.throwIfAborted();
    if (status.state === 'expired' || Date.parse(status.expires_at) <= Date.now()) {
      throw new ApiError(410, 'archive_expired', ARCHIVES_PATH, 'Archive expired. Request a new archive.');
    }
    switch (status.state) {
      case 'ready': {
        const expected = archiveContentUrl(status.id, options.share);
        if (status.download_url && status.download_url !== expected) {
          throw new ApiError(502, 'invalid_transfer_response', expected, 'Archive download URL mismatch');
        }
        if (config.features.download_intents === true) {
          const intent = await mintDownloadIntent({ archive_id: status.id }, uuid(), signal);
          return { archive: status, url: intent.url };
        }
        return { archive: status, url: expected };
      }
      case 'failed':
        throw new ApiError(409, status.error_type ?? 'archive_failed', ARCHIVES_PATH, 'Archive failed');
      case 'queued':
      case 'preparing': {
        const next = await getArchive(status.id, signal, options);
        status = next.status;
        onStatus?.(status);
        if (status.state === 'queued' || status.state === 'preparing') await sleep(next.retryMs, signal);
        break;
      }
      default:
        throw new ApiError(502, 'invalid_transfer_response', ARCHIVES_PATH, 'Unknown archive state');
    }
  }
}

/** Fire a native browser download (navigation, not fetch, so cookies + Range work). */
export function startNativeDownload(url: string, name?: string) {
  const link = document.createElement('a');
  link.href = url;
  if (name) link.download = name;
  link.rel = 'noopener';
  document.body.append(link);
  link.click();
  link.remove();
}
