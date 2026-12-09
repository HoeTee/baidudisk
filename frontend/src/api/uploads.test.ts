import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from './client';
import { sha256Hex } from './sha256';
import { ResumableUpload, UploadAbort, memoryBackedPart, type PartTransport, type UploadStatus } from './uploads';

const UPLOAD_ID = '11111111-1111-4111-8111-111111111111';
const FILE_ID = '22222222-2222-4222-8222-222222222222';
const VERSION_ID = '33333333-3333-4333-8333-333333333333';
const PART_SIZE = 4;
const BYTES = new Uint8Array([0, 1, 2, 3, 4, 5, 6, 7, 8, 9]);

function fileOf(bytes: Uint8Array, name = 'report.bin'): File {
  return new File([bytes.slice().buffer], name, { type: 'application/octet-stream' });
}

function statusOf(overrides: Partial<UploadStatus> = {}): UploadStatus {
  return {
    id: UPLOAD_ID,
    state: 'uploading',
    part_size: PART_SIZE,
    size_bytes: BYTES.length,
    sha256: '',
    expires_at: new Date(Date.now() + 3600_000).toISOString(),
    parts: [],
    missing_ranges: [{ first: 0, last: 2 }],
    confirmed_bytes: 0,
    ...overrides
  };
}

interface Call {
  method: string;
  url: string;
  init: RequestInit | undefined;
}

function jsonRouter(routes: Record<string, () => Response | Promise<Response>>) {
  const calls: Call[] = [];
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
    const method = (init?.method ?? 'GET').toUpperCase();
    calls.push({ method, url, init });
    const handler = routes[`${method} ${url}`];
    if (!handler) throw new Error(`unexpected request ${method} ${url}`);
    return handler();
  });
  return { fetchMock, calls };
}

const receipt = {
  file: { id: FILE_ID, name: 'report.bin', folder_id: 'folder', size: BYTES.length, mime_type: 'application/octet-stream', created_at: '', modified_at: '' },
  version_id: VERSION_ID,
  size_bytes: BYTES.length,
  sha256: ''
};

/** A transport that reads "disk-backed" bodies from offset 0 — the WebKit WinCairo bug. */
function webkitTransport(record: { bodies: Blob[]; indexes: number[] }, hooks: { beforePut?: (index: number, signal: AbortSignal) => void } = {}): PartTransport {
  return async (_url, init, _onProgress) => {
    const index = Number(/\/parts\/(\d+)$/.exec(_url)?.[1]);
    const body = init.body as Blob & { diskBacked?: boolean };
    record.indexes.push(index);
    record.bodies.push(body);
    hooks.beforePut?.(index, init.signal as AbortSignal);
    if ((init.signal as AbortSignal).aborted) throw (init.signal as AbortSignal).reason;
    const bytes = new Uint8Array(await body.arrayBuffer());
    const sent = body.diskBacked ? bytes.slice(0, Math.min(PART_SIZE, bytes.length)) : bytes;
    const expected = BYTES.slice(index * PART_SIZE, (index + 1) * PART_SIZE);
    const ok = sent.length === expected.length && sent.every((b, i) => b === expected[i]);
    if (!ok) return new Response(JSON.stringify({ error_type: 'invalid_request', message: 'digest mismatch' }), { status: 400 });
    return new Response(JSON.stringify({ index, size_bytes: sent.length, sha256: await sha256Hex(sent) }), { status: 200 });
  };
}

interface WireRecord {
  bodies: (Blob & { diskBacked?: boolean })[];
  indexes: number[];
}

const wireRecord = (): WireRecord => ({ bodies: [], indexes: [] });

describe('memoryBackedPart (WebKit File.slice XHR fix)', () => {
  it('copies the slice through an ArrayBuffer so the PUT body is memory-backed', async () => {
    const file = fileOf(BYTES);
    const rawSlice = file.slice(PART_SIZE, 2 * PART_SIZE);
    const part = await memoryBackedPart(file, PART_SIZE, 2 * PART_SIZE);
    expect(part).toBeInstanceOf(Blob);
    expect(part).not.toBe(rawSlice);
    expect(part.type).toBe('application/octet-stream');
    expect(part.size).toBe(PART_SIZE);
    expect([...new Uint8Array(await part.arrayBuffer())]).toEqual([4, 5, 6, 7]);
  });
});

