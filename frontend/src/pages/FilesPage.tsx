import {
  ArrowUpDown,
  ChevronDown,
  ChevronRight,
  Copy,
  Download,
  FolderInput,
  FolderPlus,
  History,
  LayoutGrid,
  List,
  MoreHorizontal,
  Pencil,
  Search,
  Share2,
  Star,
  Trash2,
  Upload,
  UploadCloud,
  X
} from 'lucide-react';
import { AnimatePresence, motion } from 'motion/react';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ChangeEvent, DragEvent, ReactNode } from 'react';
import { Link, useLocation, useNavigate, useParams } from 'react-router-dom';
import { Banner } from '@astryxdesign/core/Banner';
import { Heading } from '@astryxdesign/core/Heading';
import { ApiError, errorMessage } from '../api/client';
import { batchTrash, copyBatch, moveFile, renameFile } from '../api/files';
import { createFolder, getFolderAncestors, listFolderResources, moveFolder, renameFolder } from '../api/folders';
import { toggleFavorite } from '../api/library';
import { connectRealtime, rpcFrame, type RealtimeConnection } from '../api/realtime';
import type { Ancestor, Item } from '../api/types';
import { ConfirmDialog, PromptDialog } from '../components/Modal';
import { ArchivePreviewModal } from '../components/ArchivePreviewModal';
import { FloatingMenu, useMenu, type MenuItem } from '../components/Menu';
import { ResourceList, sortItems, type SortKey, type SortSpec, type ViewMode } from '../components/ResourceList';
import { ShareDialog } from '../components/ShareDialog';
import { VersionHistoryDialog } from '../components/VersionHistoryDialog';
import { FolderPickerDialog } from '../components/FolderPickerDialog';
import { FileViewerModal } from '../components/FileViewerModal';
import { useT } from '../i18n';
import { downloadSelection } from '../lib/downloads';
import { isZipArchive, matchesCategory } from '../lib/fileTypes';
import { spring } from '../lib/ui';
import { relativePathOf, type PickedFile } from '../lib/uploadPipeline';
import { loadDrives, useDrives } from '../state/drives';
import { useSession } from '../state/session';
import { useUploadPipeline } from './useUploadPipeline';
import { BootPage } from './PlaceholderPage';
import './pages.css';
import './files.css';

const PILLS: { key: string; label: string }[] = [
  { key: '', label: 'category.all' },
  { key: 'image', label: 'category.image' },
  { key: 'doc', label: 'category.doc' },
  { key: 'video', label: 'category.video' },
  { key: 'audio', label: 'category.audio' },
  { key: 'other', label: 'category.other' }
];

const SORT_LABELS: Record<SortKey, { asc: string; desc: string }> = {
  name: { asc: 'files.sortNameAsc', desc: 'files.sortNameDesc' },
  size: { asc: 'files.sortSizeAsc', desc: 'files.sortSizeDesc' },
  modified: { asc: 'files.sortOldest', desc: 'files.sortNewest' }
};

const VIEW_KEY = 'oxi-view-mode';

function readView(): ViewMode {
  try {
    return localStorage.getItem(VIEW_KEY) === 'grid' ? 'grid' : 'list';
  } catch {
    return 'list';
  }
}

async function readEntry(entry: FileSystemEntry, prefix: string, out: PickedFile[]): Promise<void> {
  if (entry.isFile) {
    await new Promise<void>((resolve) => {
      (entry as FileSystemFileEntry).file(
        (file) => {
          out.push({ file, relativePath: prefix + file.name });
          resolve();
        },
        () => resolve()
      );
    });
    return;
  }
  if (entry.isDirectory) {
    const reader = (entry as FileSystemDirectoryEntry).createReader();
    const readBatch = (): Promise<void> =>
      new Promise<void>((resolve) => {
        reader.readEntries(
          async (batch) => {
            if (!batch.length) return resolve();
            for (const child of batch) await readEntry(child, `${prefix}${entry.name}/`, out);
            await readBatch();
            resolve();
          },
          () => resolve()
        );
      });
    await readBatch();
  }
}

