import { describe, expect, it } from 'vitest';
import type { PreflightResult } from '../api/types';
import { dirOf, existingFolderId, folderChain, groupByDir, planUploads, policyFor, relativePathOf } from './uploadPipeline';

type ExistingFile = PreflightResult['existing_files'][number];

const existing = (id: string, relative_path: string, extra: Partial<ExistingFile> = {}): ExistingFile =>
  ({ id, relative_path, can_update: true, name: relative_path, drive_id: 'd', owner_id: 'u', created_at: '', modified_at: '', size: 1, type: 'file', category: 'Text', etag: '"e"', is_shared: false, is_favorite: false, ...extra }) as ExistingFile;

function picked(name: string, relativePath = ''): { file: File; relativePath: string } {
  const file = new File(['x'], name);
  Object.defineProperty(file, 'webkitRelativePath', { value: relativePath });
  return { file, relativePath: relativePathOf(file) };
}

describe('uploadPipeline planning', () => {
  it('uses webkitRelativePath for a directory pick and the bare name otherwise', () => {
    expect(picked('a.txt').relativePath).toBe('a.txt');
    expect(picked('b.txt', 'top/inner/b.txt').relativePath).toBe('top/inner/b.txt');
    expect(dirOf('top/inner/b.txt')).toBe('top/inner');
    expect(dirOf('a.txt')).toBe('');
  });

  it('marks same-name files as conflicts and kind clashes separately', () => {
    const preflight: PreflightResult = {
      supported: true,
      existing_folders: [],
      existing_files: [existing('f1', 'a.txt')],
      kind_conflicts: [{ relative_path: 'dir', existing_kind: 'folder', existing_id: 'd1' }]
    };
    const entries = planUploads([picked('a.txt'), picked('dir'), picked('c.txt')], preflight);
    expect(entries.map((entry) => entry.status)).toEqual(['conflict', 'kind_conflict', 'clear']);
  });

  it('treats every entry as clear without a preflight and then refuses to use fail', () => {
    const entries = planUploads([picked('a.txt')], null);
    expect(entries[0]?.status).toBe('clear');
    expect(policyFor(entries[0]!, undefined, true)).toEqual({ conflict: 'fail' });
    expect(policyFor(entries[0]!, undefined, false)).toEqual({ conflict: 'keep_both' });
  });

  it('resolves conflicts: skip uploads nothing, keep_both renames, replace pins the seen version', () => {
    const seen = existing('f1', 'a.txt', { version_id: 'v7' });
    const [entry] = planUploads([picked('a.txt')], { supported: true, existing_folders: [], existing_files: [seen], kind_conflicts: [] });
    expect(policyFor(entry!, 'skip', true)).toBeNull();
    expect(policyFor(entry!, undefined, true)).toBeNull();
    expect(policyFor(entry!, 'keep_both', true)).toEqual({ conflict: 'keep_both' });
    expect(policyFor(entry!, 'replace', true)).toEqual({ conflict: 'replace', file_id: 'f1', base_version: 'v7' });
    const [readonly] = planUploads([picked('a.txt')], { supported: true, existing_folders: [], existing_files: [{ ...seen, can_update: false }], kind_conflicts: [] });
    expect(policyFor(readonly!, 'replace', true)).toBeNull();
  });

  it('orders every needed directory ancestors-first and groups leaves by directory', () => {
    const entries = planUploads([picked('b.txt', 'top/inner/b.txt'), picked('c.txt', 'top/c.txt'), picked('a.txt')], null);
    expect(folderChain(entries)).toEqual([
      { dir: 'top', name: 'top', parent: '' },
      { dir: 'top/inner', name: 'inner', parent: 'top' }
    ]);
    const groups = groupByDir(entries);
    expect([...groups.keys()].sort()).toEqual(['', 'top', 'top/inner']);
    expect(groups.get('top/inner')).toHaveLength(1);
    expect(existingFolderId('top/inner', [{ relative_path: 'top/inner', id: 'existing' }])).toBe('existing');
    expect(existingFolderId('top', [])).toBeUndefined();
  });
});
