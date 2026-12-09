import { AlertTriangle, ChevronRight, Download, FileArchive, FolderOpen, RefreshCw } from 'lucide-react';
import { motion } from 'motion/react';
import { useEffect, useMemo, useRef, useState } from 'react';
import { Button } from '@astryxdesign/core/Button';
import { Text } from '@astryxdesign/core/Text';
import { startNativeDownload } from '../api/archives';
import { ApiError, errorMessage } from '../api/client';
import { fileOriginalUrl } from '../api/files';
import type { Item } from '../api/types';
import { MAX_ARCHIVE_ENTRIES, MAX_EXTRACT_BYTES, archiveEntryContentUrl, listArchiveEntries, type ArchiveEntry, type ArchiveListing } from '../api/zipview';
import { useLocale, useT } from '../i18n';
import { formatBytes, formatDateTime, spring } from '../lib/ui';
import { FileTypeIcon } from './FileTypeIcon';
import { Modal } from './Modal';
import './archivePreview.css';

type Load =
  | { fileId: string | null; status: 'loading' }
  | { fileId: string; status: 'ready'; listing: ArchiveListing }
  | { fileId: string; status: 'error'; error: unknown };

interface ArchivePreviewModalProps {
  file: Item | null;
  onClose: () => void;
  /** Public-link ring selection (`?share=<link id>`) for visitor requests. */
  share?: string;
  /** Hides every download action (an expired or capped visitor link). The server still decides. */
  canDownload?: boolean;
  /** Replaces the whole-archive download; the public share page mints a one-shot intent first. */
  onDownloadArchive?: (file: Item) => void;
}

/** Share sizes a human-readable ceiling with the server's extraction limit. */
function extractLimit(): string {
  return `${MAX_EXTRACT_BYTES / (1024 * 1024)} MiB`;
}

function ratioOf(entry: ArchiveEntry): number {
  return entry.size_bytes > 0 ? Math.round((entry.compressed_bytes / entry.size_bytes) * 100) : 100;
}

/** Turns a refused listing into a sentence; the server's own message covers everything else. */
function archiveError(t: (key: string, params?: Record<string, string | number>) => string, error: unknown): string {
  if (error instanceof ApiError) {
    switch (error.errorType) {
      case 'not_a_zip':
        return t('archivePreview.notZip');
      case 'too_many_entries':
        return t('archivePreview.tooManyEntries', { count: MAX_ARCHIVE_ENTRIES });
      case 'busy':
        return t('archivePreview.busy');
      case 'forbidden':
        return t('archivePreview.forbidden');
      default:
        return error.message || t('common.unknownError');
    }
  }
  return errorMessage(error);
}

/**
 * Read-only ZIP browser. The server only ever parses the central directory
 * for a listing and streams one member per extraction, so nothing here
 * unpacks an archive: folders navigate, files extract one at a time.
 */
