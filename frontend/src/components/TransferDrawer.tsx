import { Download, FolderOpen, Inbox, Pause, Play, RotateCw, X } from 'lucide-react';
import { AnimatePresence, motion, useReducedMotion, type Transition } from 'motion/react';
import { useEffect, useRef, type ReactNode } from 'react';
import { useNavigate } from 'react-router-dom';
import { ProgressBar } from '@astryxdesign/core/ProgressBar';
import { useLocale, useT } from '../i18n';
import { UPLOAD_PHASE_LABEL, formatBytes, formatDateTime, crossfade, spring } from '../lib/ui';
import { cancelTransfer, pauseTransfer, removeTransfer, resumeTransfer, retryTransfer, type Transfer } from '../state/uploads';
import {
  activeDownloadCount,
  clearCompletedTransfers,
  closeTransferDrawer,
  completedDownloads,
  completedUploads,
  pendingUploads,
  redownload,
  removeDownload,
  setTransferTab,
  useTransferCenter,
  type DownloadTask,
  type TransferTab
} from '../state/transfers';
import { FileTypeIcon } from './FileTypeIcon';
import './transferDrawer.css';

/** Apple momentum: a touch of bounce (damping ≈ 0.8) that settles in ~0.3s. */
const fluid: Transition = { type: 'spring', bounce: 0.2, visualDuration: 0.3 };
const settle: Transition = { type: 'spring', bounce: 0.15, visualDuration: 0.25 };
const instant: Transition = { duration: 0 };

function fileIcon(name: string, category = 'Unknown') {
  return (
    <span className="tdrawer__icon">
      <FileTypeIcon item={{ type: 'file', name, category }} />
    </span>
  );
}

function IconButton({ label, testId, onClick, children }: { label: string; testId: string; onClick: () => void; children: ReactNode }) {
  return (
    <button type="button" className="tdrawer__btn pressable" onClick={onClick} aria-label={label} title={label} data-testid={testId}>
      {children}
    </button>
  );
}

function TextButton({ label, testId, onClick, children }: { label: string; testId: string; onClick: () => void; children: ReactNode }) {
  return (
    <button type="button" className="tdrawer__btn tdrawer__btn--label pressable" onClick={onClick} title={label} data-testid={testId}>
      {children}
      <span>{label}</span>
    </button>
  );
}

type Locate = (target: { folderId: string | null; driveId: string | null }) => void;

function UploadRow({ transfer, transition }: { transfer: Transfer; transition: Transition }) {
  const t = useT();
  const running = transfer.upload.isRunning;
  const paused = transfer.phase === 'paused';
  const failed = transfer.phase === 'error';
  const live = transfer.phase === 'uploading' && transfer.bytesPerSec > 0;
  const status = live ? t('transfers.speed', { speed: formatBytes(transfer.bytesPerSec) }) : failed ? (transfer.error ?? t('transfers.failed')) : t(UPLOAD_PHASE_LABEL[transfer.phase]);
  return (
    <motion.li layout initial={{ opacity: 0, y: 8 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: 8 }} transition={transition} className={`tdrawer__row${failed ? ' tdrawer__row--error' : ''}`} data-testid="transfer-row">
      {fileIcon(transfer.name)}
      <div className="tdrawer__main">
        <span className="tdrawer__name" title={transfer.name}>
          {transfer.name}
        </span>
        <ProgressBar
          value={Math.round(transfer.fraction * 100)}
          label={transfer.name}
          isLabelHidden
          variant={failed ? 'error' : paused ? 'neutral' : 'accent'}
        />
        <div className="tdrawer__meta">
          <span>
            {t('transfers.progress', { done: formatBytes(transfer.confirmedBytes), total: formatBytes(transfer.size) })}
          </span>
          <span className={`tdrawer__state${failed ? ' tdrawer__state--error' : live ? ' tdrawer__state--live' : ''}`} title={failed ? status : undefined}>
            {status}
          </span>
        </div>
      </div>
      <div className="tdrawer__tools">
        {running ? (
          <IconButton label={t('transfers.pause')} testId="transfer-pause-btn" onClick={() => pauseTransfer(transfer.key)}>
            <Pause size={15} />
          </IconButton>
        ) : null}
        {paused ? (
          <IconButton label={t('transfers.resume')} testId="transfer-resume-btn" onClick={() => void resumeTransfer(transfer.key).catch(() => undefined)}>
            <Play size={15} />
          </IconButton>
        ) : null}
        {failed && transfer.retryable ? (
          <TextButton label={t('transfers.retry')} testId="transfer-retry-btn" onClick={() => void retryTransfer(transfer.key).catch(() => undefined)}>
            <RotateCw size={13} />
          </TextButton>
        ) : null}
        {running || paused ? (
          <IconButton label={t('transfers.cancel')} testId="transfer-cancel-btn" onClick={() => void cancelTransfer(transfer.key).catch(() => undefined)}>
            <X size={15} />
          </IconButton>
        ) : null}
        {failed ? (
          <IconButton label={t('transfers.remove')} testId="transfer-remove-btn" onClick={() => removeTransfer(transfer.key)}>
            <X size={15} />
          </IconButton>
        ) : null}
      </div>
    </motion.li>
  );
}

