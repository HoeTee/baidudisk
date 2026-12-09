import { AnimatePresence, motion } from 'motion/react';
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import type { MouseEvent, ReactNode } from 'react';
import { spring } from '../lib/ui';

export interface MenuItem {
  id: string;
  label: string;
  icon?: ReactNode;
  danger?: boolean;
  disabled?: boolean;
  testId?: string;
  onSelect?: () => void;
}

export interface MenuState {
  x: number;
  y: number;
  items: MenuItem[];
  header?: ReactNode;
}

interface FloatingMenuProps {
  menu: MenuState;
  onClose: () => void;
  /** `pointer` opens at the cursor (context menu); `trigger` opens under a button's inline-start edge. */
  origin?: 'pointer' | 'trigger';
}

/** Translucent glass menu clamped to the viewport; closes on outside press, Escape or resize. */
export function FloatingMenu({ menu, onClose, origin = 'pointer' }: FloatingMenuProps) {
  const ref = useRef<HTMLDivElement>(null);
  const [pos, setPos] = useState({ x: menu.x, y: menu.y });

  useLayoutEffect(() => {
    const node = ref.current;
    if (!node) return;
    const { width, height } = node.getBoundingClientRect();
    const margin = 8;
    setPos({
      x: Math.max(margin, Math.min(menu.x, window.innerWidth - width - margin)),
      y: Math.max(margin, Math.min(menu.y, window.innerHeight - height - margin))
    });
  }, [menu.x, menu.y]);

  useEffect(() => {
    const onPointerDown = (event: PointerEvent) => {
      if (!ref.current?.contains(event.target as Node)) onClose();
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose();
    };
    const dismiss = () => onClose();
    document.addEventListener('pointerdown', onPointerDown, true);
    document.addEventListener('keydown', onKeyDown);
    window.addEventListener('resize', dismiss);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown, true);
      document.removeEventListener('keydown', onKeyDown);
      window.removeEventListener('resize', dismiss);
    };
  }, [onClose]);

  return (
    <AnimatePresence>
      <motion.div
        ref={ref}
        role="menu"
        className="menu glass glass--strong"
        style={{ left: pos.x, top: pos.y, transformOrigin: origin === 'pointer' ? 'top left' : 'top left' }}
        initial={{ opacity: 0, scale: 0.96, y: origin === 'pointer' ? 0 : -4 }}
        animate={{ opacity: 1, scale: 1, y: 0 }}
        exit={{ opacity: 0, scale: 0.96 }}
        transition={spring}
        onContextMenu={(event) => event.preventDefault()}
      >
        {menu.header ? <div className="menu__header">{menu.header}</div> : null}
        <ul className="menu__list">
          {menu.items.map((item) => (
            <li key={item.id}>
              <button
                type="button"
                role="menuitem"
                className={`menu__item pressable${item.danger ? ' menu__item--danger' : ''}${item.disabled ? ' menu__item--disabled' : ''}`}
                disabled={item.disabled}
                data-testid={item.testId}
                onClick={() => {
                  onClose();
                  item.onSelect?.();
                }}
              >
                {item.icon ? <span className="menu__icon">{item.icon}</span> : null}
                <span className="menu__label">{item.label}</span>
              </button>
            </li>
          ))}
        </ul>
      </motion.div>
    </AnimatePresence>
  );
}

/** State holder for one floating menu; `openFrom` anchors under the triggering element. */
export function useMenu() {
  const [menu, setMenu] = useState<MenuState | null>(null);
  const close = useCallback(() => setMenu(null), []);
  const openAt = useCallback((x: number, y: number, items: MenuItem[], header?: ReactNode) => setMenu({ x, y, items, header }), []);
  const openFrom = useCallback(
    (event: MouseEvent<HTMLElement>, items: MenuItem[], header?: ReactNode) => {
      const rect = event.currentTarget.getBoundingClientRect();
      setMenu({ x: rect.left, y: rect.bottom + 4, items, header });
    },
    []
  );
  return { menu, openAt, openFrom, close };
}
