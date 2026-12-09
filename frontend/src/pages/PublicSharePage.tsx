import { AlertTriangle, Check, Download, FileArchive, FolderOpen, HardDriveDownload, Lock, UploadCloud } from 'lucide-react';
import { AnimatePresence, motion } from 'motion/react';
import { useCallback, useEffect, useRef, useState } from 'react';
import type { ChangeEvent, DragEvent } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { ProgressBar } from '@astryxdesign/core/ProgressBar';
import { Text } from '@astryxdesign/core/Text';
import { TextInput } from '@astryxdesign/core/TextInput';
import { archiveContentUrl, createArchive, getArchive, startNativeDownload } from '../api/archives';
import { ApiError, errorMessage, uuid } from '../api/client';
import { completeShareUpload, createShareUpload, getShareMeta, getShareUploadStatus, listSharedFolder, mintShareDownload, putShareUploadPart, requiresPassword, saveShareToDrive, shareUploadPart, verifySharePassword, type SaveShareResult } from '../api/sharing';
import { sha256Hex, sha256HexStream } from '../api/sha256';
import type { UploadReceipt, UploadStatus } from '../api/uploads';
import type { Item, ShareIntent, ShareLink } from '../api/types';
import { ArchivePreviewModal } from '../components/ArchivePreviewModal';
import { FileViewerModal } from '../components/FileViewerModal';
import { FileTypeIcon } from '../components/FileTypeIcon';
import { LanguageSwitcher } from '../components/LanguageSwitcher';
import { ResourceList } from '../components/ResourceList';
import { SaveToDriveModal } from '../components/SaveToDriveModal';
import { useLocale, useT } from '../i18n';
import { isZipArchive } from '../lib/fileTypes';
import { loginRedirect } from '../lib/redirect';
import { formatDate, spring } from '../lib/ui';
import { isSignedIn, probeSession } from '../state/session';
import './pages.css';
import './share.css';

type Status = 'loading' | 'locked' | 'ready' | 'missing';

interface BoxUpload {
  key: string;
  name: string;
  size: number;
  percent: number;
  phase: 'hashing' | 'uploading' | 'done' | 'error';
  received?: string;
  error?: string;
}

interface SavedShare {
  result: SaveShareResult;
  folder: string;
}

const PREVIEWABLE = /\.(png|jpe?g|gif|webp|bmp|avif|mp4|webm|mov|m4v|mp3|wav|flac|ogg|m4a|aac|pdf|txt|md)$/i;

