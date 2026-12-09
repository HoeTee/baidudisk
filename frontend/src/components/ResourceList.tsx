import { ArrowDown, ArrowUp, ChevronsUpDown } from 'lucide-react';
import { useEffect, useRef } from 'react';
import type { MouseEvent, ReactNode } from 'react';
import { EmptyState } from '@astryxdesign/core/EmptyState';
import { useLocale, useT } from '../i18n';
import { fileThumbnailUrl } from '../api/files';
import type { Item } from '../api/types';
import { formatBytes, formatDateTime } from '../lib/ui';
import { FileTypeIcon } from './FileTypeIcon';

export type ViewMode = 'list' | 'grid';

export type SortKey = 'name' | 'size' | 'modified';

export interface SortSpec {
  key: SortKey;
  dir: 'asc' | 'desc';
}

/** Folders always lead; within a kind the chosen key orders, names case-insensitively. */
export function sortItems(items: Item[], sort: SortSpec): Item[] {
  const sign = sort.dir === 'asc' ? 1 : -1;
  return [...items].sort((a, b) => {
    if (a.type !== b.type) return a.type === 'folder' ? -1 : 1;
    switch (sort.key) {
      case 'size':
        return (a.size - b.size) * sign;
      case 'modified':
        return (Date.parse(a.modified_at) - Date.parse(b.modified_at)) * sign;
      default:
        return a.name.localeCompare(b.name, 'zh-Hans-CN', { numeric: true }) * sign;
    }
  });
}

interface ResourceListProps {
  items: Item[];
  view: ViewMode;
  onOpen: (item: Item) => void;
  selected?: ReadonlySet<string>;
  onToggle?: (id: string, checked: boolean) => void;
  onSelectAll?: (checked: boolean) => void;
  onContext?: (item: Item, x: number, y: number) => void;
  /** Inline actions revealed on hover (list) or on the card face (grid). */
  quickActions?: (item: Item) => ReactNode;
  sort?: SortSpec;
  onSort?: (key: SortKey) => void;
  emptyTitle?: string;
  emptyDescription?: string;
  emptyActions?: ReactNode;
  loading?: boolean;
  /** Hide the select-all header (trash, library views). */
  isSelectable?: boolean;
  badge?: (item: Item) => ReactNode;
}

const stop = (event: MouseEvent) => event.stopPropagation();

/**
 * Baidu high-density table (48px rows) and grid. Every row carries
 * `data-testid={item.name}` and one real checkbox; the header checkbox selects all.
 */
