import { expect, vi } from 'vitest';
import type { UploadReceipt, UploadStatus } from '../api/uploads';
import { enqueue, getUploads, type EnqueueOptions } from '../state/uploads';

/**
 * Transfer-center test rig: routes the resumable-upload wire (session
 * create/status, complete, cancel) through a recorded fetch mock and hands the
 * upload a transport whose part PUT hangs until the test acknowledges it — so
 * pause / resume / cancel / retry can be driven deterministically.
 */
export const UPLOAD_ID = 'upload-1';
export const TARGET = { folderId: 'folder-1', driveId: 'drive-1', fileId: 'file-1' } as const;

export interface StubCall {
  method: string;
  path: string;
  body: unknown;
}

export function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

export function uploadSession(sizeBytes = 5): UploadStatus {
  return {
    id: UPLOAD_ID,
    state: 'uploading',
    part_size: 4 * 1024 * 1024,
    size_bytes: sizeBytes,
    sha256: '',
    expires_at: '2099-01-01T00:00:00Z',
    parts: [],
    missing_ranges: sizeBytes === 0 ? [] : [{ first: 0, last: 0 }],
    confirmed_bytes: 0
  };
}

export function uploadReceipt(name = 'a.txt'): UploadReceipt {
  return {
    file: {
      id: TARGET.fileId,
      drive_id: TARGET.driveId,
      owner_id: 'u1',
      name,
      created_at: '2026-12-08T00:00:00Z',
      modified_at: '2026-12-08T00:00:00Z',
      parent_id: TARGET.folderId,
      folder_id: TARGET.folderId,
      size: 5,
      type: 'file',
      category: 'Text',
      etag: '"e1"',
      is_shared: false,
      is_favorite: false
    },
    version_id: 'v1',
    size_bytes: 5,
    sha256: ''
  };
}

export function stubUploadApi(options: { receipt?: UploadReceipt } = {}) {
  const calls: StubCall[] = [];
  const receipt = options.receipt ?? uploadReceipt();
  const fn = vi.fn(async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
    const method = init.method ?? 'GET';
    const body = typeof init.body === 'string' ? (JSON.parse(init.body) as { size_bytes?: number }) : null;
    calls.push({ method, path: url, body });
    if (method === 'POST' && url === '/api/web/uploads') return json(uploadSession(body?.size_bytes ?? 5), 201);
    if (method === 'GET' && url === `/api/web/uploads/${UPLOAD_ID}`) return json(uploadSession());
    if (method === 'POST' && url === `/api/web/uploads/${UPLOAD_ID}/complete`) return json(receipt);
    if (method === 'DELETE') return new Response(null, { status: 204 });
    return json({ error_type: 'not_found', message: `unexpected ${method} ${url}` }, 404);
  });
  vi.stubGlobal('fetch', fn);
  return { calls, fetch: fn, receipt };
}

export interface HangingPart {
  index: number;
  size: number;
  sha256: string;
  resolve: (response: Response) => void;
  reject: (error: unknown) => void;
  progress: (fraction: number) => void;
}

export function hangingTransport() {
  const parts: HangingPart[] = [];
  const transport: NonNullable<EnqueueOptions['transport']> = (url, init, onProgress) =>
    new Promise<Response>((resolve, reject) => {
      const signal = init.signal;
      parts.push({
        index: Number(url.split('/').at(-1)),
        size: (init.body as Blob).size,
        sha256: new Headers(init.headers).get('X-Part-SHA256') ?? '',
        resolve,
        reject,
        progress: onProgress
      });
      signal?.addEventListener('abort', () => reject(signal.reason), { once: true });
    });
  const last = (): HangingPart => {
    const part = parts.at(-1);
    if (!part) throw new Error('no part PUT in flight');
    return part;
  };
  return {
    transport,
    parts,
    progress: (fraction: number) => last().progress(fraction),
    /** Acknowledge the in-flight part exactly as the server would, so the loop moves on to POST …/complete. */
    ackPart: () => {
      const part = last();
      part.resolve(json({ index: part.index, size_bytes: part.size, sha256: part.sha256 }));
    },
    fail: (error: unknown) => last().reject(error)
  };
}

/** Enqueue a 5-byte file through the hanging transport and wait until its part PUT is in flight. */
export async function startHangingUpload(transport: NonNullable<EnqueueOptions['transport']>, name = 'a.txt') {
  const run = enqueue({ file: new File(['hello'], name, { type: 'text/plain' }), folderId: TARGET.folderId, driveId: TARGET.driveId, name, transport }).catch(() => undefined);
  await vi.waitFor(() => expect(getUploads().transfers.at(-1)?.phase).toBe('uploading'));
  const key = getUploads().transfers.at(-1)!.key;
  return { run, key, transfer: () => getUploads().transfers.find((item) => item.key === key)! };
}

export function transferByKey(key: string) {
  const transfer = getUploads().transfers.find((item) => item.key === key);
  if (!transfer) throw new Error(`no transfer ${key}`);
  return transfer;
}
