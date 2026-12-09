import { apiDelete, apiGet, apiPost, apiPut } from './client';
import { unwrapPage, type RawPage } from './listing';
import type { Ancestor, Item, ListingOptions, PreflightResult } from './types';

export const FOLDERS = '/folders';

export function listingQuery(opts: ListingOptions = {}) {
  return {
    limit: opts.limit,
    cursor: opts.cursor || undefined,
    order_by: opts.order_by,
    reverse: opts.reverse ? 'true' : undefined,
    resource_types: opts.resource_types
  };
}

/** GET /api/folders — every drive root the caller can see. */
export function listFolderRoots(signal?: AbortSignal) {
  return apiGet<Item[]>(FOLDERS, undefined, { signal });
}

/** GET /api/folders/{id} — folder metadata. */
export function getFolder(id: string) {
  return apiGet<Item>(`${FOLDERS}/${encodeURIComponent(id)}`);
}

/** GET /api/folders/{id}/ancestors — breadcrumb chain. */
export function getFolderAncestors(id: string, signal?: AbortSignal) {
  return apiGet<{ ancestors: Ancestor[] }>(`${FOLDERS}/${encodeURIComponent(id)}/ancestors`, undefined, {
    signal
  });
}

/** GET /api/folders/{id}/resources — one page of children (the Go envelope is flattened to bare items). */
export function listFolderResources(id: string, opts: ListingOptions = {}, signal?: AbortSignal) {
  return apiGet<RawPage>(`${FOLDERS}/${encodeURIComponent(id)}/resources`, listingQuery(opts), { signal }).then((result) => ({
    ...result,
    data: unwrapPage<Item>(result.data)
  }));
}

/** POST /api/folders — create a folder inside parent. */
export function createFolder(name: string, parentId: string) {
  return apiPost<Item>(FOLDERS, { name, parent_id: parentId });
}

/** POST /api/folders/{id}/upload-preflight — which relative paths already exist. */
export function uploadPreflight(folderId: string, paths: string[]) {
  return apiPost<PreflightResult>(`${FOLDERS}/${encodeURIComponent(folderId)}/upload-preflight`, { paths });
}

/** PUT /api/folders/{id}/rename */
export function renameFolder(id: string, name: string) {
  return apiPut<Item>(`${FOLDERS}/${encodeURIComponent(id)}/rename`, { name });
}

/** PUT /api/folders/{id}/move */
export function moveFolder(id: string, parentId: string) {
  return apiPut<Item>(`${FOLDERS}/${encodeURIComponent(id)}/move`, { parent_id: parentId });
}

/** DELETE /api/folders/{id} — move to trash, 204. */
export function trashFolder(id: string) {
  return apiDelete<void>(`${FOLDERS}/${encodeURIComponent(id)}`);
}