/** `/files` and `/files/:folderId` — the flagship Baidu Netdisk workspace. */
export function FilesPage() {
  const t = useT();
  const navigate = useNavigate();
  const { folderId: pathFolder } = useParams<{ folderId: string }>();
  const query = useQueryParams();
  const drives = useDrives();
  const session = useSession();
  const config = session.config;

  const driveId = query.drive;
  const folderId = pathFolder ?? query.folder ?? undefined;
  const cat = query.cat || undefined;

  useEffect(() => {
    if (drives.drives.length === 0 && !drives.loading) void loadDrives().catch(() => undefined);
  }, [drives.drives.length, drives.loading]);

  const drive = useMemo(() => (driveId ? (drives.drives.find((d) => d.id === driveId) ?? null) : drives.personal), [driveId, drives.drives, drives.personal]);
  const currentFolderId = folderId ?? drive?.root_folder_id ?? null;

  const [items, setItems] = useState<Item[]>([]);
  const [ancestors, setAncestors] = useState<Ancestor[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [view, setView] = useState<ViewMode>(readView);
  const [search, setSearch] = useState('');
  const [sort, setSort] = useState<SortSpec>({ key: 'name', dir: 'asc' });
  const requestId = useRef(0);

  const load = useCallback(
    async (quiet = false) => {
      if (!currentFolderId) return;
      const id = ++requestId.current;
      if (!quiet) setLoading(true);
      setError(null);
      try {
        const [listing, chain] = await Promise.all([
          listFolderResources(currentFolderId, { limit: 200 }),
          folderId ? getFolderAncestors(folderId).then((r) => r.data.ancestors) : Promise.resolve([])
        ]);
        if (id !== requestId.current) return;
        setItems(listing.data.items);
        setAncestors(chain);
        setSelected((prev) => new Set([...prev].filter((key) => listing.data.items.some((item) => item.id === key))));
      } catch (error_) {
        if (id === requestId.current) setError(error_ instanceof ApiError ? error_.message : t('common.unknownError'));
      } finally {
        if (id === requestId.current) setLoading(false);
      }
    },
    [currentFolderId, folderId, t]
  );

  const refreshTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const refreshSoon = useCallback(() => {
    clearTimeout(refreshTimer.current);
    refreshTimer.current = setTimeout(() => void load(true), 150);
  }, [load]);

  useEffect(() => {
    setItems([]);
    setAncestors([]);
    setSelected(new Set());
    setSearch('');
    if (!currentFolderId) {
      setLoading(false);
      return;
    }
    setLoading(true);
    void load();
    return () => clearTimeout(refreshTimer.current);
  }, [load, currentFolderId, refreshTimer]);

  useEffect(() => {
    if (!currentFolderId) return;
    const controller = new AbortController();
    const topic = `folder:${currentFolderId}`;
    let connection: RealtimeConnection | undefined;
    let timer: ReturnType<typeof setTimeout> | undefined;
    connectRealtime(
      (frame) => {
        const event = frame as { method?: string; params?: { topic?: string } } | null;
        if (event?.method !== 'rt.event' || event.params?.topic !== topic) return;
        clearTimeout(timer);
        timer = setTimeout(() => void load(true), 250);
      },
      undefined,
      controller.signal
    )
      .then((opened) => {
        connection = opened;
        opened.socket.addEventListener('open', () => opened.socket.send(rpcFrame(1, 'rt.subscribe', { topic })));
      })
      .catch(() => undefined);
    return () => {
      controller.abort();
      connection?.close();
      clearTimeout(timer);
    };
  }, [currentFolderId, load]);

  const pipeline = useUploadPipeline({
    folderId: currentFolderId,
    driveId: drive?.id ?? driveId ?? null,
    refreshSoon,
    onError: (message, code) => setActionError(code === 'kind_conflict' ? t('files.kindConflict', { names: message }) : t('files.uploadFailed', { message }))
  });

  const [viewerFile, setViewerFile] = useState<Item | null>(null);
  const [archiveFile, setArchiveFile] = useState<Item | null>(null);
  const [shareItems, setShareItems] = useState<Item[]>([]);
  const [historyFile, setHistoryFile] = useState<Item | null>(null);
  const [newFolderOpen, setNewFolderOpen] = useState(false);
  const [renameTarget, setRenameTarget] = useState<Item | null>(null);
  const [picker, setPicker] = useState<{ mode: 'move' | 'copy'; items: Item[] } | null>(null);
  const [deleteTargets, setDeleteTargets] = useState<Item[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [packing, setPacking] = useState(false);
  const [nameError, setNameError] = useState<string | null>(null);
  const [dragging, setDragging] = useState(false);
  const dragDepth = useRef(0);
  const fileInput = useRef<HTMLInputElement>(null);
  const folderInput = useRef<HTMLInputElement>(null);
  const menu = useMenu();

  const visible = useMemo(
    () =>
      sortItems(
        items.filter((item) => (cat ? item.type === 'file' && matchesCategory(item, cat) : true)).filter((item) => !search.trim() || item.name.toLowerCase().includes(search.trim().toLowerCase())),
        sort
      ),
    [items, cat, search, sort]
  );
  const selectedItems = items.filter((item) => selected.has(item.id));

  const withQuery = (path: string, extra: Record<string, string | undefined> = {}) => {
    const params = new URLSearchParams();
    const merged: Record<string, string | undefined> = { drive: driveId, cat, ...extra };
    for (const [key, value] of Object.entries(merged)) if (value) params.set(key, value);
    const suffix = params.toString();
    return suffix ? `${path}?${suffix}` : path;
  };
  const folderLink = (id: string) => withQuery(`/files/${encodeURIComponent(id)}`);
  const rootLink = withQuery('/files', { cat: undefined });
  const pillLink = (key: string) => withQuery(folderId ? `/files/${encodeURIComponent(folderId)}` : '/files', { cat: key || undefined });

  const toggle = (id: string, checked: boolean) =>
    setSelected((prev) => {
      const next = new Set(prev);
      if (checked) next.add(id);
      else next.delete(id);
      return next;
    });
  const selectAll = (checked: boolean) => setSelected(checked ? new Set(visible.map((item) => item.id)) : new Set());
  const toggleView = () =>
    setView((current) => {
      const next = current === 'list' ? 'grid' : 'list';
      try {
        localStorage.setItem(VIEW_KEY, next);
      } catch {
        // Storage unavailable: the choice still applies for this session.
      }
      return next;
    });
  const onSortKey = (key: SortKey) => setSort((current) => (current.key === key ? { key, dir: current.dir === 'asc' ? 'desc' : 'asc' } : { key, dir: key === 'modified' ? 'desc' : 'asc' }));

  // A ZIP opens in the read-only archive browser instead of the viewer's
  // "cannot preview" card; everything else keeps the inline viewer.
  const open = (item: Item) => {
    if (item.type === 'folder') navigate(folderLink(item.id));
    else if (isZipArchive(item)) setArchiveFile(item);
    else setViewerFile(item);
  };

  const onPicked = (event: ChangeEvent<HTMLInputElement>) => {
    const files = Array.from(event.target.files ?? []);
    event.target.value = '';
    void pipeline.ingest(files.map((file) => ({ file, relativePath: relativePathOf(file) })));
  };

  const onDrop = async (event: DragEvent) => {
    event.preventDefault();
    dragDepth.current = 0;
    setDragging(false);
    const transfer = event.dataTransfer;
    if (!transfer) return;
    const fallback = Array.from(transfer.files).map((file) => ({ file, relativePath: file.name }));
    const picked: PickedFile[] = [];
    const entries = Array.from(transfer.items)
      .map((item) => (item.webkitGetAsEntry ? item.webkitGetAsEntry() : null))
      .filter((entry): entry is FileSystemEntry => entry !== null);
    if (entries.length) await Promise.all(entries.map((entry) => readEntry(entry, '', picked)));
    await pipeline.ingest(picked.length ? picked : fallback);
  };

  /** One file → native download; anything else → polled server ZIP. Every call is recorded in the transfer center with this folder as its origin. */
  const runDownload = async (targets: Item[]) => {
    if (!config || !targets.length) return;
    setPacking(true);
    try {
      await downloadSelection(targets, { config, folderId: currentFolderId, driveId: drive?.id ?? driveId ?? null });
    } catch (error_) {
      setActionError(errorMessage(error_));
    } finally {
      setPacking(false);
    }
  };

  const createNewFolder = async (name: string) => {
    if (!currentFolderId) return;
    setNameError(null);
    setBusy(true);
    try {
      await createFolder(name, currentFolderId);
      setNewFolderOpen(false);
      setNotice(t('files.folderCreated', { name }));
      await load(true);
    } catch (error_) {
      setNameError(errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const doRename = async (name: string) => {
    if (!renameTarget) return;
    setNameError(null);
    setBusy(true);
    try {
      await (renameTarget.type === 'folder' ? renameFolder(renameTarget.id, name) : renameFile(renameTarget.id, name));
      setRenameTarget(null);
      await load(true);
    } catch (error_) {
      setNameError(errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const doDelete = async () => {
    const targets = deleteTargets ?? [];
    if (!targets.length) return;
    setBusy(true);
    try {
      await batchTrash({
        file_ids: targets.filter((item) => item.type === 'file').map((item) => item.id),
        folder_ids: targets.filter((item) => item.type === 'folder').map((item) => item.id)
      });
      setDeleteTargets(null);
      setSelected(new Set());
      setNotice(t('files.deleted', { count: targets.length }));
      await load(true);
    } catch (error_) {
      setActionError(errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const applyPicker = async (target: string) => {
    if (!picker) return;
    setBusy(true);
    try {
      if (picker.mode === 'move') {
        for (const item of picker.items) await (item.type === 'folder' ? moveFolder(item.id, target) : moveFile(item.id, target));
      } else {
        const files = picker.items.filter((item) => item.type === 'file').map((item) => item.id);
        const folders = picker.items.filter((item) => item.type === 'folder').map((item) => item.id);
        if (files.length) await copyBatch('file', { file_ids: files, target_folder_id: target });
        if (folders.length) await copyBatch('folder', { folder_ids: folders, target_folder_id: target });
      }
      setPicker(null);
      setSelected(new Set());
      setNotice(picker.mode === 'move' ? t('files.moved') : t('files.copied'));
      await load(true);
    } catch (error_) {
      setActionError(errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const favorite = async (item: Item) => {
    await toggleFavorite(item).catch((error_: unknown) => setActionError(errorMessage(error_)));
    await load(true);
  };

  const contextItems = (item: Item): MenuItem[] => {
    const targets = selected.has(item.id) ? selectedItems : [item];
    const single = targets.length === 1 ? targets[0] : undefined;
    return [
      single?.type === 'folder'
        ? { id: 'zip', label: t('files.downloadZip'), icon: <Download size={15} />, testId: 'files-ctx-download-zip-item', onSelect: () => void runDownload([single]) }
        : {
            id: 'download',
            label: targets.length > 1 ? t('files.downloadZip') : t('common.download'),
            icon: <Download size={15} />,
            testId: 'files-ctx-download-item',
            onSelect: () => void runDownload(targets)
          },
      { id: 'share', label: t('common.share'), icon: <Share2 size={15} />, onSelect: () => setShareItems(targets) },
      { id: 'rename', label: t('common.rename'), icon: <Pencil size={15} />, disabled: !single, onSelect: () => single && setRenameTarget(single) },
      { id: 'move', label: t('files.moveTo'), icon: <FolderInput size={15} />, onSelect: () => setPicker({ mode: 'move', items: targets }) },
      { id: 'copy', label: t('files.copyTo'), icon: <Copy size={15} />, onSelect: () => setPicker({ mode: 'copy', items: targets }) },
      ...(single?.type === 'file' ? [{ id: 'history', label: t('files.versionHistory'), icon: <History size={15} />, onSelect: () => setHistoryFile(single) }] : []),
      { id: 'favorite', label: single?.is_favorite ? t('files.unfavorite') : t('files.favorite'), icon: <Star size={15} />, disabled: !single, onSelect: () => single && void favorite(single) },
      { id: 'delete', label: t('common.delete'), icon: <Trash2 size={15} />, danger: true, onSelect: () => setDeleteTargets(targets) }
    ];
  };

  const uploadMenu = (): MenuItem[] => [
    { id: 'files', label: t('files.uploadFiles'), icon: <Upload size={15} />, onSelect: () => fileInput.current?.click() },
    { id: 'folder', label: t('files.uploadFolder'), icon: <FolderPlus size={15} />, onSelect: () => folderInput.current?.click() }
  ];
  const sortMenu = (): MenuItem[] =>
    (['name', 'size', 'modified'] as SortKey[]).flatMap((key) =>
      (['asc', 'desc'] as const).map((dir) => ({
        id: `${key}-${dir}`,
        label: t(SORT_LABELS[key][dir]),
        icon: sort.key === key && sort.dir === dir ? <span className="menu__check" /> : undefined,
        onSelect: () => setSort({ key, dir })
      }))
    );

  const quickActions = (item: Item): ReactNode => (
    <>
      <button type="button" className="rlist__action rlist__action--label pressable" onClick={() => setShareItems([item])} aria-label={t('common.share')}>
        {t('common.share')}
      </button>
      <button type="button" className="rlist__action rlist__action--label pressable" onClick={() => void runDownload([item])} aria-label={t('common.download')} data-testid="files-quick-download-btn">
        {t('common.download')}
      </button>
      {item.type === 'file' ? (
        <button type="button" className="rlist__action rlist__action--label pressable" onClick={() => setHistoryFile(item)} aria-label={t('files.versionHistory')}>
          {t('files.versionHistory')}
        </button>
      ) : null}
      <button type="button" className="rlist__action pressable" aria-label={t('common.more')} title={t('common.more')} onClick={(event) => menu.openFrom(event, contextItems(item))}>
        <MoreHorizontal size={16} />
      </button>
    </>
  );

  const actionMessage = error ?? actionError;

  return (
    <div
      className="page files"
      onDragEnter={(event) => {
        if (!event.dataTransfer?.types.includes('Files')) return;
        event.preventDefault();
        dragDepth.current += 1;
        setDragging(true);
      }}
      onDragOver={(event) => {
        if (!event.dataTransfer?.types.includes('Files')) return;
        event.preventDefault();
      }}
      onDragLeave={() => {
        dragDepth.current = Math.max(0, dragDepth.current - 1);
        if (dragDepth.current === 0) setDragging(false);
      }}
      onDrop={(event) => void onDrop(event)}
    >
      <input ref={fileInput} type="file" multiple hidden data-testid="files-upload-file-input" onChange={onPicked} />
      <input
        ref={folderInput}
        type="file"
        multiple
        hidden
        data-testid="files-upload-folder-input"
        {...({ webkitdirectory: '', directory: '' } as Record<string, string>)}
        onChange={onPicked}
      />

      <div className="files__capsule glass glass--strong">
        <AnimatePresence initial={false} mode="wait">
          {selected.size > 0 ? (
            <motion.div key="selection" className="capsule-bar" initial={{ opacity: 0, y: 8 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -8 }} transition={spring}>
              <span className="capsule-bar__count" data-testid="files-selected-count">
                {t('files.selected', { count: selected.size })}
              </span>
              <button type="button" className="capsule capsule--primary pressable" onClick={() => void runDownload(selectedItems)} disabled={packing} data-testid="files-batch-download-btn">
                <Download size={15} />
                {packing ? t('files.packing') : t('common.download')}
              </button>
              <button type="button" className="capsule pressable" onClick={() => setShareItems(selectedItems)}>
                <Share2 size={15} />
                {t('common.share')}
              </button>
              <button type="button" className="capsule pressable" onClick={() => setPicker({ mode: 'move', items: selectedItems })}>
                <FolderInput size={15} />
                {t('files.moveTo')}
              </button>
              <button type="button" className="capsule pressable" onClick={() => setPicker({ mode: 'copy', items: selectedItems })}>
                <Copy size={15} />
                {t('files.copyTo')}
              </button>
              {selected.size === 1 ? (
                <button type="button" className="capsule pressable" onClick={() => setRenameTarget(selectedItems[0] ?? null)}>
                  <Pencil size={15} />
                  {t('common.rename')}
                </button>
              ) : null}
              <button type="button" className="capsule capsule--danger pressable" onClick={() => setDeleteTargets(selectedItems)}>
                <Trash2 size={15} />
                {t('common.delete')}
              </button>
              <button type="button" className="capsule-bar__clear pressable" onClick={() => setSelected(new Set())} aria-label={t('files.clearSelection')} title={t('files.clearSelection')}>
                <X size={16} />
              </button>
            </motion.div>
          ) : (
            <motion.div key="default" className="capsule-bar" initial={{ opacity: 0, y: 8 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -8 }} transition={spring}>
              <div className="split">
                <button type="button" className="capsule capsule--primary pressable" onClick={() => fileInput.current?.click()} data-testid="files-upload-btn">
                  <UploadCloud size={15} />
                  {t('files.upload')}
                </button>
                <button type="button" className="capsule capsule--primary split__chevron pressable" aria-label={t('files.uploadMore')} title={t('files.uploadMore')} onClick={(event) => menu.openFrom(event, uploadMenu())} data-testid="files-upload-more-btn">
                  <ChevronDown size={14} />
                </button>
              </div>
              <button type="button" className="capsule pressable" onClick={() => setNewFolderOpen(true)} data-testid="files-new-folder-btn">
                <FolderPlus size={15} />
                {t('files.newFolder')}
              </button>
              <span className="capsule-bar__spacer" />
              <label className="search-pill">
                <Search size={14} />
                <input value={search} onChange={(event) => setSearch(event.target.value)} placeholder={t('files.searchInFolder')} aria-label={t('common.search')} data-testid="files-search-input" />
                {search ? (
                  <button type="button" className="search-pill__clear pressable" onClick={() => setSearch('')} aria-label={t('common.clear')}>
                    <X size={13} />
                  </button>
                ) : null}
              </label>
              <button type="button" className="capsule pressable" onClick={(event) => menu.openFrom(event, sortMenu())} aria-label={t('files.sort')} data-testid="files-sort-btn">
                <ArrowUpDown size={15} />
                <span className="capsule__label">{t(SORT_LABELS[sort.key][sort.dir])}</span>
                <ChevronDown size={13} />
              </button>
              <button
                type="button"
                className="capsule capsule--icon pressable"
                onClick={toggleView}
                data-testid="display-mode-view-toggle-btn"
                aria-label={view === 'list' ? t('files.viewGrid') : t('files.viewList')}
                title={view === 'list' ? t('files.viewGrid') : t('files.viewList')}
              >
                {view === 'list' ? <LayoutGrid size={16} /> : <List size={16} />}
              </button>
            </motion.div>
          )}
        </AnimatePresence>
      </div>

      <div className="files-bar">
        <header className="page__header files-bar__head">
          <Heading level={2} className="page__title">
            {ancestors.at(-1)?.name ?? drive?.name ?? t('files.title')}
          </Heading>
          <nav className="crumbs" aria-label="breadcrumb">
            <Link to={rootLink} className="crumbs__item pressable">
              {drive?.name ?? t('files.root')}
            </Link>
            {ancestors.map((ancestor, index) =>
              index < ancestors.length - 1 ? (
                <span key={ancestor.id} className="crumbs__wrap">
                  <ChevronRight size={14} className="crumbs__sep" />
                  <Link to={folderLink(ancestor.id)} className="crumbs__item pressable">
                    {ancestor.name}
                  </Link>
                </span>
              ) : (
                <span key={ancestor.id} className="crumbs__wrap">
                  <ChevronRight size={14} className="crumbs__sep" />
                  <span className="crumbs__item crumbs__item--current">{ancestor.name}</span>
                </span>
              )
            )}
            {cat ? (
              <span className="crumbs__wrap">
                <ChevronRight size={14} className="crumbs__sep" />
                <span className="crumbs__item crumbs__item--current">{t(`category.${cat}`)}</span>
              </span>
            ) : null}
          </nav>
        </header>
        <div className="pills" role="tablist" aria-label={t('files.categories')}>
          {PILLS.map((pill) => (
            <Link key={pill.key || 'all'} to={pillLink(pill.key)} className={`pill pressable${(cat ?? '') === pill.key ? ' pill--active' : ''}`} role="tab" aria-selected={(cat ?? '') === pill.key}>
              {t(pill.label)}
            </Link>
          ))}
        </div>
      </div>

      <div className="page__body">
        {notice ? <Banner status="success" title={notice} isDismissable onDismiss={() => setNotice(null)} className="files__banner" /> : null}
        {actionMessage ? <Banner status="error" title={actionMessage} isDismissable         onDismiss={() => {
          setError(null);
          setActionError(null);
        }} className="files__banner" /> : null}
        {!currentFolderId && drives.loading ? (
          <BootPage />
        ) : !currentFolderId ? (
          <div className="page__empty">{t('common.empty')}</div>
        ) : (
          <ResourceList
            items={visible}
            view={view}
            selected={selected}
            onToggle={toggle}
            onSelectAll={selectAll}
            onOpen={open}
            onContext={(item, x, y) => menu.openAt(x, y, contextItems(item), <span className="menu__name">{item.name}</span>)}
            quickActions={quickActions}
            sort={sort}
            onSort={onSortKey}
            emptyTitle={cat || search ? t('files.noMatches') : t('files.emptyFolder')}
            emptyDescription={cat || search ? undefined : t('files.emptyFolderHint')}
            loading={loading}
          />
        )}
      </div>

      <AnimatePresence>
        {dragging ? (
          <motion.div className="dropzone" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }} transition={spring} aria-hidden="true">
            <div className="dropzone__card glass glass--strong">
              <UploadCloud size={36} />
              <span className="dropzone__title">{t('files.dropToUpload')}</span>
            </div>
          </motion.div>
        ) : null}
      </AnimatePresence>

      {menu.menu ? <FloatingMenu menu={menu.menu} onClose={menu.close} /> : null}
      {pipeline.dialog}
      <FileViewerModal file={viewerFile} onClose={() => setViewerFile(null)} />
      <ArchivePreviewModal file={archiveFile} onClose={() => setArchiveFile(null)} />
      <ShareDialog items={shareItems} onClose={() => setShareItems([])} />
      <VersionHistoryDialog file={historyFile} onClose={() => setHistoryFile(null)} onRestored={() => void load(true)} />
      <PromptDialog isOpen={newFolderOpen} title={t('files.newFolder')} label={t('files.newFolderName')} submitLabel={t('common.save')} busy={busy} error={nameError} onSubmit={createNewFolder} onClose={() => setNewFolderOpen(false)} testId="new-folder-dialog" inputTestId="new-folder-name-input" />
      <PromptDialog
        isOpen={renameTarget !== null}
        title={t('common.rename')}
        label={t('files.newFolderName')}
        initialValue={renameTarget?.name ?? ''}
        submitLabel={t('common.save')}
        busy={busy}
        error={nameError}
        onSubmit={doRename}
        onClose={() => setRenameTarget(null)}
        testId="rename-dialog"
        inputTestId="rename-input"
      />
      <FolderPickerDialog
        isOpen={picker !== null}
        title={picker?.mode === 'move' ? t('files.moveTo') : t('files.copyTo')}
        description={picker?.mode === 'move' ? t('files.moveHint') : t('files.copyHint')}
        excluded={picker ? (picker.mode === 'move' ? [...picker.items.map((item) => item.id), currentFolderId ?? ''] : picker.items.map((item) => item.id)) : []}
        onPick={(target) => void applyPicker(target)}
        onClose={() => setPicker(null)}
      />
      <ConfirmDialog
        isOpen={deleteTargets !== null}
        title={t('files.deleteTitle', { count: deleteTargets?.length ?? 0 })}
        message={t('files.deleteHint')}
        confirmLabel={t('common.delete')}
        busy={busy}
        onConfirm={doDelete}
        onClose={() => setDeleteTargets(null)}
        testId="delete-dialog"
      />
    </div>
  );
}

function useQueryParams(): Record<string, string | undefined> {
  const location = useLocation();
  return useMemo(() => Object.fromEntries(new URLSearchParams(location.search).entries()), [location.search]);
}