/** `/s/:token` — public share landing: unlock, preview/download, folder browse, collection box, save to my drive. */
export function PublicSharePage() {
  const t = useT();
  const locale = useLocale();
  const navigate = useNavigate();
  const { token } = useParams<{ token: string }>();
  const [status, setStatus] = useState<Status>('loading');
  const [meta, setMeta] = useState<ShareLink | null>(null);
  const [password, setPassword] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [path, setPath] = useState<Item[]>([]);
  const [entries, setEntries] = useState<Item[]>([]);
  const [entriesLoading, setEntriesLoading] = useState(false);
  const [viewer, setViewer] = useState<Item | null>(null);
  const [archive, setArchive] = useState<Item | null>(null);
  const [boxUploads, setBoxUploads] = useState<BoxUpload[]>([]);
  const [dragging, setDragging] = useState(false);
  const boxInput = useRef<HTMLInputElement>(null);
  const [saveOpen, setSaveOpen] = useState(false);
  const [probing, setProbing] = useState(false);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [saved, setSaved] = useState<SavedShare | null>(null);
  // One idempotency key per destination, so a retry of a failed save replays
  // it while a different folder starts a new one.
  const attempt = useRef<{ folderId: string; key: string } | null>(null);

  const loadEntries = useCallback(async (link: ShareLink, folderId: string) => {
    setEntriesLoading(true);
    try {
      const { data } = await listSharedFolder(folderId, link.id, { limit: 200 });
      setEntries(data.items);
    } catch (error_) {
      setEntries([]);
      setError(errorMessage(error_));
    } finally {
      setEntriesLoading(false);
    }
  }, []);

  const open = useCallback(
    async (link: ShareLink) => {
      setMeta(link);
      setError(null);
      setStatus('ready');
      if (link.item_type === 'folder' && link.mode !== 'upload_only') {
        setPath([]);
        await loadEntries(link, link.item_id);
      }
    },
    [loadEntries]
  );

  useEffect(() => {
    if (!token) {
      setStatus('missing');
      return;
    }
    let cancelled = false;
    setStatus('loading');
    setMeta(null);
    setPath([]);
    setEntries([]);
    setError(null);
    setBoxUploads([]);
    getShareMeta(token)
      .then((link) => {
        if (!cancelled) return open(link);
      })
      .catch((error_: unknown) => {
        if (cancelled) return;
        if (error_ instanceof ApiError && requiresPassword(error_)) setStatus('locked');
        else {
          setStatus('missing');
          setError(error_ instanceof ApiError ? error_.message : errorMessage(error_));
        }
      });
    return () => {
      cancelled = true;
    };
  }, [token, open]);

  const unlock = async () => {
    if (!token) return;
    setBusy(true);
    setError(null);
    try {
      await open(await verifySharePassword(token, password));
    } catch (error_) {
      setError(error_ instanceof ApiError && error_.status === 401 ? t('public.wrongPassword') : errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const downloadFile = async (item: Item) => {
    if (!token || !meta || meta.preview_only) return;
    setBusy(true);
    setError(null);
    try {
      const intent: ShareIntent = await mintShareDownload(token, { file_id: item.id });
      startNativeDownload(intent.url, item.name);
    } catch (error_) {
      setError(errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const downloadZip = async (folderId: string) => {
    if (!meta || meta.preview_only) return;
    setBusy(true);
    setError(null);
    try {
      let archive = await createArchive({ folder_ids: [folderId] }, undefined, undefined, { share: meta.id });
      while (archive.state === 'queued' || archive.state === 'preparing') archive = (await getArchive(archive.id, undefined, { share: meta.id })).status;
      if (archive.state !== 'ready') throw new Error(archive.error_type ?? 'archive_failed');
      startNativeDownload(archiveContentUrl(archive.id, meta.id));
    } catch (error_) {
      setError(errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const patchBox = (key: string, changes: Partial<BoxUpload>) => setBoxUploads((current) => current.map((entry) => (entry.key === key ? { ...entry, ...changes } : entry)));

  // The server wants both a session and this browser's share visit, so the
  // session is probed afresh on every click: one that expired while the page
  // stayed open sends the visitor to sign in and come straight back.
  const openSave = async () => {
    if (!token) return;
    setProbing(true);
    setError(null);
    const session = await probeSession();
    setProbing(false);
    if (session.error) {
      setError(session.error);
      return;
    }
    if (!isSignedIn(session)) {
      navigate(loginRedirect(`/s/${token}`));
      return;
    }
    attempt.current = null;
    setSaveError(null);
    setSaveOpen(true);
  };

  const save = async (folderId: string, folderName: string) => {
    if (!token) return;
    if (attempt.current?.folderId !== folderId) attempt.current = { folderId, key: uuid() };
    setSaving(true);
    setSaveError(null);
    try {
      const { result } = await saveShareToDrive(token, { target_folder_id: folderId }, attempt.current.key);
      setSaved({ result, folder: folderName });
      setSaveOpen(false);
    } catch (error_) {
      setSaveError(error_ instanceof ApiError && error_.status === 401 ? t('saveToDrive.signInAgain') : errorMessage(error_));
    } finally {
      setSaving(false);
    }
  };

  const uploadToBox = async (key: string, file: File) => {
    if (!token) return;
    const linkId = meta?.id;
    try {
      const digest = await sha256HexStream(file);
      const { status: session } = await createShareUpload(token, { name: file.name, size_bytes: file.size, sha256: digest });
      patchBox(key, { phase: 'uploading' });
      const totalParts = session.missing_ranges.reduce((sum, range) => sum + range.last - range.first + 1, 0) || 1;
      let done = 0;
      for (const { first, last } of session.missing_ranges) {
        for (let index = first; index <= last; index++) {
          const start = index * session.part_size;
          const part = await shareUploadPart(file, start, Math.min(start + session.part_size, file.size));
          const partDigest = await sha256Hex(await part.arrayBuffer());
          await putShareUploadPart(
            session.id,
            index,
            part,
            partDigest,
            (fraction) => patchBox(key, { percent: Math.round(((done + fraction) / totalParts) * 100) }),
            undefined,
            linkId
          );
          done += 1;
        }
      }
      let body = (await completeShareUpload(session.id, linkId)).body as UploadStatus | UploadReceipt;
      while ('state' in body) {
        if (body.state !== 'committing') throw new Error(t('public.boxUploadFailed'));
        await new Promise((resolve) => setTimeout(resolve, 400));
        body = (await getShareUploadStatus(session.id, linkId)) as unknown as UploadStatus | UploadReceipt;
      }
      patchBox(key, { phase: 'done', percent: 100, received: body.file.name });
    } catch (error_) {
      patchBox(key, { phase: 'error', error: errorMessage(error_) });
    }
  };

  const acceptFiles = (files: File[]) => {
    for (const file of files) {
      const key = `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
      setBoxUploads((current) => [...current, { key, name: file.name, size: file.size, percent: 0, phase: 'hashing' }]);
      void uploadToBox(key, file);
    }
  };

  const onBoxPicked = (event: ChangeEvent<HTMLInputElement>) => {
    acceptFiles(Array.from(event.target.files ?? []));
    event.target.value = '';
  };

  const onDrop = (event: DragEvent) => {
    event.preventDefault();
    setDragging(false);
    acceptFiles(Array.from(event.dataTransfer?.files ?? []));
  };

  const currentFolder = path.at(-1) ?? null;
  const expired = meta?.expires_at ? Date.parse(meta.expires_at) <= Date.now() : false;
  const isBox = meta?.mode === 'upload_only';
  const isFolder = meta?.item_type === 'folder' && !isBox;
  const shareId = meta?.id;
  const isZip = meta ? isZipArchive({ type: 'file', name: meta.item_name }) : false;
  // A collection box shows nothing to copy and a preview-only link must not
  // leave a permanent copy anywhere.
  const canSave = !!meta && !isBox && !meta.preview_only && !expired;

  return (
    <div className="public">
      <div className="public__ambient" aria-hidden="true">
        <span className="public__blob public__blob--one" />
        <span className="public__blob public__blob--two" />
      </div>
      <LanguageSwitcher className="public__lang" />
      <AnimatePresence mode="wait">
        {status === 'loading' ? (
          <motion.div key="loading" className="public__card glass glass--strong" initial={{ opacity: 0, y: 12 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0 }} transition={spring}>
            <Text color="secondary">{t('common.loading')}</Text>
          </motion.div>
        ) : status === 'locked' ? (
          <motion.form
            key="locked"
            className="public__card glass glass--strong public__card--narrow"
            initial={{ opacity: 0, y: 12 }}
            animate={{ opacity: 1, y: 0 }}
            exit={{ opacity: 0 }}
            transition={spring}
            onSubmit={(event) => {
              event.preventDefault();
              void unlock();
            }}
          >
            <span className="public__glyph">
              <Lock size={22} />
            </span>
            <h1 className="public__title">{t('public.lockedTitle')}</h1>
            <Text color="secondary" className="public__subtitle">
              {t('public.lockedHint')}
            </Text>
            {error ? (
              <Text className="share__error" data-testid="public-error">
                {error}
              </Text>
            ) : null}
            <TextInput label={t('login.password')} type="password" value={password} onChange={setPassword} isRequired hasAutoFocus placeholder={t('login.passwordPlaceholder')} data-testid="public-password-input" />
            <Button type="submit" variant="primary" label={t('public.unlock')} isLoading={busy} width="100%" data-testid="public-unlock-btn" />
          </motion.form>
        ) : status === 'missing' || !meta ? (
          <motion.div key="missing" className="public__card glass glass--strong public__card--narrow" initial={{ opacity: 0, y: 12 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0 }} transition={spring}>
            <span className="public__glyph public__glyph--warn">
              <AlertTriangle size={22} />
            </span>
            <h1 className="public__title">{t('public.missingTitle')}</h1>
            <Text color="secondary" className="public__subtitle">
              {t('public.missingHint')}
            </Text>
          </motion.div>
        ) : (
          <motion.div key="ready" className={`public__card glass glass--strong${isFolder ? ' public__card--wide' : ''}`} initial={{ opacity: 0, y: 12 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0 }} transition={spring} data-testid="public-share-card">
            <header className="public__head">
              {isBox ? (
                <span className="public__glyph">
                  <UploadCloud size={22} />
                </span>
              ) : (
                <FileTypeIcon item={{ type: meta.item_type, name: meta.item_name, category: meta.item_type === 'folder' ? 'Folder' : 'Unknown' }} size={28} />
              )}
              <div className="public__heading">
                <h1 className="public__title" data-testid="public-item-name">
                  {meta.item_name}
                </h1>
                <Text size="sm" color="secondary" className="public__meta">
                  {t('public.sharedOn', { date: formatDate(meta.created_at, locale) })}
                  {meta.expires_at ? ` · ${t('share.expires')} ${formatDate(meta.expires_at, locale)}` : ''}
                  {meta.max_downloads ? ` · ${t('share.maxDownloadsValue', { count: meta.max_downloads })}` : ''}
                  {meta.preview_only ? ` · ${t('share.previewOnly')}` : ''}
                </Text>
              </div>
              {canSave ? (
                <Button
                  type="button"
                  variant="primary"
                  className="public__save"
                  label={t('saveToDrive.action')}
                  icon={<HardDriveDownload size={16} />}
                  isLoading={probing}
                  isDisabled={expired}
                  onClick={() => void openSave()}
                  data-testid="public-save-to-drive-btn"
                />
              ) : null}
            </header>
            {saved ? (
              <Banner
                status="success"
                className="public__banner"
                data-testid="public-save-banner"
                title={
                  saved.result.saved_count === 1
                    ? t('saveToDrive.doneOne', { name: saved.result.items[0]?.name ?? meta.item_name, folder: saved.folder })
                    : t('saveToDrive.doneMany', { count: saved.result.saved_count, folder: saved.folder })
                }
                endContent={
                  <Link
                    to={`/files?drive=${encodeURIComponent(saved.result.target_drive_id)}&folder=${encodeURIComponent(saved.result.target_folder_id)}`}
                    className="public__goto"
                    data-testid="public-save-goto-btn"
                  >
                    {t('saveToDrive.goto')}
                  </Link>
                }
                isDismissable
                onDismiss={() => setSaved(null)}
              />
            ) : null}
            {error ? (
              <Text className="share__error" data-testid="public-error">
                {error}
              </Text>
            ) : null}
            {expired ? (
              <Text className="share__error" data-testid="public-expired">
                {t('public.expired')}
              </Text>
            ) : null}

            {isBox ? (
              <section className="box" data-testid="public-collection-box">
                <div
                  className={`box__drop${dragging ? ' box__drop--over' : ''}`}
                  onDragOver={(event) => {
                    event.preventDefault();
                    setDragging(true);
                  }}
                  onDragLeave={() => setDragging(false)}
                  onDrop={onDrop}
                  onClick={() => boxInput.current?.click()}
                  role="button"
                  tabIndex={0}
                  onKeyDown={(event) => {
                    if (event.key === 'Enter' || event.key === ' ') boxInput.current?.click();
                  }}
                  data-testid="public-box-dropzone"
                >
                  <UploadCloud size={30} />
                  <Text weight="medium">{t('public.boxDrop')}</Text>
                  <Text size="sm" color="secondary">
                    {t('public.boxHint')}
                  </Text>
                </div>
                <input ref={boxInput} type="file" multiple hidden data-testid="public-box-file-input" onChange={onBoxPicked} />
                <ul className="box__list" data-testid="public-box-list">
                  {boxUploads.map((entry) => (
                    <li key={entry.key} className="box__item" data-testid="public-box-item" data-phase={entry.phase}>
                      <span className="box__row">
                        <span className="box__name" title={entry.name}>
                          {entry.received ?? entry.name}
                        </span>
                        {entry.phase === 'done' ? (
                          <span className="box__received" data-testid="public-box-receipt">
                            <Check size={14} />
                            {t('public.boxReceived', { name: entry.received ?? entry.name })}
                          </span>
                        ) : (
                          <span className="box__percent">{entry.phase === 'error' ? t('public.boxUploadFailed') : `${entry.percent}%`}</span>
                        )}
                      </span>
                      {entry.phase === 'error' ? (
                        <Text size="sm" className="share__error">
                          {entry.error}
                        </Text>
                      ) : (
                        <ProgressBar value={entry.phase === 'hashing' ? 0 : entry.percent} label={entry.name} isLabelHidden variant={entry.phase === 'done' ? 'success' : 'accent'} />
                      )}
                    </li>
                  ))}
                </ul>
              </section>
            ) : isFolder ? (
              <section className="public__browse" data-testid="public-folder">
                <nav className="crumbs" aria-label="breadcrumb">
                  <button
                    type="button"
                    className="crumbs__item pressable"
                    onClick={() => {
                      setPath([]);
                      if (meta) void loadEntries(meta, meta.item_id);
                    }}
                  >
                    <FolderOpen size={14} />
                    {meta.item_name}
                  </button>
                  {path.map((folder, index) => (
                    <span key={folder.id} className="crumbs__wrap">
                      <span className="crumbs__sep">›</span>
                      {index < path.length - 1 ? (
                        <button
                          type="button"
                          className="crumbs__item pressable"
                          onClick={() => {
                            setPath((current) => current.slice(0, index + 1));
                            if (meta) void loadEntries(meta, folder.id);
                          }}
                        >
                          {folder.name}
                        </button>
                      ) : (
                        <span className="crumbs__item crumbs__item--current">{folder.name}</span>
                      )}
                    </span>
                  ))}
                </nav>
                <div className="public__tools">
                  <Button
                    type="button"
                    variant="secondary"
                    size="sm"
                    label={t('files.downloadZip')}
                    icon={<Download size={14} />}
                    isDisabled={busy || meta.preview_only || entries.length === 0 || expired}
                    isLoading={busy}
                    onClick={() => void downloadZip(currentFolder?.id ?? meta.item_id)}
                    data-testid="public-zip-btn"
                  />
                </div>
                <ResourceList
                  items={entries}
                  view="list"
                  loading={entriesLoading}
                  isSelectable={false}
                  onOpen={(item) => {
                    if (item.type === 'folder') {
                      setPath((current) => [...current, item]);
                      void loadEntries(meta, item.id);
                    } else if (meta.preview_only || PREVIEWABLE.test(item.name)) setViewer(item);
                    // A downloadable ZIP is browsed online rather than pulled
                    // down whole; preview-only links keep the viewer fallback
                    // because the server refuses to list archive entries.
                    else if (isZipArchive(item)) setArchive(item);
                    else void downloadFile(item);
                  }}
                  emptyTitle={t('files.emptyFolder')}
                  quickActions={(item) =>
                    meta.preview_only || expired ? null : (
                      <button type="button" className="rlist__action rlist__action--label pressable" onClick={() => (item.type === 'folder' ? void downloadZip(item.id) : void downloadFile(item))}>
                        {item.type === 'folder' ? t('files.downloadZip') : t('common.download')}
                      </button>
                    )
                  }
                />
              </section>
            ) : (
              <section className="public__file" data-testid="public-file">
                <PublicPreview meta={meta} shareId={meta.id} />
                <div className="public__actions">
                  {meta.preview_only ? (
                    <Text size="sm" color="secondary">
                      {t('public.previewOnlyHint')}
                    </Text>
                  ) : (
                    <>
                      {isZip ? (
                        <Button
                          type="button"
                          variant="secondary"
                          label={t('archivePreview.open')}
                          icon={<FileArchive size={16} />}
                          onClick={() => setArchive({ id: meta.item_id, name: meta.item_name, type: 'file', size: 0 } as Item)}
                          data-testid="public-archive-btn"
                        />
                      ) : null}
                      <Button type="button" variant="primary" label={t('common.download')} icon={<Download size={16} />} isLoading={busy} isDisabled={expired} onClick={() => void downloadFile({ id: meta.item_id, name: meta.item_name, type: 'file' } as Item)} data-testid="public-download-btn" />
                    </>
                  )}
                </div>
              </section>
            )}
            <footer className="public__footer">
              <Link to="/login" className="public__brand">
                OxiCloud
              </Link>
              <Text size="sm" color="secondary">
                {t('public.footer')}
              </Text>
            </footer>
          </motion.div>
        )}
      </AnimatePresence>
      <FileViewerModal file={viewer} share={shareId} onClose={() => setViewer(null)} />
      <ArchivePreviewModal
        file={archive}
        share={shareId}
        canDownload={meta !== null && !meta.preview_only && !expired}
        onDownloadArchive={(item) => void downloadFile(item)}
        onClose={() => setArchive(null)}
      />
      <SaveToDriveModal
        isOpen={saveOpen}
        itemName={meta?.item_name ?? ''}
        error={saveError}
        busy={saving}
        onSave={(folderId, folderName) => void save(folderId, folderName)}
        onClose={() => setSaveOpen(false)}
      />
    </div>
  );
}

function withShare(url: string, shareId: string): string {
  return `${url}?share=${encodeURIComponent(shareId)}`;
}

function PublicPreview({ meta, shareId }: { meta: ShareLink; shareId: string }) {
  const t = useT();
  const name = meta.item_name;
  const ext = name.split('.').pop()?.toLowerCase() ?? '';
  const inline = withShare(`/api/files/${encodeURIComponent(meta.item_id)}`, shareId);
  if (['png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'avif'].includes(ext)) return <img className="public__media" src={withShare(`/api/web/files/${encodeURIComponent(meta.item_id)}/preview`, shareId)} alt={name} />;
  if (['mp4', 'webm', 'mov', 'm4v'].includes(ext)) return <video className="public__media" src={inline} controls playsInline />;
  if (['mp3', 'wav', 'flac', 'ogg', 'm4a', 'aac'].includes(ext)) return <audio className="public__audio" src={inline} controls />;
  if (ext === 'pdf') return <iframe className="public__frame" src={inline} title={name} />;
  return (
    <div className="public__fallback">
      <FileTypeIcon item={{ type: 'file', name, category: 'Unknown' }} size={40} />
      <Text size="sm" color="secondary">
        {t('public.noPreview')}
      </Text>
    </div>
  );
}
