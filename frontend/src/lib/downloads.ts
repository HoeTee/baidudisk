import { prepareArchive, startNativeDownload, type ArchiveOptions, type ArchiveStatus } from '../api/archives';
import { errorMessage } from '../api/client';
import { fileOriginalUrl } from '../api/files';
import type { Item, ServerConfig } from '../api/types';
import { t } from '../i18n';
import { recordDownload, removeDownload, updateDownload } from '../state/transfers';

export interface DownloadContext {
  config: Pick<ServerConfig, 'features'>;
  signal?: AbortSignal;
  onStatus?: (status: ArchiveStatus | null) => void;
  share?: string;
  /** Transfer-center label for the ZIP; defaults to `<only item>.zip` or `{{count}} 个项目.zip`. */
  name?: string;
  /** Where the selection lives, so the drawer's 「定位所在目录」 can navigate back. */
  folderId?: string | null;
  driveId?: string | null;
}

export type DownloadOutcome = { kind: 'file'; url: string } | { kind: 'archive'; url: string };

function origin(item: Item | undefined, context: DownloadContext) {
  return {
    folderId: context.folderId ?? item?.folder_id ?? item?.parent_id ?? null,
    driveId: context.driveId ?? item?.drive_id ?? null
  };
}

function archiveName(items: Item[], count: number): string {
  if (items.length === 1 && items[0]) return `${items[0].name}.zip`;
  return t('transfers.archiveLabel', { count });
}

/**
 * Exactly one selected file is a direct native download of its original
 * bytes; two or more items, or any folder, is a polled server archive. Both
 * end in an `<a download>` navigation so the browser owns the transfer, and
 * both are recorded in the global transfer center.
 */
export async function downloadSelection(items: Item[], context: DownloadContext): Promise<DownloadOutcome> {
  const [only] = items;
  if (items.length === 1 && only && only.type === 'file') {
    const url = fileOriginalUrl(only.id);
    startNativeDownload(url, only.name);
    recordDownload({ kind: 'file', name: only.name, status: 'done', size: only.size, fileId: only.id, downloadUrl: url, ...origin(only, context) });
    return { kind: 'file', url };
  }
  const fileIds = items.filter((item) => item.type === 'file').map((item) => item.id);
  const folderIds = items.filter((item) => item.type === 'folder').map((item) => item.id);
  const url = await prepareArchiveZip({ folder_ids: folderIds, file_ids: fileIds }, { ...context, name: context.name ?? archiveName(items, fileIds.length + folderIds.length), ...origin(only, context) });
  return { kind: 'archive', url };
}

/** Queue a folder (or selection) ZIP, poll until `ready`, then fire the native download. Returns the content URL. The job is tracked as `preparing → ready → done`. */
export async function prepareArchiveZip(
  selection: { file_ids?: string[]; folder_ids?: string[] },
  { config, signal, onStatus, share, name, folderId, driveId }: DownloadContext
): Promise<string> {
  const options: ArchiveOptions = { share };
  const count = (selection.file_ids?.length ?? 0) + (selection.folder_ids?.length ?? 0);
  const task = recordDownload({ kind: 'archive', name: name ?? archiveName([], count), status: 'preparing', folderId, driveId });
  try {
    const { url, archive } = await prepareArchive(selection, config, signal, (status) => {
      if (status) updateDownload(task.key, { archiveId: status.id, size: status.size_bytes ?? null });
      onStatus?.(status);
    }, options);
    updateDownload(task.key, { status: 'ready', downloadUrl: url, archiveId: archive.id, size: archive.size_bytes ?? null, error: null });
    startNativeDownload(url);
    updateDownload(task.key, { status: 'done' });
    return url;
  } catch (error) {
    // An aborted poll means the caller went away, not that the archive failed: drop the job instead of parking it as an error.
    if (signal?.aborted) removeDownload(task.key);
    else updateDownload(task.key, { status: 'error', error: errorMessage(error) });
    throw error;
  }
}
