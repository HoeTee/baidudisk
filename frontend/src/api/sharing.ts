import { apiDelete, apiGet, apiPost, apiPut, buildHeaders, parseError, uuid } from './client';
import { unwrapPage, type RawPage } from './listing';
import { memoryBackedPart, uploadPath, xhrPartTransport, type UploadStatus, type ConflictPolicy } from './uploads';
import type { Grant, GrantInput, Item, ShareIntent, ShareLink, ShareMode, ShareSettings } from './types';

export const SHARES = '/shares';
export const GRANTS = '/grants';
export const PUBLIC_SHARE = '/s';

export interface ShareListOptions {
  page?: number;
  per_page?: number;
  item_id?: string;
  item_type?: 'file' | 'folder';
}

/** GET /api/shares — the caller's links, optionally scoped to one item. */
export function listMyShares(opts: ShareListOptions = {}, signal?: AbortSignal) {
  return apiGet<ShareLink[]>(SHARES, { page: opts.page ?? 1, per_page: opts.per_page ?? 50, item_id: opts.item_id, item_type: opts.item_type }, { signal });
}

export interface CreateShareInput extends ShareSettings {
  item_id: string;
  item_type: 'file' | 'folder';
  item_name?: string;
}

/** POST /api/shares — a `download` link exposes the item; `upload_only` is a collection box. */
export function createShare(input: CreateShareInput) {
  const { item_id, item_type, item_name, ...settings } = input;
  return apiPost<ShareLink>(SHARES, { item_id, item_type, item_name, ...settings });
}

/** PUT /api/shares/{id} — omitted fields keep their value; explicit null clears. */
export function updateShare(id: string, settings: ShareSettings) {
  return apiPut<ShareLink>(`${SHARES}/${encodeURIComponent(id)}`, settings);
}

/** DELETE /api/shares/{id} — 204. */
export function deleteShare(id: string) {
  return apiDelete<void>(`${SHARES}/${encodeURIComponent(id)}`);
}

function publicPath(token: string, suffix = '') {
  return `${PUBLIC_SHARE}/${encodeURIComponent(token)}${suffix}`;
}

/** True when the public link wants a password (`{error:"Password required", requiresPassword:true}`). */
export function requiresPassword(error: unknown): boolean {
  return (
    typeof error === 'object' &&
    error !== null &&
    (error as { details?: Record<string, unknown> }).details?.requiresPassword === true
  );
}

/** GET /api/s/{token} — public link metadata. 401 requiresPassword when locked. */
export async function getShareMeta(token: string, signal?: AbortSignal) {
  const response = await fetch(`/api${publicPath(token)}`, { credentials: 'include', cache: 'no-store', signal });
  if (!response.ok) throw await parseError(response, publicPath(token));
  return (await response.json()) as ShareLink;
}

/** POST /api/s/{token}/verify — unlock a password-protected link. */
export async function verifySharePassword(token: string, password: string) {
  const path = publicPath(token, '/verify');
  const response = await fetch(`/api${path}`, {
    method: 'POST',
    headers: buildHeaders('POST', JSON.stringify({ password })),
    credentials: 'include',
    body: JSON.stringify({ password })
  });
  if (!response.ok) throw await parseError(response, path);
  return (await response.json()) as ShareLink;
}

export interface ShareUploadDeclaration {
  name: string;
  size_bytes: number;
  sha256: string;
}

/** POST /api/s/{token}/uploads — open a chunked session for an upload-only link. The link picks the folder. */
export async function createShareUpload(token: string, declaration: ShareUploadDeclaration, key = uuid()) {
  const path = publicPath(token, '/uploads');
  const response = await fetch(`/api${path}`, {
    method: 'POST',
    headers: buildHeaders('POST', JSON.stringify(declaration), { 'Idempotency-Key': key }),
    credentials: 'include',
    body: JSON.stringify(declaration)
  });
  if (!response.ok) throw await parseError(response, path);
  return { status: (await response.json()) as UploadStatus, created: response.status === 201 };
}

/** Visitor listing under a share: resources of a folder with `?share=<link id>`. */
export function listSharedFolder(folderId: string, linkId: string, opts: { cursor?: string; limit?: number } = {}, signal?: AbortSignal) {
  return apiGet<RawPage>(`/folders/${encodeURIComponent(folderId)}/resources`, {
    share: linkId,
    cursor: opts.cursor,
    limit: opts.limit
  }, { signal }).then((result) => ({ ...result, data: unwrapPage<Item>(result.data) }));
}

export interface ShareUploadProgress {
  confirmed: number;
  sending: number;
}

export interface SaveShareInput {
  target_folder_id: string;
  /** Entries of a shared folder; omitted saves the link's own item. */
  item_ids?: string[];
}

export interface SavedItem {
  id: string;
  name: string;
  type: 'file' | 'folder';
}

export interface SaveShareResult {
  target_folder_id: string;
  target_drive_id: string;
  saved_count: number;
  items: SavedItem[];
}

/**
 * POST /api/s/{token}/save — copy the shared item into a folder of the signed-in
 * caller without moving bytes. Needs the session cookies and the share ring
 * cookie in the same browser; 201 on the first save, 200 when `key` replays one.
 */
