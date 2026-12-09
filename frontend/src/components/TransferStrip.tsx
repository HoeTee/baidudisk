import { ChevronDown, ChevronUp, Maximize2, Pause, Play, UploadCloud, X } from 'lucide-react';
import { AnimatePresence, motion } from 'motion/react';
import { useEffect, useState } from 'react';
import { ProgressBar } from '@astryxdesign/core/ProgressBar';
import { useT } from '../i18n';
import { UPLOAD_PHASE_LABEL, formatBytes, spring } from '../lib/ui';
import { cancelTransfer, clearFinished, pauseTransfer, removeTransfer, resumeTransfer, useUploads, type Transfer } from '../state/uploads';
import { openTransferDrawer, useTransfers, type DownloadTask } from '../state/transfers';

/** Finished rows linger this long in the mini strip; the drawer keeps them until 清空记录. */
const LINGER_MS = 3500;

function PackingRow({ task }: { task: DownloadTask }) {
  const t = useT();
  return (
    <motion.li className="transfer__item" layout initial={{ opacity: 0, x: 12 }} animate={{ opacity: 1, x: 0 }} exit={{ opacity: 0, x: 12 }} transition={spring}>
      <div className="transfer__row">
        <span className="transfer__name" title={task.name}>
          {task.name}
        </span>
        <span className="transfer__status">{t('transfers.preparing')}</span>
      </div>
      <ProgressBar isIndeterminate label={task.name} isLabelHidden variant="accent" />
    </motion.li>
  );
}

function TransferRow({ transfer }: { transfer: Transfer }) {
  const t = useT();
  const running = transfer.upload.isRunning;
  const failed = transfer.phase === 'error';
  const live = transfer.phase === 'uploading' && transfer.bytesPerSec > 0;
  const label = live ? t('transfers.speed', { speed: formatBytes(transfer.bytesPerSec) }) : failed ? (transfer.error ?? t('transfers.failed')) : t(UPLOAD_PHASE_LABEL[transfer.phase]);
  return (
    <motion.li
      className={`transfer__item${failed ? ' transfer__item--error' : ''}`}
      layout
      initial={{ opacity: 0, x: 12 }}
      animate={{ opacity: 1, x: 0 }}
      exit={{ opacity: 0, x: 12 }}
      transition={spring}
    >
      <div className="transfer__row">
        <span className="transfer__name" title={transfer.name}>
          {transfer.name}
        </span>
        <span className={`transfer__status${failed ? ' transfer__status--error' : ''}`} title={failed ? label : undefined}>
          {label}
        </span>
      </div>
      <ProgressBar
        value={Math.round(transfer.fraction * 100)}
        label={transfer.name}
        isLabelHidden
        variant={failed ? 'error' : transfer.phase === 'done' ? 'success' : transfer.phase === 'paused' ? 'neutral' : 'accent'}
      />
      <div className="transfer__row transfer__row--meta">
        <span className="transfer__bytes">
          {t('transfers.progress', { done: formatBytes(transfer.confirmedBytes), total: formatBytes(transfer.size) })}
        </span>
        <span className="transfer__actions">
          {running ? (
            <button type="button" className="transfer__action pressable" onClick={() => pauseTransfer(transfer.key)} aria-label={t('transfers.pause')} title={t('transfers.pause')} data-testid="transfer-pause-btn">
              <Pause size={14} />
            </button>
          ) : null}
          {transfer.phase === 'paused' ? (
            <button type="button" className="transfer__action pressable" onClick={() => void resumeTransfer(transfer.key).catch(() => undefined)} aria-label={t('transfers.resume')} title={t('transfers.resume')} data-testid="transfer-resume-btn">
              <Play size={14} />
            </button>
          ) : null}
          {running || transfer.phase === 'paused' ? (
            <button type="button" className="transfer__action pressable" onClick={() => void cancelTransfer(transfer.key).catch(() => undefined)} aria-label={t('transfers.cancel')} title={t('transfers.cancel')} data-testid="transfer-cancel-btn">
              <X size={14} />
            </button>
          ) : (
            <button type="button" className="transfer__action pressable" onClick={() => removeTransfer(transfer.key)} aria-label={t('transfers.remove')} title={t('transfers.remove')}>
              <X size={14} />
            </button>
          )}
        </span>
      </div>
    </motion.li>
  );
}

