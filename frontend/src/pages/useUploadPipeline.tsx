import { useCallback, useEffect, useRef, useState } from 'react';
import { errorMessage } from '../api/client';
import { createFolder, uploadPreflight } from '../api/folders';
import type { PreflightResult } from '../api/types';
import { enqueue } from '../state/uploads';
import { UploadConflictDialog, type ConflictRequest } from '../components/UploadConflictDialog';
import {
  dirOf,
  existingFolderId,
  groupByDir,
  planUploads,
  policyFor,
  type ConflictChoice,
  type PickedFile,
  type UploadEntry
} from '../lib/uploadPipeline';

export type { ConflictChoice };

interface UploadPipelineOptions {
  folderId: string | null;
  /** Drive of the target folder, so the transfer center's 「定位所在目录」 restores the exact workspace. */
  driveId?: string | null;
  /** Debounced list refresh — fired after every folder creation and finished upload. */
  refreshSoon: () => void;
  onError: (message: string, code?: 'kind_conflict') => void;
}

/**
 * Picker / dropzone ingest: preflight → plan → create nested folders top-down
 * (reusing ids per relative path) → resumable uploads, pausing same-name
 * conflicts for the user's decision. The dialog element is returned for the
 * caller to render.
 */
export function useUploadPipeline({ folderId, driveId = null, refreshSoon, onError }: UploadPipelineOptions) {
  const dirCache = useRef(new Map<string, Promise<string>>());
  const [conflict, setConflict] = useState<ConflictRequest | null>(null);
  const resolver = useRef<((choice: ConflictChoice) => void) | null>(null);

  useEffect(() => {
    dirCache.current.clear();
  }, [folderId]);

  const ensureDir = useCallback(
    (dir: string, existing: PreflightResult['existing_folders']): Promise<string> => {
      if (!dir) return Promise.resolve(folderId ?? '');
      const cached = dirCache.current.get(dir);
      if (cached) return cached;
      const pending = (async () => {
        const parentId = await ensureDir(dirOf(dir), existing);
        const found = existingFolderId(dir, existing);
        if (found) return found;
        const { data } = await createFolder(dir.slice(dir.lastIndexOf('/') + 1), parentId);
        refreshSoon();
        return data.id;
      })().catch((error: unknown) => {
        dirCache.current.delete(dir);
        throw error;
      });
      dirCache.current.set(dir, pending);
      return pending;
    },
    [folderId, refreshSoon]
  );

  const runEntries = useCallback(
    async (entries: UploadEntry[], choice: ConflictChoice | undefined, supported: boolean, existing: PreflightResult['existing_folders']) => {
      const groups = groupByDir(entries);
      const dirs = [...groups.keys()].sort((a, b) => a.split('/').length - b.split('/').length);
      const pending: Promise<unknown>[] = [];
      for (const dir of dirs) {
        let target: string;
        try {
          target = await ensureDir(dir, existing);
        } catch (error) {
          onError(`${dir}: ${errorMessage(error)}`);
          continue;
        }
        for (const entry of groups.get(dir) ?? []) {
          const policy = policyFor(entry, choice, supported);
          if (!policy) continue;
          pending.push(
            enqueue({ file: entry.file, folderId: target, driveId, conflict: policy, name: entry.relativePath, onDone: refreshSoon }).catch((error: unknown) => {
              if (!(error instanceof Error && error.name === 'UploadAbort')) onError(`${entry.relativePath}: ${errorMessage(error)}`);
            })
          );
        }
      }
      await Promise.all(pending);
      refreshSoon();
    },
    [ensureDir, driveId, onError, refreshSoon]
  );

  const ingest = useCallback(
    async (picked: PickedFile[]) => {
      if (!picked.length || !folderId) return;
      let preflight: PreflightResult | null = null;
      try {
        preflight = (await uploadPreflight(folderId, picked.map((entry) => entry.relativePath))).data;
      } catch {
        preflight = null;
      }
      const entries = planUploads(picked, preflight);
      const supported = preflight?.supported === true;
      const existing = preflight?.existing_folders ?? [];
      const clear = entries.filter((entry) => entry.status === 'clear');
      const conflicts = entries.filter((entry) => entry.status === 'conflict');
      const kinds = entries.filter((entry) => entry.status === 'kind_conflict');
      if (kinds.length) onError(kinds.map((entry) => entry.relativePath).join(', '), 'kind_conflict');
      void runEntries(clear, undefined, supported, existing);
      if (conflicts.length) {
        const choice = await new Promise<ConflictChoice>((resolve) => {
          resolver.current = resolve;
          setConflict({
            names: conflicts.map((entry) => entry.relativePath),
            sizes: conflicts.map((entry) => entry.file.size),
            canReplace: conflicts.every((entry) => entry.existing?.can_update === true)
          });
        });
        if (choice !== 'skip') await runEntries(conflicts, choice, supported, existing);
      }
    },
    [folderId, onError, runEntries]
  );

  const resolveConflict = useCallback((choice: ConflictChoice) => {
    setConflict(null);
    const resolve = resolver.current;
    resolver.current = null;
    resolve?.(choice);
  }, []);

  const dialog = <UploadConflictDialog request={conflict} onResolve={resolveConflict} />;
  return { ingest, dialog };
}
