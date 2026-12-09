import { ApiError, apiDelete, apiGet, buildHeaders, parseError, uuid } from './client';
import { sha256Hex, sha256HexStream } from './sha256';
import type { Item } from './types';

export const UPLOADS_PATH = '/api/web/uploads';

export type ConflictPolicy =
  | { conflict: 'fail' | 'keep_both' }
  | { conflict: 'replace'; file_id: string; base_version: string };

export interface UploadInput {
  folder_id: string;
  name: string;
  size_bytes: number;
  sha256: string;
}

export interface UploadPart {
  index: number;
  size_bytes: number;
  sha256: string;
}

export interface UploadReceipt {
  file: Item;
  version_id: string;
  size_bytes: number;
  sha256: string;
}

export interface UploadStatus {
  id: string;
  state: 'uploading' | 'committing' | 'committed' | 'cancelled' | 'expired';
  part_size: number;
  size_bytes: number;
  sha256: string;
  expires_at: string;
  parts: UploadPart[];
  missing_ranges: { first: number; last: number }[];
  confirmed_bytes: number;
  receipt?: UploadReceipt;
}

export type UploadPhase =
  | 'idle'
  | 'hashing'
  | 'creating'
  | 'uploading'
  | 'completing'
  | 'done'
  | 'paused'
  | 'cancelled'
  | 'error';

export interface UploadProgress {
  phase: UploadPhase;
  /** Bytes the server has acknowledged. */
  confirmed: number;
  /** Bytes of the in-flight part already sent (not yet acknowledged). */
  sending: number;
  sizeBytes: number;
  fraction: number;
}

/** Distinguishes an intentional pause from a cancel; carried on `signal.reason`. */
export class UploadAbort extends Error {
  readonly kind: 'pause' | 'cancel';
  constructor(kind: 'pause' | 'cancel') {
    super(kind === 'pause' ? 'upload paused' : 'upload cancelled');
    this.name = 'UploadAbort';
    this.kind = kind;
  }
}

export function uploadPath(id?: string, suffix = ''): string {
  return `${UPLOADS_PATH}${id ? `/${encodeURIComponent(id)}` : ''}${suffix}`;
}

/** Wire adapter for part bodies. Defaults to XHR so upload progress events fire. */
export type PartTransport = (
  url: string,
  init: RequestInit,
  onProgress: (fraction: number) => void
) => Promise<Response>;

/** XHR adapter: fetch has no upload-progress events. Sends cookies + CSRF. */
export const xhrPartTransport: PartTransport = (url, init, onProgress) =>
  new Promise<Response>((resolve, reject) => {
    const request = new Request(url, init);
    const xhr = new XMLHttpRequest();
    xhr.open(request.method, request.url);
    xhr.withCredentials = true;
    request.headers.forEach((value, name) => xhr.setRequestHeader(name, value));
    const SEND_STALL_MS = 30_000;
    const RESPONSE_MS = 60_000;
    let watchdog: ReturnType<typeof setTimeout> | undefined;
    const cleanup = () => {
      clearTimeout(watchdog);
      request.signal.removeEventListener('abort', abort);
    };
    const abort = () => xhr.abort();
    const arm = (ms: number) => {
      clearTimeout(watchdog);
      watchdog = setTimeout(abort, ms);
    };
    xhr.upload.onprogress = (event) => {
      onProgress(event.lengthComputable && event.total > 0 ? event.loaded / event.total : 0);
      arm(SEND_STALL_MS);
    };
    xhr.upload.onload = () => arm(RESPONSE_MS);
    xhr.onload = () => {
      cleanup();
      const headers = new Headers();
      for (const name of ['Content-Type', 'Retry-After']) {
        const value = xhr.getResponseHeader(name);
        if (value) headers.set(name, value);
      }
      resolve(
        new Response(xhr.status === 204 ? null : (xhr.responseText ?? ''), {
          status: xhr.status,
          headers
        })
      );
    };
    xhr.onerror = () => {
      cleanup();
      reject(new TypeError('upload failed: network error'));
    };
    xhr.onabort = () => {
      cleanup();
      reject(request.signal.aborted ? request.signal.reason : new DOMException('Upload stalled', 'TimeoutError'));
    };
    if (request.signal.aborted) {
      reject(request.signal.reason);
      return;
    }
    request.signal.addEventListener('abort', abort, { once: true });
    arm(SEND_STALL_MS);
    xhr.send((init.body as XMLHttpRequestBodyInit | null | undefined) ?? null);
  });