function DownloadRow({ task, transition }: { task: DownloadTask; transition: Transition }) {
  const t = useT();
  const packing = task.status === 'preparing' || task.status === 'ready';
  const failed = task.status === 'error';
  const status = failed
    ? (task.error ?? t('transfers.failed'))
    : task.status === 'preparing'
      ? t('transfers.preparing')
      : task.status === 'ready'
        ? t('transfers.ready')
        : t('transfers.done');
  return (
    <motion.li layout initial={{ opacity: 0, y: 8 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: 8 }} transition={transition} className={`tdrawer__row${failed ? ' tdrawer__row--error' : ''}`} data-testid="transfer-download-row">
      {packing ? (
        <span className="tdrawer__icon tdrawer__icon--spin">
          <span className="tdrawer__spinner" aria-hidden="true" />
        </span>
      ) : (
        fileIcon(task.name, task.kind === 'archive' ? 'Archive' : 'Unknown')
      )}
      <div className="tdrawer__main">
        <span className="tdrawer__name" title={task.name}>
          {task.name}
        </span>
        {packing ? <ProgressBar isIndeterminate label={task.name} isLabelHidden variant="accent" /> : null}
        <div className="tdrawer__meta">
          <span>{formatBytes(task.size)}</span>
          <span className={`tdrawer__state${failed ? ' tdrawer__state--error' : packing ? ' tdrawer__state--live' : ''}`} title={failed ? status : undefined}>
            {status}
          </span>
        </div>
      </div>
      <div className="tdrawer__tools">
        {!packing && !failed && task.downloadUrl ? (
          <TextButton label={t('transfers.redownload')} testId="transfer-redownload-btn" onClick={() => redownload(task.key)}>
            <Download size={13} />
          </TextButton>
        ) : null}
        {!packing ? (
          <IconButton label={t('transfers.remove')} testId="transfer-remove-btn" onClick={() => removeDownload(task.key)}>
            <X size={15} />
          </IconButton>
        ) : null}
      </div>
    </motion.li>
  );
}

interface CompletedEntry {
  id: string;
  upload: boolean;
  name: string;
  size: number | null;
  folderId: string | null;
  driveId: string | null;
  completedAt: number;
}

