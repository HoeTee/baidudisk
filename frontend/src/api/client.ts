export const API_BASE = '/api';

const MUTATING = new Set(['POST', 'PUT', 'PATCH', 'DELETE']);

export class ApiError extends Error {
  readonly status: number;
  readonly errorType: string;
  readonly path: string;
  /** Raw error body when it was a JSON object (e.g. `{ requiresPassword: true }`). */
  readonly details: Record<string, unknown> | undefined;

  constructor(
    status: number,
    errorType: string,
    path: string,
    message: string,
    details?: Record<string, unknown>
  ) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.errorType = errorType;
    this.path = path;
    this.details = details;
  }

  get isUnauthenticated(): boolean {
    return this.status === 401;
  }
}

export function readCookie(name: string): string | undefined {
  const prefix = name + '=';
  for (const part of document.cookie.split(';')) {
    const value = part.trim();
    if (value.startsWith(prefix)) return decodeURIComponent(value.slice(prefix.length));
  }
  return undefined;
}

export function csrfToken(): string | undefined {
  return readCookie('oxicloud_csrf');
}

export function isMutating(method: string): boolean {
  return MUTATING.has(method.toUpperCase());
}

export type QueryValue = string | number | boolean | null | undefined;

export interface RequestOptions {
  method?: string;
  /** Plain objects are JSON-encoded; BodyInit values pass through untouched. */
  body?: unknown;
  headers?: HeadersInit;
  signal?: AbortSignal;
  /** Query parameters; null/undefined values are dropped. Any object shape is accepted. */
  query?: object;
  fetch?: typeof fetch;
  cache?: RequestCache;
  timeoutMs?: number;
}

export function withQuery(path: string, query?: object): string {
  if (!query) return path;
  const url = new URL(path, 'http://oxi.local');
  for (const [key, value] of Object.entries(query)) {
    if (value === undefined || value === null) continue;
    url.searchParams.set(key, String(value));
  }
  return url.pathname + url.search;
}

/** Build the request headers: JSON content type for object bodies plus CSRF on mutations. */
export function buildHeaders(method: string, body?: BodyInit | null, extra?: HeadersInit): Headers {
  const headers = new Headers(extra);
  if (body !== undefined && body !== null && !(body instanceof FormData) && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  if (isMutating(method) && !headers.has('X-CSRF-Token')) {
    const token = csrfToken();
    if (token) headers.set('X-CSRF-Token', token);
  }
  return headers;
}

export async function parseError(response: Response, path: string): Promise<ApiError> {
  let errorType = '';
  let message = '';
  let details: Record<string, unknown> | undefined;
  let text = '';
  try {
    text = await response.text();
  } catch {
    // Body unavailable: fall through to status-derived message.
  }
  if (text) {
    try {
      const data = JSON.parse(text) as unknown;
      if (data && typeof data === 'object' && !Array.isArray(data)) {
        const record = data as Record<string, unknown>;
        details = record;
        if (typeof record.error_type === 'string') errorType = record.error_type;
        else if (typeof record.error === 'string') errorType = record.error;
        if (typeof record.message === 'string') message = record.message;
        else if (typeof record.error === 'string') message = record.error;
      }
    } catch {
      // Not JSON: the raw text becomes the message.
    }
    if (!message) message = text.slice(0, 200);
  }
  if (!errorType) {
    errorType =
      response.status === 401
        ? 'unauthenticated'
        : response.status === 403
          ? 'forbidden'
          : response.status === 404
            ? 'not_found'
            : 'request_failed';
  }
  return new ApiError(
    response.status,
    errorType,
    path,
    message || response.statusText || 'Request failed',
    details
  );
}

export interface ApiResponse<T> {
  data: T;
  response: Response;
}

export function encodeBody(body: unknown): BodyInit | null | undefined {
  if (body === undefined || body === null) return body;
  if (typeof body === 'string' || isBodyInit(body)) return body;
  return JSON.stringify(body);
}

function isBodyInit(value: unknown): value is BodyInit {
  return (
    value instanceof ArrayBuffer ||
    ArrayBuffer.isView(value) ||
    value instanceof Blob ||
    value instanceof FormData ||
    value instanceof URLSearchParams ||
    value instanceof ReadableStream
  );
}

const AUTH_PATHS = new Set(['/api/setup', '/api/auth/login', '/api/auth/refresh', '/api/auth/logout']);

let unauthorizedHandler: ((error: ApiError) => void) | undefined;

/** Register the session layer's reaction to a 401 on a non-auth request (session expired). */
export function setUnauthorizedHandler(handler: ((error: ApiError) => void) | undefined): void {
  unauthorizedHandler = handler;
}

function reportUnauthorized(error: ApiError, path: string): void {
  if (error.status !== 401) return;
  const absolute = path.startsWith('/api') ? path : API_BASE + path;
  if (AUTH_PATHS.has(absolute) || absolute.startsWith('/api/s/')) return;
  unauthorizedHandler?.(error);
}

export function resolveUrl(path: string, query?: object): string {
  if (path.startsWith('http') || path.startsWith('/api/')) return withQuery(path, query);
  return API_BASE + withQuery(path, query);
}

/** Core request. Always sends cookies; mutations get CSRF automatically; non-2xx throws ApiError. */
export async function request<T>(path: string, options: RequestOptions = {}): Promise<ApiResponse<T>> {
  const method = (options.method ?? 'GET').toUpperCase();
  const url = resolveUrl(path, options.query);
  const body = encodeBody(options.body);
  const headers = buildHeaders(method, body, options.headers);
  const doFetch = options.fetch ?? fetch;
  let signal = options.signal;
  if (options.timeoutMs) {
    const timeout = AbortSignal.timeout(options.timeoutMs);
    signal =
      signal && typeof AbortSignal.any === 'function' ? AbortSignal.any([signal, timeout]) : (signal ?? timeout);
  }
  const response = await doFetch(url, {
    method,
    body: body ?? undefined,
    headers,
    credentials: 'include',
    signal,
    cache: options.cache
  });
  if (!response.ok) {
    const error = await parseError(response, path);
    reportUnauthorized(error, path);
    throw error;
  }
  if (response.status === 204) return { data: undefined as T, response };
  const text = await response.text();
  return { data: (text ? JSON.parse(text) : undefined) as T, response };
}

export async function apiGet<T>(path: string, query?: object, init?: RequestOptions) {
  return request<T>(path, { ...init, method: 'GET', query: query ?? init?.query });
}

export async function apiPost<T>(path: string, body?: unknown, init?: RequestOptions) {
  return request<T>(path, { ...init, method: 'POST', body: body as BodyInit });
}

export async function apiPut<T>(path: string, body?: unknown, init?: RequestOptions) {
  return request<T>(path, { ...init, method: 'PUT', body: body as BodyInit });
}

export async function apiPatch<T>(path: string, body?: unknown, init?: RequestOptions) {
  return request<T>(path, { ...init, method: 'PATCH', body: body as BodyInit });
}

export async function apiDelete<T>(path: string, init?: RequestOptions) {
  return request<T>(path, { ...init, method: 'DELETE' });
}

export function uuid(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') return crypto.randomUUID();
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  bytes[6] = ((bytes[6] ?? 0) & 0x0f) | 0x40;
  bytes[8] = ((bytes[8] ?? 0) & 0x3f) | 0x80;
  const hex = Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

export function errorMessage(error: unknown): string {
  if (error instanceof ApiError) return error.message || error.errorType;
  if (error instanceof Error) return error.message;
  return String(error);
}
