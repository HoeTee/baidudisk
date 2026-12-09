import type { PreflightResult } from '../api/types';
import type { ConflictPolicy } from '../api/uploads';

export interface PickedFile {
  file: File;
  /** `webkitRelativePath` for a directory pick, otherwise the bare name. Always `/`-separated. */
  relativePath: string;
}

export function relativePathOf(file: File): string {
  const relative = (file as File & { webkitRelativePath?: string }).webkitRelativePath ?? '';
  return relative.includes('/') ? relative : file.name;
}

export function dirOf(relativePath: string): string {
  const index = relativePath.lastIndexOf('/');
  return index < 0 ? '' : relativePath.slice(0, index);
}

export type EntryStatus = 'clear' | 'conflict' | 'kind_conflict';

export interface UploadEntry {
  file: File;
  relativePath: string;
  /** Parent directory relative to the upload root; '' is the root itself. */
  dir: string;
  status: EntryStatus;
  existing?: PreflightResult['existing_files'][number];
}

/**
 * Reconcile the picked files with the server preflight. Without a preflight
 * (unsupported or failed) every entry is `clear` and the caller must upload
 * with `keep_both` rather than `fail`, because nothing vouches for the names.
 */
export function planUploads(picked: PickedFile[], preflight: PreflightResult | null | undefined): UploadEntry[] {
  const files = new Map((preflight?.existing_files ?? []).map((item) => [item.relative_path, item]));
  const kinds = new Map((preflight?.kind_conflicts ?? []).map((item) => [item.relative_path, item]));
  return picked.map((entry) => {
    const existing = files.get(entry.relativePath);
    const kind = kinds.get(entry.relativePath);
    return {
      ...entry,
      dir: dirOf(entry.relativePath),
      status: existing ? 'conflict' : kind ? 'kind_conflict' : 'clear',
      existing
    };
  });
}

export type ConflictChoice = 'skip' | 'keep_both' | 'replace';

/** The wire policy for one entry, or `null` when the entry must not be uploaded at all. */
export function policyFor(entry: UploadEntry, choice: ConflictChoice | undefined, preflightSupported: boolean): ConflictPolicy | null {
  if (entry.status === 'kind_conflict') return null;
  if (entry.status === 'clear') return preflightSupported ? { conflict: 'fail' } : { conflict: 'keep_both' };
  if (choice === 'keep_both') return { conflict: 'keep_both' };
  if (choice === 'replace' && entry.existing?.can_update) {
    return {
      conflict: 'replace',
      file_id: entry.existing.id,
      base_version: entry.existing.version_id ?? entry.existing.etag
    };
  }
  return null;
}

export interface FolderStep {
  /** Relative directory path ('' excluded — the root already exists). */
  dir: string;
  name: string;
  parent: string;
}

/** Every directory the entries need, ancestors first, so a top-down create never orphans a child. */
export function folderChain(entries: UploadEntry[]): FolderStep[] {
  const dirs = new Set<string>();
  for (const entry of entries) {
    let current = entry.dir;
    while (current) {
      dirs.add(current);
      current = dirOf(current);
    }
  }
  return Array.from(dirs)
    .sort((a, b) => a.split('/').length - b.split('/').length || a.localeCompare(b))
    .map((dir) => ({ dir, name: dir.slice(dir.lastIndexOf('/') + 1), parent: dirOf(dir) }));
}

export function groupByDir(entries: UploadEntry[]): Map<string, UploadEntry[]> {
  const groups = new Map<string, UploadEntry[]>();
  for (const entry of entries) {
    const group = groups.get(entry.dir);
    if (group) group.push(entry);
    else groups.set(entry.dir, [entry]);
  }
  return groups;
}

export interface RelativeEntry {
  relative_path: string;
  id: string;
}

/** Resolve a directory against what the preflight already saw: reuse instead of re-creating. */
export function existingFolderId(dir: string, existing: RelativeEntry[] | undefined): string | undefined {
  return existing?.find((folder) => folder.relative_path === dir)?.id;
}