export function ArchivePreviewModal({ file, onClose, share, canDownload = true, onDownloadArchive }: ArchivePreviewModalProps) {
  const t = useT();
  const locale = useLocale();
  const fileId = file?.id ?? null;
  const [folder, setFolder] = useState<{ fileId: string; prefix: string } | null>(null);
  const [load, setLoad] = useState<Load>({ fileId: null, status: 'loading' });
  const [attempt, setAttempt] = useState(0);
  const request = useRef(0);
  // A folder belongs to the archive it was opened in; another archive starts at its root.
  const prefix = file && folder?.fileId === file.id ? folder.prefix : '';
  const state: Load = load.fileId === fileId ? load : { fileId, status: 'loading' };
  const crumbs = useMemo(() => {
    const parts = prefix.split('/').filter(Boolean);
    return parts.map((name, index) => ({ name, path: `${parts.slice(0, index + 1).join('/')}/` }));
  }, [prefix]);

  useEffect(() => {
    if (!file) return;
    const controller = new AbortController();
    const id = ++request.current;
    setLoad({ fileId: file.id, status: 'loading' });
    listArchiveEntries(file.id, prefix, share, controller.signal)
      .then(({ data }) => {
        if (id === request.current) setLoad({ fileId: file.id, status: 'ready', listing: data });
      })
      .catch((error: unknown) => {
        if (id === request.current && !controller.signal.aborted) setLoad({ fileId: file.id, status: 'error', error });
      });
    return () => controller.abort();
  }, [file, prefix, share, attempt]);

  if (!file) return null;

  const extract = (entry: ArchiveEntry) => {
    if (!canDownload || entry.is_dir || entry.size_bytes > MAX_EXTRACT_BYTES) return;
    startNativeDownload(archiveEntryContentUrl(file.id, entry.path, share), entry.name);
  };
  const downloadAll = () => {
    if (!canDownload) return;
    if (onDownloadArchive) {
      onDownloadArchive(file);
      return;
    }
    const url = fileOriginalUrl(file.id);
    startNativeDownload(share ? `${url}&share=${encodeURIComponent(share)}` : url, file.name);
  };

  const entries = state.status === 'ready' ? state.listing.entries : [];
  const description =
    state.status === 'ready'
      ? t('archivePreview.summary', { count: state.listing.total_entries })
      : state.status === 'error'
        ? undefined
        : formatBytes(file.size);

  return (
    <Modal
      isOpen
      onClose={onClose}
      title={file.name}
      description={description}
      width={760}
      testId="archive-preview-dialog"
      className="archive"
      footer={
        <>
          <Button type="button" variant="secondary" label={t('archivePreview.downloadAll')} icon={<Download size={16} />} onClick={downloadAll} isDisabled={!canDownload} data-testid="archive-download-all-btn" />
          <Button type="button" variant="primary" label={t('common.close')} onClick={onClose} data-testid="archive-preview-close-btn" />
        </>
      }
    >
      <nav className="archive__crumbs" aria-label="breadcrumb">
        <button type="button" className={`archive__crumb pressable${prefix ? '' : ' archive__crumb--current'}`} onClick={() => setFolder({ fileId: file.id, prefix: '' })} data-testid="archive-crumb-root">
          <FileArchive size={14} />
          <span className="archive__crumb-name">{file.name}</span>
        </button>
        {crumbs.map((crumb, index) => (
          <span key={crumb.path} className="archive__crumb-wrap">
            <ChevronRight size={13} className="archive__crumb-sep" />
            {index < crumbs.length - 1 ? (
              <button type="button" className="archive__crumb pressable" onClick={() => setFolder({ fileId: file.id, prefix: crumb.path })} data-testid="archive-crumb">
                {crumb.name}
              </button>
            ) : (
              <span className="archive__crumb archive__crumb--current" data-testid="archive-crumb">
                {crumb.name}
              </span>
            )}
          </span>
        ))}
      </nav>

      <div className="archive__body" data-testid="archive-entry-list">
        {state.status === 'loading' ? (
          <span className="archive__spinner" aria-hidden="true" />
        ) : state.status === 'error' ? (
          <div className="archive__state archive__state--error" role="alert" data-testid="archive-error">
            <span className="archive__state-icon">
              <AlertTriangle size={24} />
            </span>
            <Text weight="medium">{archiveError(t, state.error)}</Text>
            <Button type="button" variant="secondary" size="sm" label={t('common.retry')} icon={<RefreshCw size={14} />} onClick={() => setAttempt((n) => n + 1)} data-testid="archive-retry-btn" />
          </div>
        ) : entries.length === 0 ? (
          <div className="archive__state" data-testid="archive-empty">
            <span className="archive__state-icon">
              <FolderOpen size={24} />
            </span>
            <Text color="secondary">{t(prefix ? 'archivePreview.emptyFolder' : 'archivePreview.emptyArchive')}</Text>
          </div>
        ) : (
          <motion.ul key={prefix} className="archive__list" initial={{ opacity: 0, y: 6 }} animate={{ opacity: 1, y: 0 }} transition={spring}>
            {entries.map((entry) => {
              const tooLarge = !entry.is_dir && entry.size_bytes > MAX_EXTRACT_BYTES;
              return (
                <li key={entry.path}>
                  {entry.is_dir ? (
                    <button type="button" className="archive__row archive__row--dir pressable" onClick={() => setFolder({ fileId: file.id, prefix: entry.path })} title={entry.path} data-testid="archive-entry" data-kind="dir">
                      <FileTypeIcon item={{ type: 'folder', name: entry.name, category: 'Folder' }} />
                      <span className="archive__cell">
                        <span className="archive__name">{entry.name}</span>
                        {entry.modified_at ? <span className="archive__meta">{formatDateTime(entry.modified_at, locale)}</span> : null}
                      </span>
                      <ChevronRight size={14} className="archive__chevron" />
                    </button>
                  ) : (
                    <div className="archive__row archive__row--file" title={entry.path} data-testid="archive-entry" data-kind="file">
                      <FileTypeIcon item={{ type: 'file', name: entry.name, category: 'Unknown' }} />
                      <span className="archive__cell">
                        <span className="archive__name">{entry.name}</span>
                        <span className="archive__meta">
                          {t('archivePreview.compressed', { size: formatBytes(entry.compressed_bytes) })}
                          {' · '}
                          {t('archivePreview.ratio', { ratio: ratioOf(entry) })}
                        </span>
                      </span>
                      <span className="archive__size">{formatBytes(entry.size_bytes)}</span>
                      {canDownload ? (
                        tooLarge ? (
                          <span className="archive__hint" data-testid="archive-extract-blocked">
                            {t('archivePreview.entryTooLarge', { size: extractLimit() })}
                          </span>
                        ) : (
                          <Button type="button" variant="secondary" size="sm" label={t('archivePreview.extract')} icon={<Download size={14} />} onClick={() => extract(entry)} data-testid="archive-extract-btn" />
                        )
                      ) : null}
                    </div>
                  )}
                </li>
              );
            })}
          </motion.ul>
        )}
      </div>
    </Modal>
  );
}
