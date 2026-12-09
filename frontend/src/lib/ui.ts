import type { Transition } from 'motion/react';
import type { UploadPhase } from '../api/uploads';

/** i18n keys for the transfer center's upload phases. */
export const UPLOAD_PHASE_LABEL: Record<UploadPhase, string> = {
  idle: 'files.phase.idle',
  hashing: 'files.phase.hashing',
  creating: 'files.phase.creating',
  uploading: 'files.phase.uploading',
  completing: 'files.phase.completing',
  done: 'transfers.done',
  paused: 'transfers.paused',
  cancelled: 'files.phase.cancelled',
  error: 'transfers.failed'
};

/** Apple: critically damped — no bounce, settles quickly, symmetric in and out. */
export const spring: Transition = { type: 'spring', bounce: 0, duration: 0.35 };

export const springGentle: Transition = { type: 'spring', bounce: 0, duration: 0.5 };

export const crossfade: Transition = { duration: 0.18, ease: [0.22, 1, 0.36, 1] };

export function formatBytes(bytes: number | null | undefined, decimals = 1): string {
  if (bytes === null || bytes === undefined || !Number.isFinite(bytes)) return '—';
  if (bytes === 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  const index = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
  const value = bytes / 1024 ** index;
  const rounded = value >= 100 || decimals === 0 ? value.toFixed(0) : value.toFixed(decimals);
  return `${rounded} ${units[index]}`;
}

export function formatPercent(used: number, total: number | null | undefined): number {
  if (!total || total <= 0) return 0;
  return Math.max(0, Math.min(100, (used / total) * 100));
}

/** Compact Baidu-style stamp: `2026/12/08 14:03`. Invalid input renders an em dash. */
export function formatDateTime(iso: string | null | undefined, locale: string): string {
  const time = iso ? Date.parse(iso) : Number.NaN;
  if (!Number.isFinite(time)) return '—';
  return new Date(time).toLocaleString(locale === 'zh' ? 'zh-CN' : 'en-GB', {
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false
  });
}

/** `2026/12/08` — date only. */
export function formatDate(iso: string | null | undefined, locale: string): string {
  const time = iso ? Date.parse(iso) : Number.NaN;
  if (!Number.isFinite(time)) return '—';
  return new Date(time).toLocaleDateString(locale === 'zh' ? 'zh-CN' : 'en-GB', { year: 'numeric', month: '2-digit', day: '2-digit' });
}

export function initials(name: string | null | undefined): string {
  if (!name) return '?';
  const parts = name.trim().split(/[\s@._-]+/).filter(Boolean);
  if (parts.length >= 2) return (parts[0]![0]! + parts[1]![0]!).toUpperCase();
  const first = parts[0] ?? name;
  return Array.from(first).slice(0, 2).join('').toUpperCase();
}
