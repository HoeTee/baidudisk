import { describe, expect, it } from 'vitest';
import { unwrapPage, unwrapTrashPage } from './listing';

const item = (id: string, name: string, extra: Record<string, unknown> = {}) => ({
  id,
  name,
  drive_id: 'd',
  owner_id: 'u',
  created_at: '',
  modified_at: '',
  size: 1,
  type: 'file',
  category: 'Text',
  etag: '"v1"',
  is_shared: false,
  is_favorite: false,
  ...extra
});

describe('listing envelope', () => {
  it('flattens the Go {resource_type, resource} container and passes bare items through', () => {
    const page = unwrapPage({ items: [{ resource_type: 'folder', resource: item('a', 'dir', { type: 'file' }) }, item('b', 'b.txt')], next_cursor: 'c1' });
    expect(page.next_cursor).toBe('c1');
    expect(page.items.map((entry) => [entry.id, entry.name, entry.type])).toEqual([
      ['a', 'dir', 'folder'],
      ['b', 'b.txt', 'file']
    ]);
  });

  it('lifts trash lifecycle fields and mirrors trash_etag onto etag for If-Match', () => {
    const page = unwrapTrashPage({
      items: [{ resource_type: 'file', resource: item('a', 'gone.txt'), trashed_at: '2026-12-01T00:00:00Z', expires_at: '2026-12-15T00:00:00Z', trash_etag: '"trash-1"' }],
      next_cursor: null
    });
    const [entry] = page.items;
    expect(entry?.trashed_at).toBe('2026-12-01T00:00:00Z');
    expect(entry?.expires_at).toBe('2026-12-15T00:00:00Z');
    expect(entry?.trash_etag).toBe('"trash-1"');
    expect(entry?.etag).toBe('"trash-1"');
    expect(entry?.name).toBe('gone.txt');
  });
});
