import { apiDelete, apiGet, apiPost } from './client';
import { listingQuery } from './folders';
import { unwrapPage, type RawPage } from './listing';
import type { Item, ListingOptions, Page, ResourceType } from './types';

const page = (result: { data: RawPage; response: Response }) => ({ ...result, data: unwrapPage<Item>(result.data) });

export const FAVORITES = '/favorites';
export const RECENT = '/recent';

export interface LibraryTarget {
  type: ResourceType;
  id: string;
}

/** GET /api/favorites/resources */
export function listFavorites(opts: ListingOptions = {}, signal?: AbortSignal) {
  return apiGet<RawPage>(`${FAVORITES}/resources`, listingQuery(opts), { signal }).then(page);
}

/** POST /api/favorites/{kind}/{id} — 201. */
export function addFavorite(target: LibraryTarget) {
  return apiPost<{ message: string }>(`${FAVORITES}/${target.type}s/${encodeURIComponent(target.id)}`);
}

/** DELETE /api/favorites/{kind}/{id} — 200. */
export function removeFavorite(target: LibraryTarget) {
  return apiDelete<{ message: string }>(`${FAVORITES}/${target.type}s/${encodeURIComponent(target.id)}`);
}

/** Flip the favorite mark based on the item's current `is_favorite`. */
export function toggleFavorite(item: Pick<Item, 'id' | 'type' | 'is_favorite'>) {
  const target = { type: item.type, id: item.id };
  return item.is_favorite ? removeFavorite(target) : addFavorite(target);
}

/** POST /api/favorites/batch — up to 200 targets. */
export function batchFavorites(items: LibraryTarget[]) {
  return apiPost<{ message: string }>(`${FAVORITES}/batch`, { items });
}

/** GET /api/recent/resources */
export function listRecent(opts: ListingOptions = { order_by: 'accessed_at' }, signal?: AbortSignal) {
  return apiGet<RawPage>(`${RECENT}/resources`, listingQuery(opts), { signal }).then(page);
}

/** DELETE /api/recent/clear */
export function clearRecent() {
  return apiDelete<{ message: string }>(`${RECENT}/clear`);
}

export interface SearchOptions extends ListingOptions {
  query: string;
  folder_id?: string;
  type?: string;
  recursive?: boolean;
  min_size?: number;
  max_size?: number;
  created_after?: number;
  created_before?: number;
  modified_after?: number;
  modified_before?: number;
}

function searchQuery(opts: SearchOptions) {
  return {
    query: opts.query,
    folder_id: opts.folder_id,
    type: opts.type,
    limit: opts.limit,
    cursor: opts.cursor || undefined,
    order_by: opts.order_by,
    reverse: opts.reverse === undefined ? undefined : opts.reverse ? 'true' : 'false',
    resource_types: opts.resource_types,
    recursive: opts.recursive === undefined ? undefined : opts.recursive ? 'true' : 'false',
    min_size: opts.min_size,
    max_size: opts.max_size,
    created_after: opts.created_after,
    created_before: opts.created_before,
    modified_after: opts.modified_after,
    modified_before: opts.modified_before
  };
}

/** GET /api/search — name search; `type` is the Baidu category (image/doc/video/audio). */
export function searchResources(opts: SearchOptions, signal?: AbortSignal) {
  return apiGet<RawPage>('/search', searchQuery(opts), { signal }).then(page);
}

/** GET /api/search/suggest — quick name completions. */
export function searchSuggest(query: string, limit = 10, signal?: AbortSignal) {
  return apiGet<{ suggestions: { id: string; name: string }[] }>(
    '/search/suggest',
    { query, limit },
    { signal }
  );
}

export interface ChangeOptions {
  days?: number;
  per_lane?: number;
  limit?: number;
  order_by?: string;
  person?: string;
  cursor?: string;
}

export interface ChangeItem {
  resource: Item & { content_hash: string; path: string };
  modifier_id: string;
  changed_at: string;
  lane_total?: number | null;
}

/** GET /api/files/recent-changes — who changed what, per person lane. */
export function listChanges(opts: ChangeOptions = {}, signal?: AbortSignal) {
  const query: Record<string, string | number | undefined> = {};
  if (opts.days !== undefined) query.days = opts.days;
  if (opts.per_lane !== undefined) query.per_lane = opts.per_lane;
  if (opts.limit !== undefined) query.limit = opts.limit;
  if (opts.order_by) query.order_by = opts.order_by;
  if (opts.person) query.person = opts.person;
  if (opts.cursor) query.cursor = opts.cursor;
  return apiGet<Page<ChangeItem>>('/files/recent-changes', query, { signal });
}