export async function saveShareToDrive(token: string, input: SaveShareInput, key = uuid()) {
  const path = publicPath(token, '/save');
  const response = await fetch(`/api${path}`, {
    method: 'POST',
    headers: buildHeaders('POST', JSON.stringify(input), { 'Idempotency-Key': key }),
    credentials: 'include',
    body: JSON.stringify(input)
  });
  if (!response.ok) throw await parseError(response, path);
  return { result: (await response.json()) as SaveShareResult, created: response.status === 201 };
}

function shareQuery(shareId?: string): string {
  return shareId ? `?share=${encodeURIComponent(shareId)}` : '';
}

/**
 * Put one part of a share upload. Shares reuse the ordinary `/api/web/uploads`
 * routes with the visitor ring cookie; passing `?share=<linkId>` selects the
 * visitor principal even when the caller also has a logged-in session or
 * multiple share visits in the ring.
 */
export function putShareUploadPart(
  uploadId: string,
  index: number,
  part: Blob,
  digest: string,
  onProgress?: (fraction: number) => void,
  signal?: AbortSignal,
  shareId?: string
) {
  const path = `${uploadPath(uploadId, `/parts/${index}`)}${shareQuery(shareId)}`;
  return xhrPartTransport(
    path,
    {
      method: 'PUT',
      body: part,
      headers: buildHeaders('PUT', part, { 'Content-Type': 'application/octet-stream', 'X-Part-SHA256': digest }),
      credentials: 'include',
      signal
    },
    onProgress ?? (() => undefined)
  ).then(async (response) => {
    if (!response.ok) throw await parseError(response, path);
    return (await response.json()) as { index: number; size_bytes: number; sha256: string };
  });
}

/** POST /api/web/uploads/{id}/complete — EMPTY body, as the server requires. */
export async function completeShareUpload(uploadId: string, shareId?: string) {
  const path = `${uploadPath(uploadId, '/complete')}${shareQuery(shareId)}`;
  const response = await fetch(path, {
    method: 'POST',
    headers: buildHeaders('POST', null, { 'Idempotency-Key': uploadId }),
    credentials: 'include'
  });
  if (!response.ok) throw await parseError(response, path);
  return { pending: response.status === 202, body: (await response.json()) as UploadStatus };
}

/** GET /api/web/uploads/{id}?share=<linkId> — poll committing upload as share visitor. */
export async function getShareUploadStatus(uploadId: string, shareId?: string) {
  const path = `${uploadPath(uploadId)}${shareQuery(shareId)}`;
  const response = await fetch(path, { credentials: 'include', cache: 'no-store' });
  if (!response.ok) throw await parseError(response, path);
  return (await response.json()) as UploadStatus;
}

/** Slice a visitor file into the memory-backed part the PUT route expects. */
export function shareUploadPart(file: Blob, start: number, end: number) {
  return memoryBackedPart(file, start, end);
}

/** POST /api/s/{token}/downloads — mint a one-shot download intent for a visitor. */
export function mintShareDownload(token: string, target: { file_id: string } | { archive_id: string }, key = uuid()) {
  const path = publicPath(token, '/downloads');
  const body = { ...target, idempotency_key: key };
  return fetch(`/api${path}`, {
    method: 'POST',
    headers: buildHeaders('POST', JSON.stringify(body), { 'Idempotency-Key': key }),
    credentials: 'include',
    body: JSON.stringify(body)
  }).then(async (response) => {
    if (!response.ok) throw await parseError(response, path);
    return (await response.json()) as ShareIntent;
  });
}

export type { ShareMode, ConflictPolicy, Grant, GrantInput };

export interface GrantResourceOptions {
  limit?: number;
  cursor?: string;
  reverse?: boolean;
  order_by?: string;
  resource_types?: string;
}

/** GET /api/grants/incoming/resources — items others shared with me. */
export function listIncomingGrants(opts: GrantResourceOptions = {}, signal?: AbortSignal) {
  return apiGet<RawPage>(`${GRANTS}/incoming/resources`, opts, { signal }).then((result) => ({ ...result, data: unwrapPage<Item>(result.data) }));
}

/** GET /api/grants/outgoing/resources — items I shared with others. */
export function listOutgoingGrants(opts: GrantResourceOptions = {}, signal?: AbortSignal) {
  return apiGet<RawPage>(`${GRANTS}/outgoing/resources`, opts, { signal }).then((result) => ({ ...result, data: unwrapPage<Item>(result.data) }));
}

/** GET /api/grants?resource_type=&resource_id= — every grant on one resource. */
export function listGrants(resource: { type: 'drive' | 'folder' | 'file'; id: string }, signal?: AbortSignal) {
  return apiGet<Grant[]>(GRANTS, { resource_type: resource.type, resource_id: resource.id }, { signal });
}

/** POST /api/grants — 201. */
export function createGrant(input: GrantInput) {
  return apiPost<Grant>(GRANTS, input);
}

/** PUT /api/grants/role — change a grant's role (body carries subject + resource + role). */
export function updateGrant(input: GrantInput) {
  return apiPut<Grant>(`${GRANTS}/role`, input);
}

/** DELETE /api/grants/{id} — 204. */
export function revokeGrant(id: string) {
  return apiDelete<void>(`${GRANTS}/${encodeURIComponent(id)}`);
}
