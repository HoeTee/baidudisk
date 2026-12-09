import { motion } from 'motion/react';
import {
  FolderOpen,
  Image as ImageIcon,
  FileText,
  Video,
  Music,
  FileQuestion,
  Users,
  Send,
  Inbox,
  Star,
  History,
  Trash2,
  ChevronDown,
  Folder,
  Database,
  Activity
} from 'lucide-react';
import { Link, useLocation } from 'react-router-dom';
import type { ReactNode } from 'react';
import { useEffect, useState } from 'react';
import { useT } from '../i18n';
import { useDrives, loadDrives } from '../state/drives';
import { useSession } from '../state/session';
import { formatBytes, formatPercent, spring } from '../lib/ui';
import { meQuota } from '../api/types';

export type Category = 'image' | 'doc' | 'video' | 'audio' | 'other';

const CATEGORIES: { key: Category; icon: ReactNode }[] = [
  { key: 'image', icon: <ImageIcon size={18} strokeWidth={2.2} /> },
  { key: 'doc', icon: <FileText size={18} strokeWidth={2.2} /> },
  { key: 'video', icon: <Video size={18} strokeWidth={2.2} /> },
  { key: 'audio', icon: <Music size={18} strokeWidth={2.2} /> },
  { key: 'other', icon: <FileQuestion size={18} strokeWidth={2.2} /> }
];

function isItemActive(to: string, pathname: string, search: string, end?: boolean): boolean {
  const [targetPath, targetQuery] = to.split('?');
  const params = new URLSearchParams(search);
  if (targetQuery) {
    if (pathname !== targetPath) return false;
    const expected = new URLSearchParams(targetQuery);
    for (const [key, value] of expected.entries()) {
      if (params.get(key) !== value) return false;
    }
    return true;
  }
  if (targetPath === '/files') {
    const matchesPath = end ? pathname === '/files' || pathname === '/files/' : pathname === '/files' || pathname.startsWith('/files/');
    return matchesPath && !params.get('cat') && !params.get('drive');
  }
  return end ? pathname === targetPath : pathname === targetPath || pathname.startsWith(`${targetPath}/`);
}

function Item({ to, label, icon, end, color }: { to: string; label: string; icon: ReactNode; end?: boolean; color?: string }) {
  const location = useLocation();
  const isActive = isItemActive(to, location.pathname, location.search, end);
  return (
    <Link to={to} aria-current={isActive ? 'page' : undefined}>
      <span className={`side__item side__link pressable${isActive ? ' side__item--active' : ''}`}>
        {isActive ? <motion.span layoutId="side-pill" className="side__pill" transition={spring} /> : null}
        {color ? (
          <span className="side__icon side__icon--colored" style={{ ['--side-color' as string]: color }}>
            {icon}
          </span>
        ) : (
          <span className="side__icon">{icon}</span>
        )}
        <span className="side__label">{label}</span>
      </span>
    </Link>
  );
}

/** Baidu-style storage quota meter pinned to the rail bottom. */
export function StorageMeter() {
  const t = useT();
  const session = useSession();
  const quota = session.me ? meQuota(session.me) : undefined;
  const used = quota?.used ?? 0;
  const total = quota?.quota ?? 0;
  const percent = formatPercent(used, total);
  const label = t('storage.quota');
  return (
    <div className="storage" aria-label={label}>
      <div className="storage__head">
        <span className="storage__title">
          <Database size={15} strokeWidth={2.2} />
          {label}
        </span>
        <span className="storage__text">
          {t('storage.used', {
            used: formatBytes(used),
            total: total > 0 ? formatBytes(total) : t('storage.unlimited')
          })}
        </span>
      </div>
      <div className="storage__bar" role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(percent)}>
        <motion.div className="storage__fill" initial={{ width: 0 }} animate={{ width: `${percent}%` }} transition={spring} />
      </div>
    </div>
  );
}

function TeamSpaces() {
  const t = useT();
  const location = useLocation();
  const activeDrive = location.pathname === '/files' ? new URLSearchParams(location.search).get('drive') : null;
  const [open, setOpen] = useState(true);
  const { shared } = useDrives();
  return (
    <div className="side__group">
      <button type="button" className="side__item side__item--group pressable" aria-expanded={open} onClick={() => setOpen((value) => !value)}>
        <span className="side__icon">
          <Users size={18} strokeWidth={2.2} />
        </span>
        <span className="side__label">{t('category.teamSpace')}</span>
        <motion.span className="side__chevron" animate={{ rotate: open ? 0 : -90 }} transition={spring}>
          <ChevronDown size={14} />
        </motion.span>
      </button>
      {open ? (
        <div className="side__drives">
          {shared.length === 0 ? (
            <div className="side__empty">{t('common.empty')}</div>
          ) : (
            shared.map((drive) => {
              const active = activeDrive === drive.id;
              return (
                <Link key={drive.id} to={`/files?drive=${drive.id}`} aria-current={active ? 'page' : undefined}>
                  <span className={`side__item side__link side__item--drive pressable${active ? ' side__item--active' : ''}`}>
                    {active ? <motion.span layoutId="side-pill" className="side__pill" transition={spring} /> : null}
                    <span className="side__icon side__icon--drive">
                      <Folder size={16} strokeWidth={2.2} />
                    </span>
                    <span className="side__label side__label--ellipsis" title={drive.name}>
                      {drive.name}
                    </span>
                  </span>
                </Link>
              );
            })
          )}
        </div>
      ) : null}
    </div>
  );
}

/** The 204px category rail. */
export function SecondaryRail() {
  const t = useT();
  const session = useSession();
  const { loading, error } = useDrives();

  useEffect(() => {
    if (session.status === 'authenticated' && !loading && !error) void loadDrives().catch(() => undefined);
  }, [session.status, session.me, loading, error]);

  return (
    <aside className="rail rail--secondary glass" aria-label={t('category.all')}>
      <div className="side">
        <Item to="/files" end label={t('category.all')} icon={<FolderOpen size={18} strokeWidth={2.2} />} />
        <div className="side__group">
          {CATEGORIES.map((category) => (
            <Item
              key={category.key}
              to={`/files?cat=${category.key}`}
              label={t(`category.${category.key}`)}
              icon={category.icon}
              color={`var(--oxi-category-${category.key})`}
            />
          ))}
        </div>
        <div className="side__divider" />
        <TeamSpaces />
        <div className="side__divider" />
        <Item to="/shared" label={t('category.myShares')} icon={<Send size={18} strokeWidth={2.2} />} />
        <Item to="/shared-with-me" label={t('category.sharedWithMe')} icon={<Inbox size={18} strokeWidth={2.2} />} />
        <Item to="/favorites" label={t('category.favorites')} icon={<Star size={18} strokeWidth={2.2} />} />
        <Item to="/recent" label={t('category.recent')} icon={<History size={18} strokeWidth={2.2} />} />
        <Item to="/changes" label={t('category.changes')} icon={<Activity size={18} strokeWidth={2.2} />} />
        <Item to="/groups" label={t('nav.groups')} icon={<Users size={18} strokeWidth={2.2} />} />
        <Item to="/trash" label={t('category.trash')} icon={<Trash2 size={18} strokeWidth={2.2} />} />
      </div>
      <StorageMeter />
    </aside>
  );
}