/** Bottom-right floating mini strip: live work with pause / resume / cancel, a 3.5s linger for finished rows, and a shortcut into the full drawer. */
export function TransferStrip() {
  const t = useT();
  const { transfers } = useUploads();
  const { downloads, drawerOpen } = useTransfers();
  const [collapsed, setCollapsed] = useState(false);
  const [now, setNow] = useState(() => Date.now());

  const active = transfers.filter((transfer) => transfer.upload.isRunning || transfer.phase === 'paused');
  const failed = transfers.filter((transfer) => transfer.phase === 'error');
  const recent = transfers.filter((transfer) => transfer.completedAt !== null && now - transfer.completedAt < LINGER_MS);
  const packing = downloads.filter((task) => task.status === 'preparing' || task.status === 'ready');
  const shown = [...active, ...failed, ...recent];
  const hasFinished = failed.length + recent.length > 0;
  const count = active.length + packing.length;

  useEffect(() => {
    if (!recent.length) return;
    const next = Math.min(...recent.map((transfer) => (transfer.completedAt ?? now) + LINGER_MS)) - now;
    const timer = setTimeout(() => setNow(Date.now()), Math.max(0, next) + 20);
    return () => clearTimeout(timer);
  }, [transfers, now]);

  if (drawerOpen || (!shown.length && !packing.length)) return null;
  const overall = active.length ? Math.round((active.reduce((sum, transfer) => sum + transfer.fraction, 0) / active.length) * 100) : 0;

  return (
    <AnimatePresence>
      <motion.section
        className="transfer glass glass--strong"
        aria-live="polite"
        data-testid="transfer-strip"
        initial={{ opacity: 0, y: 16, scale: 0.98 }}
        animate={{ opacity: 1, y: 0, scale: 1 }}
        exit={{ opacity: 0, y: 16, scale: 0.98 }}
        transition={spring}
      >
        <header className="transfer__head">
          <UploadCloud size={16} strokeWidth={2.2} />
          <span className="transfer__title">{t('files.transferTitle', { count })}</span>
          <span className="transfer__tools">
            {hasFinished ? (
              <button type="button" className="transfer__tool pressable" onClick={clearFinished} aria-label={t('files.clearFinished')} title={t('files.clearFinished')} data-testid="transfer-strip-clear">
                <X size={14} />
              </button>
            ) : null}
            <button
              type="button"
              className="transfer__tool pressable"
              onClick={() => openTransferDrawer()}
              aria-label={t('transfers.openDrawer')}
              title={t('transfers.openDrawer')}
              data-testid="transfer-strip-expand"
            >
              <Maximize2 size={14} />
            </button>
            <button
              type="button"
              className="transfer__tool pressable"
              onClick={() => setCollapsed((value) => !value)}
              aria-expanded={!collapsed}
              aria-label={t('files.toggleTransfers')}
              data-testid="transfer-strip-toggle"
            >
              {collapsed ? <ChevronUp size={14} /> : <ChevronDown size={14} />}
            </button>
          </span>
        </header>
        {active.length ? (
          <div className="transfer__overall" role="progressbar" aria-label={t('files.transferTitle', { count: active.length })} aria-valuemin={0} aria-valuemax={100} aria-valuenow={overall}>
            <motion.span className="transfer__overall-fill" initial={false} animate={{ width: `${overall}%` }} transition={spring} />
          </div>
        ) : null}
        <AnimatePresence initial={false}>
          {collapsed ? null : (
            <motion.ul
              className="transfer__list"
              initial={{ height: 0, opacity: 0 }}
              animate={{ height: 'auto', opacity: 1 }}
              exit={{ height: 0, opacity: 0 }}
              transition={spring}
            >
              <AnimatePresence initial={false}>
                {shown.map((transfer) => (
                  <TransferRow key={transfer.key} transfer={transfer} />
                ))}
                {packing.map((task) => (
                  <PackingRow key={task.key} task={task} />
                ))}
              </AnimatePresence>
            </motion.ul>
          )}
        </AnimatePresence>
      </motion.section>
    </AnimatePresence>
  );
}
