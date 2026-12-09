import { apiGet, apiPost } from './client';
import type { VersionPage } from './types';

export interface VersionOptions {
  limit?: number;
  cursor?: string;
}

interface Revision {
  version_id: string;
  size_bytes: number;
  mime_type: string;
  created_at?: string;
}

/** `GET /api/files/{id}/versions` — the current revision is split from the retained ones. */
interface RevisionPage {
  current?: Revision;
  retained?: Revision[];
  next_cursor: string | null;
}

function versionsPath(id: string) {
  return `/files/${encodeURIComponent(id)}/versions`;
}

/** GET /api/files/{id}/versions — flattened newest-first (current first). */
export function listVersions(id: string, opts: VersionOptions = {}, signal?: AbortSignal) {
  return apiGet<RevisionPage>(versionsPath(id), opts, { signal }).then((result) => ({
    ...result,
    data: {
      items: [result.data.current, ...(result.data.retained ?? [])]
        .filter((revision): revision is Revision => Boolean(revision))
        .map((revision) => ({ ...revision, id: revision.version_id, file_id: id })),
      next_cursor: result.data.next_cursor ?? null
    } satisfies VersionPage
  }));
}

/** Native URL for one revision's bytes. */
export function versionContentUrl(id: string, versionId: string) {
  return `/api${versionsPath(id)}/${encodeURIComponent(versionId)}/content`;
}

/** POST /api/files/{id}/versions/{version}/restore — 412 stale_version when the file changed. */
export function restoreVersion(id: string, versionId: string) {
  return apiPost<{ success: boolean; message?: string }>(`${versionsPath(id)}/${encodeURIComponent(versionId)}/restore`);
}