function CompletedRow({ entry, transition, onLocate }: { entry: CompletedEntry; transition: Transition; onLocate: Locate }) {
  const t = useT();
  const locale = useLocale();
  return (
    <motion.li layout initial={{ opacity: 0, y: 8 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: 8 }} transition={transition} className="tdrawer__row" data-testid="transfer-completed-row">
      {fileIcon(entry.name, entry.upload ? 'Unknown' : 'Archive')}
      <div className="tdrawer__main">
        <span className="tdrawer__name" title={entry.name}>
          {entry.name}
        </span>
        <div className="tdrawer__meta">
          <span>
            {formatDateTime(new Date(entry.completedAt).toISOString(), locale)}
            {entry.size === null ? '' : ` · ${formatBytes(entry.size)}`}
          </span>
        </div>
      </div>
      <div className="tdrawer__tools">
        <span className="tdrawer__kind">{t(entry.upload ? 'transfers.kindUpload' : 'transfers.kindDownload')}</span>
        {entry.folderId ? (
          <IconButton label={t('transfers.locate')} testId="transfer-locate-btn" onClick={() => onLocate(entry)}>
            <FolderOpen size={15} />
          </IconButton>
        ) : null}
      </div>
    </motion.li>
  );
}

function Empty({ icon, text }: { icon: ReactNode; text: string }) {
  return (
    <div className="tdrawer__empty">
      <span className="tdrawer__empty-icon">{icon}</span>
      <span>{text}</span>
    </div>
  );
}

