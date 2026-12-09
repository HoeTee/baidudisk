import { AnimatePresence, motion } from 'motion/react';
import { LogOut, User, Languages } from 'lucide-react';
import { useEffect, useId, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { LANGUAGES, setLocale, useLocale, useT } from '../i18n';
import { meEmail, meName, meRole } from '../api/types';
import { useSession, logout } from '../state/session';
import { spring } from '../lib/ui';

/** Avatar popover: identity, profile link, instant zh/en switch, sign out. */
export function UserMenu({ children }: { children: ReactNode }) {
  const t = useT();
  const locale = useLocale();
  const session = useSession();
  const me = session.me;
  const [open, setOpen] = useState(false);
  const rootRef = useRef<HTMLDivElement>(null);
  const menuId = useId();

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (event: PointerEvent) => {
      if (!rootRef.current?.contains(event.target as Node)) setOpen(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') setOpen(false);
    };
    document.addEventListener('pointerdown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [open]);

  return (
    <div className="user-menu" ref={rootRef}>
      <div
        role="button"
        tabIndex={0}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={t('nav.profile')}
        onClick={() => setOpen((value) => !value)}
        onKeyDown={(event) => {
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault();
            setOpen((value) => !value);
          }
        }}
      >
        {children}
      </div>
      <AnimatePresence>
        {open ? (
          <motion.div
            id={menuId}
            role="menu"
            className="user-menu__panel glass glass--strong"
            initial={{ opacity: 0, scale: 0.94, y: -6 }}
            animate={{ opacity: 1, scale: 1, y: 0 }}
            exit={{ opacity: 0, scale: 0.94, y: -6 }}
            transition={spring}
          >
            <div className="user-menu__header">
              <div className="user-menu__name">{me ? meName(me) : ''}</div>
              <div className="user-menu__email">{me ? meEmail(me) : ''}</div>
              {me ? <div className="user-menu__role">{meRole(me)}</div> : null}
            </div>
            <div className="user-menu__section">
              <a className="user-menu__item pressable" role="menuitem" href="/profile" onClick={() => setOpen(false)}>
                <User size={16} />
                <span>{t('nav.profile')}</span>
              </a>
              <div className="user-menu__item user-menu__item--lang" role="group" aria-label={t('nav.language')}>
                <Languages size={16} />
                <span className="user-menu__langs">
                  {LANGUAGES.map((language) => (
                    <button
                      key={language.code}
                      type="button"
                      role="menuitemradio"
                      aria-checked={locale === language.code}
                      className={`user-menu__lang pressable${locale === language.code ? ' user-menu__lang--active' : ''}`}
                      onClick={() => setLocale(language.code)}
                    >
                      {language.name}
                    </button>
                  ))}
                </span>
              </div>
            </div>
            <div className="user-menu__section">
              <button
                type="button"
                role="menuitem"
                className="user-menu__item user-menu__item--danger pressable"
                onClick={() => {
                  setOpen(false);
                  void logout();
                }}
              >
                <LogOut size={16} />
                <span>{t('nav.logout')}</span>
              </button>
            </div>
          </motion.div>
        ) : null}
      </AnimatePresence>
    </div>
  );
}
