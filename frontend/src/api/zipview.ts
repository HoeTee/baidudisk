import { apiGet } from './client';

/**
 * Mirrors the Go limits in internal/download/zipview.go. The server enforces
 * both; the client uses them to explain a refusal before a download that
 * could only fail is ever started.
 */
export const MAX_EXTRACT_BYTES = 256 * 1024 * 1024;
export const MAX_ARCHIVE_ENTRIES = 10_000;

/** One browsable member of a ZIP original, as the Go archive preview lists it. */
export interface ArchiveEntry {
  name: string;
  /** Archive-wide path; directories end with `/`. */
  path: string;
  is_dir: boolean;
  size_bytes: number;
  compressed_bytes: number;
  /** Recorded mtime; null for a parent folder the archive never wrote as an entry. */
  modified_at: string | null;
}

export interface ArchiveListing {
  file_id: string;
  file_name: string;
  prefix: string;
  total_entries: number;
  entries: ArchiveEntry[];
}

function archiveEntriesPath(fileId: string): string {
  return `/api/files/${encodeURIComponent(fileId)}/archive-entries`;
}

/** GET /api/files/{id}/archive-entries?prefix= — the direct children of one folder inside a ZIP. */
export function listArchiveEntries(fileId: string, prefix?: string, shareId?: string, signal?: AbortSignal) {
  return apiGet<ArchiveListing>(archiveEntriesPath(fileId), { prefix: prefix || undefined, share: shareId }, { signal, cache: 'no-store' });
}

/**
 * Native download URL of one member. A native navigation (not fetch) so
 * cookies and the attachment disposition behave like any other download.
 */
export function archiveEntryContentUrl(fileId: string, entryPath: string, shareId?: string) {
  const query = new URLSearchParams({ path: entryPath });
  if (shareId) query.set('share', shareId);
  return `${archiveEntriesPath(fileId)}/content?${query.toString()}`;
}
