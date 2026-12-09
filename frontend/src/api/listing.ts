import type { Item, Page, ResourceType, TrashItem } from './types';

/** Go container envelope shared by every resources listing: the item sits under `resource`. */
export interface ResourceEnvelope {
  resource_type?: ResourceType;
  resource: Item;
  [key: string]: unknown;
}

export interface RawPage {
  items: unknown[];
  next_cursor: string | null;
}

function isEnvelope(entry: unknown): entry is ResourceEnvelope {
  return typeof entry === 'object' && entry !== null && 'resource' in entry && typeof (entry as { resource: unknown }).resource === 'object';
}

/** Flatten `{resource_type, resource}` entries into plain items; pass-through for bare items. */
export function unwrapItems<T extends Item = Item>(entries: readonly unknown[] | undefined, extra?: (entry: ResourceEnvelope) => Partial<T>): T[] {
  return (entries ?? []).map((entry) => {
    if (!isEnvelope(entry)) return entry as T;
    const item = entry.resource as T;
    return { ...item, type: entry.resource_type ?? item.type, ...(extra ? extra(entry) : {}) };
  });
}

export function unwrapPage<T extends Item = Item>(page: RawPage): Page<T> {
  return { items: unwrapItems<T>(page.items), next_cursor: page.next_cursor };
}

/** Trash rows carry their lifecycle beside the item; `trash_etag` is the If-Match tag for restore/purge. */
export function unwrapTrashPage(page: RawPage): Page<TrashItem> {
  const items = unwrapItems<TrashItem>(page.items, (entry) => {
    const tag = typeof entry.trash_etag === 'string' ? entry.trash_etag : undefined;
    return {
      trashed_at: String(entry.trashed_at ?? ''),
      expires_at: String(entry.expires_at ?? ''),
      original_parent_id: itemParent(entry),
      ...(tag ? { trash_etag: tag, etag: tag } : {})
    };
  });
  return { items, next_cursor: page.next_cursor };
}

function itemParent(entry: ResourceEnvelope): string | undefined {
  return typeof entry.resource.parent_id === 'string' ? entry.resource.parent_id : undefined;
}
