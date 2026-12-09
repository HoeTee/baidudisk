import { uuid } from './client';
import type { BatchResult, Item, ListingOptions, Page } from './types';
import { apiDelete, apiGet, apiPost, apiPut } from './client';
import { listingQuery, trashFolder } from './folders';
import { unwrapTrashPage, type RawPage } from './listing';

export {
  listFavorites,
  addFavorite,
  removeFavorite,
  toggleFavorite,
  batchFavorites,
  listRecent,
  clearRecent,
  searchResources,
  searchSuggest,
  listChanges
} from './library';

export const FILES = '/files';
export const TRASH = '/trash';

/** GET /api/files?folder_id= — flat legacy listing (ETag aware). */
export function listFiles(folderId?: string, signal?: AbortSignal) {
  return apiGet<Item[] | Page<Item>>(FILES, { folder_id: folderId }, { signal });
}

/** GET /api/files/{id}?metadata=true — file metadata only (never downloads). */
export function getFileMetadata(id: string) {
  return apiGet<Item>(`${FILES}/${encodeURIComponent(id)}`, { metadata: 'true' });
}

/** Native original-bytes URL. Append `?original=true` only when a caller needs the attachment form. */
export function fileOriginalUrl(id: string) {
  return `/api/files/${encodeURIComponent(id)}?original=true`;
}

/** Server-rendered preview (image/pdf/video representation) URL. */
export function filePreviewUrl(id: string) {
  return `/api/web/files/${encodeURIComponent(id)}/preview`;
}

/** Thumbnail URL; variant is a named size served by the media routes. */
export function fileThumbnailUrl(id: string, variant: 'sm' | 'md' | 'lg' | 'xl' = 'md') {
  return `/api/files/${encodeURIComponent(id)}/thumbnail/${variant}`;
}

/** PUT /api/files/{id}/rename */
export function renameFile(id: string, name: string) {
  return apiPut<Item>(`${FILES}/${encodeURIComponent(id)}/rename`, { name });
}

/** PUT /api/files/{id}/move */
export function moveFile(id: string, folderId: string) {
  return apiPut<Item>(`${FILES}/${encodeURIComponent(id)}/move`, { folder_id: folderId });
}

/** DELETE /api/files/{id} — move to trash, 204. */
export function trashFile(id: string) {
  return apiDelete<void>(`${FILES}/${encodeURIComponent(id)}`);
}

export function trashAny(item: { type: 'file' | 'folder'; id: string }) {
  return item.type === 'folder' ? trashFolder(item.id) : trashFile(item.id);
}

export interface CopyBatch {
  file_ids?: string[];
  folder_ids?: string[];
  target_folder_id?: string;
}

/** POST /api/batch/files/copy | /api/batch/folders/copy — idempotent with an Idempotency-Key. */
export function copyBatch(kind: 'file' | 'folder', input: CopyBatch, idempotencyKey = uuid()) {
  const body = kind === 'file' ? { file_ids: input.file_ids ?? [] } : { folder_ids: input.folder_ids ?? [] };
  return apiPost<BatchResult<Item>>(
    `/batch/${kind}s/copy`,
    { ...body, target_folder_id: input.target_folder_id },
    { headers: { 'Idempotency-Key': idempotencyKey } }
  );
}

export interface TrashBatch {
  file_ids?: string[];
  folder_ids?: string[];
}

/** POST /api/batch/trash */
export function batchTrash(input: TrashBatch) {
  return apiPost<BatchResult<string>>('/batch/trash', {
    file_ids: input.file_ids ?? [],
    folder_ids: input.folder_ids ?? []
  });
}

export interface TrashOptions extends ListingOptions {
  order_by?: 'expires_at' | 'name' | 'trashed_at' | 'size';
}

/** GET /api/trash/resources */
export function listTrash(opts: TrashOptions = {}, signal?: AbortSignal) {
  return apiGet<RawPage>(`${TRASH}/resources`, listingQuery(opts), { signal }).then((result) => ({ ...result, data: unwrapTrashPage(result.data) }));
}

/** POST /api/trash/{id}/restore — If-Match pins the trash tag seen when listing. */
export function restoreTrash(id: string, ifMatch?: string) {
  return apiPost<{ success: boolean; message: string }>(`${TRASH}/${encodeURIComponent(id)}/restore`, undefined, {
    headers: ifMatch ? { 'If-Match': ifMatch } : undefined
  });
}

/** DELETE /api/trash/{id} — purge permanently. */
export function purgeTrash(id: string, ifMatch?: string) {
  return apiDelete<{ success: boolean; message: string }>(`${TRASH}/${encodeURIComponent(id)}`, {
    headers: ifMatch ? { 'If-Match': ifMatch } : undefined
  });
}

/** DELETE /api/trash/empty */
export function emptyTrash(driveId?: string) {
  const path = driveId ? `${TRASH}/drive/${encodeURIComponent(driveId)}` : `${TRASH}/empty`;
  return apiDelete<{ success: boolean; message?: string; drive_id?: string }>(path, {
    headers: { 'Idempotency-Key': uuid() }
  });
}