export interface UploadOptions {
  file: File;
  folderId: string;
  conflict?: ConflictPolicy;
  /** Pre-computed digest; when omitted the file is hashed first. */
  digest?: string;
  onProgress?: (progress: UploadProgress) => void;
  transport?: PartTransport;
  partTimeoutMs?: number;
}

class Retryable extends Error {
  constructor(
    readonly error: ApiError,
    readonly retryMs: number
  ) {
    super(error.message);
  }
}

function retryable(error: unknown): boolean {
  return (
    error instanceof Retryable ||
    error instanceof TypeError ||
    (error instanceof DOMException && error.name === 'TimeoutError') ||
    (error instanceof ApiError && error.errorType === 'parts_missing')
  );
}

function sleep(ms: number, signal: AbortSignal): Promise<void> {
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

async function retry<T>(run: () => Promise<T>, signal: AbortSignal): Promise<T> {
  for (let attempt = 0; ; attempt++) {
    signal.throwIfAborted();
    try {
      return await run();
    } catch (error) {
      if (!retryable(error) || attempt === 3 || signal.aborted) {
        throw error instanceof Retryable ? error.error : error;
      }
      await sleep(Math.max(750 * 2 ** attempt, error instanceof Retryable ? error.retryMs : 0), signal);
    }
  }
}

function retryAfterMs(response: Response): number {
  const value = response.headers.get('Retry-After');
  if (!value) return 0;
  const seconds = /^\d+$/.test(value) ? Number(value) : (Date.parse(value) - Date.now()) / 1000;
  return Math.max(500, Number.isFinite(seconds) ? seconds * 1000 : 0);
}

/** Per-part stall timeout where `AbortSignal.timeout` + `.any` exist (Safari ≥ 17.4); otherwise the caller's signal. */
function withPartTimeout(signal: AbortSignal, ms: number): AbortSignal {
  if (typeof AbortSignal.timeout !== 'function' || typeof AbortSignal.any !== 'function') return signal;
  return AbortSignal.any([signal, AbortSignal.timeout(ms)]);
}

/** Materialize a File slice into a memory-backed Blob before it reaches XHR.
 * WebKit's WinCairo/curl XHR backend drops non-zero byte offsets on disk-backed
 * File.slice() blobs, so part index >= 1 uploads the wrong bytes and the server
 * rejects the digest. Copying through an ArrayBuffer leaves the disk path. */
export async function memoryBackedPart(file: Blob, start: number, end: number): Promise<Blob> {
  const rawPart = file.slice(start, end);
  return new Blob([await rawPart.arrayBuffer()], { type: 'application/octet-stream' });
}

interface WireReply<T> {
  body: T;
  pending: boolean;
  retryMs: number;
}

/**
 * Go `resumable-v1` chunked upload with active pause / resume / cancel.
 *
 * The File stays in memory for the object's life; a resume re-reads the
 * server's `missing_ranges` and only re-sends parts the server does not have.
 */
export class ResumableUpload {
  readonly key: string;
  readonly file: File;
  private readonly folderId: string;
  private readonly conflict: ConflictPolicy;
  private digest: string | undefined;
  private readonly onProgress?: (progress: UploadProgress) => void;
  private readonly transport: PartTransport;
  private readonly partTimeoutMs: number;

  private controller: AbortController | undefined;
  id: string | undefined;
  phase: UploadPhase = 'idle';
  confirmed = 0;
  sending = 0;
  private run: Promise<UploadReceipt> | undefined;

  constructor(options: UploadOptions) {
    this.key = uuid();
    this.file = options.file;
    this.folderId = options.folderId;
    this.conflict = options.conflict ?? { conflict: 'keep_both' };
    this.digest = options.digest;
    this.onProgress = options.onProgress;
    this.transport = options.transport ?? xhrPartTransport;
    this.partTimeoutMs = options.partTimeoutMs ?? 125_000;
  }

  get isRunning(): boolean {
    return ['hashing', 'creating', 'uploading', 'completing'].includes(this.phase);
  }

  private emit() {
    this.onProgress?.({
      phase: this.phase,
      confirmed: this.confirmed,
      sending: this.sending,
      sizeBytes: this.file.size,
      fraction:
        this.file.size === 0
          ? this.phase === 'done'
            ? 1
            : 0
          : (this.confirmed + this.sending) / this.file.size
    });
  }

  private setPhase(phase: UploadPhase) {
    this.phase = phase;
    this.emit();
  }

  /** Start (or continue) the transfer. Resolves with the server receipt. */
  start(): Promise<UploadReceipt> {
    if (this.run && this.phase !== 'paused' && this.phase !== 'error') return this.run;
    this.controller = new AbortController();
    this.run = this.loop(this.controller.signal).catch((error: unknown) => {
      this.sending = 0;
      if (error instanceof UploadAbort) {
        this.setPhase(error.kind === 'pause' ? 'paused' : 'cancelled');
      } else {
        this.setPhase('error');
      }
      throw error;
    });
    return this.run;
  }

  /** Pause: aborts the in-flight part; the server keeps every acknowledged byte. */
  pause(): void {
    if (this.isRunning) this.controller?.abort(new UploadAbort('pause'));
  }

  /** Resume after a pause: re-inspects status and uploads only the missing parts. */
  resume(): Promise<UploadReceipt> {
    if (this.phase !== 'paused') return Promise.reject(new Error('upload is not paused'));
    return this.start();
  }

  /** Cancel: aborts and deletes the server-side session. */
  async cancel(): Promise<void> {
    const running = this.isRunning;
    this.controller?.abort(new UploadAbort('cancel'));
    if (running) await this.run?.catch(() => undefined);
    this.sending = 0;
    this.setPhase('cancelled');
    if (this.id) await apiDelete<void>(uploadPath(this.id)).catch(() => undefined);
  }

  private async wire<T>(
    path: string,
    init: { method: string; body?: BodyInit | null; headers?: HeadersInit; signal: AbortSignal }
  ): Promise<WireReply<T>> {
    const response = await fetch(path, {
      method: init.method,
      body: init.body ?? undefined,
      headers: buildHeaders(init.method, init.body ?? null, init.headers),
      credentials: 'include',
      cache: 'no-store',
      signal: init.signal
    });
    const retryMs = retryAfterMs(response);
    if (!response.ok) {
      const error = await parseError(response, path);
      if ([429, 503].includes(response.status)) throw new Retryable(error, retryMs);
      throw error;
    }
    const text = response.status === 204 ? '' : await response.text();
    return { body: (text ? JSON.parse(text) : undefined) as T, pending: response.status === 202, retryMs };
  }

  private readOrCreate(signal: AbortSignal): Promise<UploadStatus> {
    const sha256 = this.digest;
    return retry(async () => {
      const result = this.id
        ? await this.wire<UploadStatus>(uploadPath(this.id), { method: 'GET', signal })
        : await this.wire<UploadStatus>(uploadPath(), {
            method: 'POST',
            headers: { 'Idempotency-Key': this.key },
            body: JSON.stringify({
              folder_id: this.folderId,
              name: this.file.name,
              size_bytes: this.file.size,
              sha256,
              ...this.conflict
            }),
            signal
          });
      this.id = result.body.id;
      return result.body;
    }, signal);
  }

  private putPart(index: number, part: Blob, digest: string, signal: AbortSignal) {
    return retry(async () => {
      const path = uploadPath(this.id, `/parts/${index}`);
      const combined = withPartTimeout(signal, this.partTimeoutMs);
      const response = await this.transport(
        path,
        {
          method: 'PUT',
          body: part,
          headers: buildHeaders('PUT', part, {
            'Content-Type': 'application/octet-stream',
            'X-Part-SHA256': digest
          }),
          credentials: 'include',
          signal: combined
        },
        (fraction) => {
          this.sending = Math.round(fraction * part.size);
          this.emit();
        }
      );
      if (!response.ok) {
        const error = await parseError(response, path);
        if ([429, 503].includes(response.status)) throw new Retryable(error, retryAfterMs(response));
        throw error;
      }
      const ack = (await response.json()) as UploadPart;
      if (ack.index !== index || ack.size_bytes !== part.size || ack.sha256 !== digest) {
        throw new ApiError(502, 'invalid_transfer_response', path, 'Part acknowledgement did not match');
      }
      return ack;
    }, signal);
  }

  private async uploadParts(status: UploadStatus, signal: AbortSignal) {
    const { part_size: partSize, missing_ranges } = status;
    if (!partSize) throw new ApiError(502, 'invalid_transfer_response', UPLOADS_PATH, 'Missing part size');
    this.setPhase('uploading');
    for (const { first, last } of missing_ranges) {
      for (let index = first; index <= last; index++) {
        signal.throwIfAborted();
        const start = index * partSize;
        const part = await memoryBackedPart(this.file, start, Math.min(start + partSize, this.file.size));
        const digest = await sha256Hex(await part.arrayBuffer());
        signal.throwIfAborted();
        const ack = await this.putPart(index, part, digest, signal);
        this.confirmed += ack.size_bytes;
        this.sending = 0;
        this.emit();
      }
    }
  }

  private async loop(signal: AbortSignal): Promise<UploadReceipt> {
    this.setPhase('hashing');
    this.digest ??= await sha256HexStream(this.file, signal);
    signal.throwIfAborted();
    this.setPhase('creating');
    let status = await this.readOrCreate(signal);
    this.confirmed = status.confirmed_bytes;
    for (;;) {
      signal.throwIfAborted();
      switch (status.state) {
        case 'committed': {
          if (!status.receipt) throw new ApiError(502, 'invalid_transfer_response', UPLOADS_PATH, 'Missing receipt');
          this.confirmed = status.size_bytes;
          this.sending = 0;
          this.setPhase('done');
          return status.receipt;
        }
        case 'cancelled':
          throw new ApiError(409, 'upload_cancelled', uploadPath(this.id), 'Upload cancelled');
        case 'expired':
          throw new ApiError(410, 'upload_expired', uploadPath(this.id), 'Upload expired');
        case 'uploading':
          await this.uploadParts(status, signal);
          break;
        case 'committing':
          break;
        default:
          throw new ApiError(502, 'invalid_transfer_response', UPLOADS_PATH, 'Unknown upload state');
      }
      this.setPhase('completing');
      // The server rejects any body here: send none so Content-Length is 0.
      const result = await this.wire<UploadStatus | UploadReceipt>(uploadPath(this.id, '/complete'), {
        method: 'POST',
        headers: { 'Idempotency-Key': status.id },
        signal
      });
      if (!result.pending) {
        this.confirmed = this.file.size;
        this.sending = 0;
        this.setPhase('done');
        return result.body as UploadReceipt;
      }
      status = result.body as UploadStatus;
      await sleep(result.retryMs, signal);
    }
  }
}

/** Create an upload session without sending parts. */
export function createUpload(input: UploadInput & ConflictPolicy, key = uuid(), signal?: AbortSignal) {
  return fetch(uploadPath(), {
    method: 'POST',
    headers: buildHeaders('POST', JSON.stringify(input), { 'Idempotency-Key': key }),
    credentials: 'include',
    body: JSON.stringify(input),
    signal
  }).then(async (response) => {
    if (!response.ok) throw await parseError(response, uploadPath());
    return (await response.json()) as UploadStatus;
  });
}

/** GET /api/web/uploads/{id} — status / resume inspection. */
export function getUploadStatus(id: string, signal?: AbortSignal) {
  return apiGet<UploadStatus>(uploadPath(id), undefined, { signal, cache: 'no-store' });
}

/** Complete an upload session (empty body). Resolves with the receipt or the pending status. */
export async function completeUpload(id: string, signal?: AbortSignal) {
  const response = await fetch(uploadPath(id, '/complete'), {
    method: 'POST',
    headers: buildHeaders('POST', null, { 'Idempotency-Key': id }),
    credentials: 'include',
    signal
  });
  if (!response.ok) throw await parseError(response, uploadPath(id, '/complete'));
  return { pending: response.status === 202, body: (await response.json()) as UploadStatus | UploadReceipt };
}

/** DELETE /api/web/uploads/{id} — cancel. */
export function cancelUpload(id: string) {
  return apiDelete<void>(uploadPath(id));
}

export function terminalUpload(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    ['upload_expired', 'upload_cancelled', 'stale_version', 'name_conflict', 'not_found'].includes(error.errorType)
  );
}
