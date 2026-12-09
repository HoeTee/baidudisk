/**
 * jsdom lacks a real XMLHttpRequest and its AbortSignal lives in another realm
 * than Node's Request; the upload transport uses both. These stubs route every
 * part PUT through the test's `fetch` mock so the wire calls stay observable.
 */
export interface RecordedCall {
  method: string;
  path: string;
  body: unknown;
  headers: Record<string, string>;
}

export async function readInitBody(init: RequestInit | undefined): Promise<unknown> {
  if (!init?.body) return null;
  if (typeof init.body === 'string') return JSON.parse(init.body);
  return { bytes: (init.body as Blob).size };
}

export class FakeRequest {
  method: string;
  url: string;
  headers: Headers;
  signal: AbortSignal | null;
  constructor(url: string, init: RequestInit = {}) {
    this.method = init.method ?? 'GET';
    this.url = url;
    this.headers = new Headers(init.headers);
    this.signal = init.signal ?? new AbortController().signal;
  }
}

export class FakeXHR {
  upload: { onprogress: ((event: { lengthComputable: boolean; total: number; loaded: number }) => void) | null; onload: (() => void) | null } = {
    onprogress: null,
    onload: null
  };
  onload: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onabort: (() => void) | null = null;
  status = 0;
  responseText = '';
  responseHeaders: Record<string, string> = {};
  private method = 'GET';
  private url = '';
  private headers: Record<string, string> = {};
  open(method: string, url: string) {
    this.method = method;
    this.url = url;
  }
  setRequestHeader(name: string, value: string) {
    this.headers[name] = value;
  }
  getResponseHeader(name: string) {
    return this.responseHeaders[name] ?? null;
  }
  abort() {
    this.onabort?.();
  }
  async send(body: Blob | null) {
    const bytes = body ? await body.arrayBuffer() : null;
    const response = await fetch(this.url, {
      method: this.method,
      headers: this.headers,
      body: bytes ? new Blob([bytes], { type: 'application/octet-stream' }) : undefined
    });
    this.status = response.status;
    this.responseText = await response.text();
    this.responseHeaders = Object.fromEntries(response.headers.entries());
    this.upload.onload?.();
    this.onload?.();
  }
}
