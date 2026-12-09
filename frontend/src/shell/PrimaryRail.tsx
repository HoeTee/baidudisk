import { HardDrive, Share2, ShieldCheck, ArrowUpDown, Cloud } from 'lucide-react';
import { motion } from 'motion/react';
import { NavLink } from 'react-router-dom';
import type { ReactNode } from 'react';
import { Avatar } from '@astryxdesign/core/Avatar';
import { useT } from '../i18n';
import { meAvatar, meName, isAdmin } from '../api/types';
import { useSession } from '../state/session';
import { useTheme, toggleTheme } from '../state/theme';
import { activeTransferCount, useUploads } from '../state/uploads';
import { activeDownloadCount, toggleTransferDrawer, useTransfers } from '../state/transfers';
import { spring } from '../lib/ui';
import { UserMenu } from './UserMenu';
import './shell.css';

function RailLink({ to, label, icon }: { to: string; label: string; icon: ReactNode }) {
  return (
    <NavLink to={to} aria-label={label} title={label}>
      {({ isActive }) => (
        <span className={`rail__item rail__link pressable${isActive ? ' rail__item--active' : ''}`}>
          <span className="rail__icon">{icon}</span>
          {isActive ? <motion.span layoutId="rail-pill" className="rail__pill" transition={spring} /> : null}
        </span>
      )}
    </NavLink>
  );
}

/** Pinned transfer button: opens the fluid transfer drawer; the badge counts live uploads + packing downloads straight from the global store. */
function TransferButton() {
  const t = useT();
  const label = t('nav.transfers');
  const { transfers } = useUploads();
  const { downloads, drawerOpen } = useTransfers();
  const count = activeTransferCount(transfers) + activeDownloadCount(downloads);
  return (
    <button
      type="button"
      className={`rail__item pressable${drawerOpen ? ' rail__item--active' : ''}`}
      onClick={() => toggleTransferDrawer()}
      aria-label={label}
      title={label}
      aria-pressed={drawerOpen}
      data-testid="rail-transfers-btn"
    >
      {drawerOpen ? <span className="rail__pill" /> : null}
      <span className="rail__icon">
        <ArrowUpDown size={22} strokeWidth={2.2} />
      </span>
      {count ? (
        <motion.span className="rail__badge" initial={{ scale: 0 }} animate={{ scale: 1 }} transition={spring} data-testid="rail-transfers-badge">
          {count > 99 ? '99+' : count}
        </motion.span>
      ) : null}
    </button>
  );
}

export function BrandMark() {
  return (
    <NavLink to="/files" className="rail__brand pressable" aria-label="OxiCloud">
      <span className="rail__brand-glyph">
        <Cloud size={22} strokeWidth={2.4} />
      </span>
    </NavLink>
  );
}

export function ThemeToggle() {
  const theme = useTheme();
  const t = useT();
  const label = theme === 'dark' ? t('nav.themeLight') : t('nav.themeDark');
  return (
    <button type="button" className="rail__item pressable" onClick={toggleTheme} aria-label={label} title={label}>
      <motion.span
        className="rail__icon"
        initial={{ rotate: -30, opacity: 0 }}
        animate={{ rotate: 0, opacity: 1 }}
        transition={spring}
        key={theme}
      >
        <span className="rail__theme-dot" data-theme={theme} />
      </motion.span>
    </button>
  );
}

/** The 68px primary icon rail: brand, the three top-level sections, pinned transfer / theme / user. */
export function PrimaryRail() {
  const t = useT();
  const session = useSession();
  const me = session.me;
  const admin = me ? isAdmin(me) : false;
  return (
    <nav className="rail rail--primary glass" aria-label={t('nav.netdisk')}>
      <div className="rail__group">
        <BrandMark />
        <RailLink to="/files" label={t('nav.netdisk')} icon={<HardDrive size={22} strokeWidth={2.2} />} />
        <RailLink to="/shared" label={t('nav.shared')} icon={<Share2 size={22} strokeWidth={2.2} />} />
        {admin ? <RailLink to="/admin" label={t('nav.admin')} icon={<ShieldCheck size={22} strokeWidth={2.2} />} /> : null}
      </div>
      <div className="rail__group rail__group--bottom">
        <TransferButton />
        <ThemeToggle />
        <UserMenu>
          <button type="button" className="rail__item rail__item--avatar pressable" aria-label={t('nav.profile')} title={me ? meName(me) : undefined}>
            <Avatar name={me ? meName(me) : '?'} size={32} shape="circle" src={me ? meAvatar(me) : undefined} />
          </button>
        </UserMenu>
      </div>
    </nav>
  );
}