/** Baidu × Apple right-anchored frosted-glass transfer center: live uploads, download history and completed records. */
export function TransferDrawer() {
  const t = useT();
  const navigate = useNavigate();
  const reduce = useReducedMotion() === true;
  const { transfers, downloads, drawerOpen, activeTab } = useTransferCenter();
  const pending = pendingUploads(transfers);
  const doneUploads = completedUploads(transfers);
  const doneDownloads = completedDownloads(downloads);
  const packing = activeDownloadCount(downloads);
  const activeCount = pending.filter((transfer) => transfer.phase !== 'error').length + packing;
  const completed: CompletedEntry[] = [
    ...doneUploads.map((transfer) => ({
      id: transfer.key,
      upload: true,
      name: transfer.name,
      size: transfer.size,
      folderId: transfer.folderId,
      driveId: transfer.driveId,
      completedAt: transfer.completedAt ?? transfer.startedAt
    })),
    ...doneDownloads.map((task) => ({
      id: task.key,
      upload: false,
      name: task.name,
      size: task.size,
      folderId: task.folderId,
      driveId: task.driveId,
      completedAt: task.completedAt ?? task.createdAt
    }))
  ].sort((a, b) => b.completedAt - a.completedAt);
  const counts: Record<TransferTab, number> = { uploading: pending.length, downloading: packing, completed: completed.length };
  const title = t('transfers.title');

  useEffect(() => {
    if (!drawerOpen) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') closeTransferDrawer();
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [drawerOpen]);

  // An aria-modal surface takes focus when it opens so keyboard users land inside it, not on the page behind the scrim.
  const panelRef = useRef<HTMLElement>(null);
  useEffect(() => {
    if (drawerOpen) panelRef.current?.focus({ preventScroll: true });
  }, [drawerOpen]);

  const onLocate: Locate = ({ folderId, driveId }) => {
    const path = folderId ? `/files/${encodeURIComponent(folderId)}` : '/files';
    navigate(driveId ? `${path}?${new URLSearchParams({ drive: driveId })}` : path);
    closeTransferDrawer();
  };

  const tabs: { key: TransferTab; label: string }[] = [
    { key: 'uploading', label: t('transfers.tabUploading') },
    { key: 'downloading', label: t('transfers.tabDownloading') },
    { key: 'completed', label: t('transfers.tabCompleted') }
  ];
  const panel = reduce ? instant : settle;

  return (
    <AnimatePresence>
      {drawerOpen ? (
        <>
          <motion.div
            key="backdrop"
            className="tdrawer__backdrop"
            data-testid="transfer-drawer-backdrop"
            initial={{ opacity: 0 }}
            animate={{ opacity: 1 }}
            exit={{ opacity: 0 }}
            transition={reduce ? instant : crossfade}
            onPointerDown={(event) => {
              if (event.target === event.currentTarget) closeTransferDrawer();
            }}
          />
          <motion.aside
            key="drawer"
            ref={panelRef}
            tabIndex={-1}
            className="tdrawer glass glass--strong"
            role="dialog"
            aria-modal="true"
            aria-label={title}
            data-testid="transfer-drawer"
            initial={{ x: '105%' }}
            animate={{ x: 0 }}
            exit={{ x: '105%' }}
            transition={reduce ? instant : fluid}
          >
            <header className="tdrawer__head">
              <h2 className="tdrawer__title">{title}</h2>
              {activeCount ? (
                <span className="tdrawer__summary" aria-live="polite" data-testid="transfer-drawer-summary">
                  {t('transfers.activeSummary', { count: activeCount })}
                </span>
              ) : null}
              <button type="button" className="tdrawer__close pressable" onClick={closeTransferDrawer} aria-label={t('common.close')} title={t('common.close')} data-testid="transfer-drawer-close">
                <X size={16} strokeWidth={2.4} />
              </button>
            </header>

            <div className="tdrawer__tabs" role="tablist" aria-label={title}>
              {tabs.map((tab) => {
                const active = activeTab === tab.key;
                return (
                  <button
                    key={tab.key}
                    type="button"
                    role="tab"
                    className="tdrawer__tab pressable"
                    aria-selected={active}
                    aria-controls="transfer-drawer-panel"
                    data-testid={`transfer-tab-${tab.key}`}
                    onClick={() => setTransferTab(tab.key)}
                  >
                    {active ? <motion.span layoutId="transfer-tab-pill" className="tdrawer__pill" transition={reduce ? instant : spring} /> : null}
                    <span className="tdrawer__tab-label">{tab.label}</span>
                    {counts[tab.key] ? <span className={`tdrawer__count${tab.key === 'completed' ? ' tdrawer__count--quiet' : ''}`}>{counts[tab.key]}</span> : null}
                  </button>
                );
              })}
            </div>

            <div className="tdrawer__body" id="transfer-drawer-panel" role="tabpanel" data-testid="transfer-drawer-panel">
              {activeTab === 'completed' && completed.length ? (
                <div className="tdrawer__toolbar">
                  <button type="button" className="tdrawer__btn tdrawer__btn--label pressable" onClick={clearCompletedTransfers} data-testid="clear-completed">
                    <X size={13} />
                    <span>{t('transfers.clearCompleted')}</span>
                  </button>
                </div>
              ) : null}
              <AnimatePresence initial={false} mode="wait">
                {activeTab === 'uploading' ? (
                  pending.length ? (
                    <motion.ul key="uploading" className="tdrawer__list" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }} transition={reduce ? instant : crossfade}>
                      <AnimatePresence initial={false}>
                        {pending.map((transfer) => (
                          <UploadRow key={transfer.key} transfer={transfer} transition={panel} />
                        ))}
                      </AnimatePresence>
                    </motion.ul>
                  ) : (
                    <Empty key="empty-uploading" icon={<Inbox size={32} strokeWidth={1.6} />} text={t('transfers.emptyUploading')} />
                  )
                ) : activeTab === 'downloading' ? (
                  downloads.length ? (
                    <motion.ul key="downloading" className="tdrawer__list" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }} transition={reduce ? instant : crossfade}>
                      <AnimatePresence initial={false}>
                        {downloads.map((task) => (
                          <DownloadRow key={task.key} task={task} transition={panel} />
                        ))}
                      </AnimatePresence>
                    </motion.ul>
                  ) : (
                    <Empty key="empty-downloading" icon={<Download size={32} strokeWidth={1.6} />} text={t('transfers.emptyDownloading')} />
                  )
                ) : completed.length ? (
                  <motion.ul key="completed" className="tdrawer__list" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }} transition={reduce ? instant : crossfade}>
                    <AnimatePresence initial={false}>
                      {completed.map((entry) => (
                        <CompletedRow key={entry.id} entry={entry} transition={panel} onLocate={onLocate} />
                      ))}
                    </AnimatePresence>
                  </motion.ul>
                ) : (
                  <Empty key="empty-completed" icon={<Inbox size={32} strokeWidth={1.6} />} text={t('transfers.emptyCompleted')} />
                )}
              </AnimatePresence>
            </div>
          </motion.aside>
        </>
      ) : null}
    </AnimatePresence>
  );
}