export function ResourceList({
  items,
  view,
  onOpen,
  selected,
  onToggle,
  onSelectAll,
  onContext,
  quickActions,
  sort,
  onSort,
  emptyTitle,
  emptyDescription,
  emptyActions,
  loading,
  isSelectable = true,
  badge
}: ResourceListProps) {
  const t = useT();
  const locale = useLocale();
  const selectAllRef = useRef<HTMLInputElement>(null);
  const ids = items.map((item) => item.id);
  const selectedCount = selected ? ids.filter((id) => selected.has(id)).length : 0;
  const allSelected = isSelectable && items.length > 0 && selectedCount === items.length;
  const someSelected = selectedCount > 0 && !allSelected;

  useEffect(() => {
    if (selectAllRef.current) selectAllRef.current.indeterminate = someSelected;
  }, [someSelected]);

  if (loading && items.length === 0) {
    return (
      <div className="rlist rlist--loading" role="status" aria-live="polite">
        <span className="rlist__spinner" aria-hidden="true" />
      </div>
    );
  }

  if (items.length === 0) {
    return (
      <div className="rlist__empty">
        <EmptyState title={emptyTitle ?? t('common.empty')} description={emptyDescription} actions={emptyActions} />
      </div>
    );
  }

  const checkbox = (item: Item) =>
    isSelectable && selected && onToggle ? (
      <span className="rlist__check" onClick={stop}>
        <input
          type="checkbox"
          className="rlist__checkbox"
          checked={selected.has(item.id)}
          aria-label={item.name}
          onChange={(event) => onToggle(item.id, event.target.checked)}
        />
      </span>
    ) : null;

  const headerCheckbox = isSelectable && onSelectAll ? (
    <span className="rlist__check">
      <input
        ref={selectAllRef}
        type="checkbox"
        className="rlist__checkbox"
        data-testid="resource-list-select-all-checkbox"
        aria-label={t('common.selectAll')}
        checked={allSelected}
        onChange={(event) => onSelectAll(event.target.checked)}
      />
    </span>
  ) : null;

  const column = (key: SortKey, label: string, className: string) => (
    <button
      type="button"
      className={`rlist__col ${className}${sort?.key === key ? ' rlist__col--active' : ''}`}
      onClick={() => onSort?.(key)}
      disabled={!onSort}
    >
      {label}
      {onSort ? (
        <span className="rlist__sort">
          {sort?.key === key ? (
            sort.dir === 'asc' ? (
              <ArrowUp size={13} />
            ) : (
              <ArrowDown size={13} />
            )
          ) : (
            <ChevronsUpDown size={13} />
          )}
        </span>
      ) : null}
    </button>
  );

  if (view === 'grid') {
    return (
      <div className="rgrid" data-testid="files-resource-list">
        {isSelectable && onSelectAll ? (
          <div className="rgrid__bar">
            {headerCheckbox}
            <span className="rgrid__count">{t('common.items', { count: items.length })}</span>
          </div>
        ) : null}
        <ul className="rgrid__list">
          {items.map((item) => {
            const isSelected = selected?.has(item.id) ?? false;
            return (
              <li
                key={item.id}
                className={`rgrid__card pressable${isSelected ? ' rgrid__card--selected' : ''}`}
                data-testid={item.name}
                onClick={() => onOpen(item)}
                onContextMenu={(event) => {
                  event.preventDefault();
                  onContext?.(item, event.clientX, event.clientY);
                }}
              >
                <span className="rgrid__tile">
                  <FileTypeIcon item={item} size={32} />
                  {item.type === 'file' && item.category === 'Image' ? (
                    <img className="rgrid__thumb" src={fileThumbnailUrl(item.id, 'lg')} alt="" loading="lazy" />
                  ) : null}
                </span>
                <span className="rgrid__name" title={item.name}>
                  {item.name}
                </span>
                <span className="rgrid__meta">{item.type === 'file' ? formatBytes(item.size) : t('files.folder')}</span>
                <span className="rgrid__actions" onClick={stop}>
                  {checkbox(item)}
                  {quickActions?.(item)}
                </span>
                {badge?.(item)}
              </li>
            );
          })}
        </ul>
      </div>
    );
  }

  return (
    <div className="rlist" data-testid="files-resource-list">
      <div className="rlist__head" role="row">
        {headerCheckbox}
        <span className="rlist__icon-space" />
        {column('name', t('files.name'), 'rlist__col--name')}
        {column('size', t('files.size'), 'rlist__col--size')}
        {column('modified', t('files.modifiedAt'), 'rlist__col--modified')}
      </div>
      <ul className="rlist__body">
        {items.map((item) => {
          const isSelected = selected?.has(item.id) ?? false;
          return (
            <li
              key={item.id}
              className={`rlist__row${isSelected ? ' rlist__row--selected' : ''}`}
              data-testid={item.name}
              data-selected={isSelected ? 'true' : undefined}
              onClick={() => onOpen(item)}
              onContextMenu={(event) => {
                event.preventDefault();
                onContext?.(item, event.clientX, event.clientY);
              }}
            >
              {checkbox(item)}
              <FileTypeIcon item={item} />
              <span className="rlist__name-wrap">
                <button
                  type="button"
                  className="rlist__name pressable"
                  title={item.name}
                  onClick={(event) => {
                    event.stopPropagation();
                    onOpen(item);
                  }}
                >
                  {item.name}
                </button>
                {badge?.(item)}
                <span className="rlist__quick" onClick={stop}>
                  {quickActions?.(item)}
                </span>
              </span>
              <span className="rlist__meta rlist__meta--size">{item.type === 'file' ? formatBytes(item.size) : t('files.folder')}</span>
              <span className="rlist__meta rlist__meta--date">{formatDateTime(item.modified_at, locale)}</span>
            </li>
          );
        })}
      </ul>
    </div>
  );
}