describe('ResumableUpload', () => {
  beforeEach(() => {
    document.cookie = 'oxicloud_csrf=csrf-token-0123456789abcdef0123456789abcdef; path=/';
  });

  afterEach(() => {
    document.cookie = 'oxicloud_csrf=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/';
    vi.restoreAllMocks();
  });

  it('uploads every part memory-backed and completes with an EMPTY body', async () => {
    const file = fileOf(BYTES);
    // Simulate the disk-backed slice: the raw File.slice() result is marked so the
    // transport reads it from offset 0 (the bug). A memory-backed copy is not marked.
    const originalSlice = file.slice.bind(file);
    file.slice = ((start?: number, end?: number, type?: string) => {
      const blob = originalSlice(start, end, type) as Blob & { diskBacked?: boolean };
      blob.diskBacked = true;
      return blob;
    }) as File['slice'];

    const { fetchMock, calls } = jsonRouter({
      [`POST /api/web/uploads`]: () => new Response(JSON.stringify(statusOf()), { status: 201 }),
      [`POST /api/web/uploads/${UPLOAD_ID}/complete`]: () => new Response(JSON.stringify(receipt), { status: 200 })
    });
    vi.stubGlobal('fetch', fetchMock);
    try {
      const record = wireRecord();
      const phases: string[] = [];
      const upload = new ResumableUpload({
        file,
        folderId: 'folder',
        transport: webkitTransport(record),
        onProgress: (p) => phases.push(p.phase)
      });
      const result = await upload.start();

      expect(result.version_id).toBe(VERSION_ID);
      expect(record.indexes).toEqual([0, 1, 2]);
      expect(record.bodies.every((b) => b.diskBacked !== true)).toBe(true);
      expect(record.bodies.map((b) => b.size)).toEqual([4, 4, 2]);
      expect(upload.phase).toBe('done');
      expect(phases).toContain('uploading');
      expect(phases).toContain('completing');

      const create = calls.find((c) => c.method === 'POST' && c.url === '/api/web/uploads')!;
      expect(create.init?.headers).toBeInstanceOf(Headers);
      const headers = create.init!.headers as Headers;
      expect(headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
      expect(headers.get('X-CSRF-Token')).toBe('csrf-token-0123456789abcdef0123456789abcdef');
      expect(headers.get('Content-Type')).toBe('application/json');
      expect(JSON.parse(String(create.init?.body))).toMatchObject({
        folder_id: 'folder',
        name: 'report.bin',
        size_bytes: 10,
        conflict: 'keep_both'
      });

      const complete = calls.find((c) => c.url.endsWith('/complete'))!;
      expect(complete.method).toBe('POST');
      expect(complete.init?.body).toBeUndefined();
      expect((complete.init!.headers as Headers).get('Idempotency-Key')).toBe(UPLOAD_ID);
      expect((complete.init!.headers as Headers).has('Content-Type')).toBe(false);
      expect(calls.every((c) => c.init?.credentials === 'include')).toBe(true);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('pauses mid-part, keeps acknowledged bytes, and resumes only the missing parts', async () => {
    const file = fileOf(BYTES);
    let acked = 0;
    const { fetchMock, calls } = jsonRouter({
      [`POST /api/web/uploads`]: () => new Response(JSON.stringify(statusOf()), { status: 201 }),
      [`GET /api/web/uploads/${UPLOAD_ID}`]: () =>
        new Response(
          JSON.stringify(
            statusOf({
              confirmed_bytes: acked,
              missing_ranges: acked === PART_SIZE ? [{ first: 1, last: 2 }] : [{ first: 0, last: 2 }]
            })
          ),
          { status: 200 }
        ),
      [`POST /api/web/uploads/${UPLOAD_ID}/complete`]: () => new Response(JSON.stringify(receipt), { status: 200 })
    });
    vi.stubGlobal('fetch', fetchMock);
    try {
      const record = wireRecord();
      let upload!: ResumableUpload;
      let pausedOnce = false;
      const transport = webkitTransport(record, {
        beforePut: (index) => {
          if (index === 1 && !pausedOnce) {
            pausedOnce = true;
            upload.pause();
          }
        }
      });
      upload = new ResumableUpload({ file, folderId: 'folder', transport });
      // Part 1 is aborted before it is sent; the pause surfaces as a rejection.
      await expect(upload.start()).rejects.toBeInstanceOf(UploadAbort);
      expect(upload.phase).toBe('paused');
      expect(record.indexes).toEqual([0, 1]);
      acked = PART_SIZE;
      expect(calls.filter((c) => c.method === 'POST' && c.url === '/api/web/uploads')).toHaveLength(1);

      const result = await upload.resume();
      expect(result.version_id).toBe(VERSION_ID);
      // Index 1 appears twice (aborted attempt + resumed attempt); index 0 is never re-sent.
      expect(record.indexes).toEqual([0, 1, 1, 2]);
      expect(upload.confirmed).toBe(BYTES.length);
      expect(upload.phase).toBe('done');
      // Resume re-inspects status instead of creating a second session.
      expect(calls.filter((c) => c.method === 'GET' && c.url === `/api/web/uploads/${UPLOAD_ID}`)).toHaveLength(1);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('cancel aborts the run and deletes the server-side session', async () => {
    const file = fileOf(BYTES);
    const { fetchMock, calls } = jsonRouter({
      [`POST /api/web/uploads`]: () => new Response(JSON.stringify(statusOf()), { status: 201 }),
      [`DELETE /api/web/uploads/${UPLOAD_ID}`]: () => new Response(null, { status: 204 })
    });
    vi.stubGlobal('fetch', fetchMock);
    try {
      let upload!: ResumableUpload;
      let pausedOnce = false;
      const transport = webkitTransport(wireRecord(), {
        beforePut: () => {
          if (!pausedOnce) {
            pausedOnce = true;
            upload.pause();
          }
        }
      });
      upload = new ResumableUpload({ file, folderId: 'folder', transport });
      await expect(upload.start()).rejects.toBeInstanceOf(UploadAbort);
      expect(upload.phase).toBe('paused');
      await upload.cancel();
      expect(upload.phase).toBe('cancelled');
      expect(calls.some((c) => c.method === 'DELETE' && c.url === `/api/web/uploads/${UPLOAD_ID}`)).toBe(true);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('surfaces an expired session as a terminal ApiError', async () => {
    const file = fileOf(BYTES);
    const { fetchMock } = jsonRouter({
      [`POST /api/web/uploads`]: () =>
        new Response(JSON.stringify(statusOf({ state: 'expired' })), { status: 200 })
    });
    vi.stubGlobal('fetch', fetchMock);
    try {
      const upload = new ResumableUpload({ file, folderId: 'folder', transport: webkitTransport(wireRecord()) });
      await expect(upload.start()).rejects.toMatchObject({ name: 'ApiError', status: 410, errorType: 'upload_expired' });
      expect(upload.phase).toBe('error');
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('surfaces the server rejecting the declaration (e.g. digest mismatch)', async () => {
    const file = fileOf(BYTES);
    const upload = new ResumableUpload({
      file,
      folderId: 'folder',
      digest: 'not-the-file-digest',
      transport: webkitTransport(wireRecord())
    });
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ error_type: 'invalid_request', message: 'sha256 mismatch' }), { status: 400 })));
    try {
      await expect(upload.start()).rejects.toMatchObject({ status: 400, errorType: 'invalid_request' });
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('throws ApiError for a non-JSON failure envelope', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response('Bad Gateway', { status: 502 })));
    try {
      const upload = new ResumableUpload({ file: fileOf(BYTES), folderId: 'folder', transport: webkitTransport(wireRecord()) });
      await expect(upload.start()).rejects.toBeInstanceOf(ApiError);
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
