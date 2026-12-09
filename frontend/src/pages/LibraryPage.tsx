import { Download, Search, Star, Trash2 } from 'lucide-react';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Text } from '@astryxdesign/core/Text';
import { useLocation, useNavigate } from 'react-router-dom';
import { startNativeDownload } from '../api/archives';
import { ApiError, errorMessage } from '../api/client';
import { fileOriginalUrl } from '../api/files';
import { clearRecent, listChanges, listFavorites, listRecent, removeFavorite, searchResources, type ChangeItem } from '../api/library';
import type { Item } from '../api/types';
import { FileViewerModal } from '../components/FileViewerModal';
import { PageHeader } from '../components/PageHeader';
import { ResourceList, type ViewMode } from '../components/ResourceList';
import { useLocale, useT } from '../i18n';
import { formatDateTime } from '../lib/ui';
import './pages.css';

export type LibraryKind = 'favorites' | 'recent' | 'changes' | 'search' | 'photos' | 'music';

const TITLE: Record<LibraryKind, string> = {
  favorites: 'category.favorites',
  recent: 'category.recent',
  changes: 'category.changes',
  search: 'category.search',
  photos: 'category.photos',
  music: 'category.music'
};

const HINT: Record<LibraryKind, string> = {
  favorites: 'library.favoritesHint',
  recent: 'library.recentHint',
  changes: 'library.changesHint',
  search: 'library.searchHint',
  photos: 'library.photosHint',
  music: 'library.musicHint'
};

/** `/favorites`, `/recent`, `/changes`, `/search`, `/photos`, `/music` — one Baidu-style library surface. */
export function LibraryPage({ kind }: { kind: LibraryKind }) {
  const t = useT();
  const locale = useLocale();
  const navigate = useNavigate();
  const location = useLocation();
  const initialQuery = useMemo(() => new URLSearchParams(location.search).get('q') ?? '', [location.search]);
  const [items, setItems] = useState<Item[]>([]);
  const [changes, setChanges] = useState<ChangeItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [query, setQuery] = useState(initialQuery);
  const [viewer, setViewer] = useState<Item | null>(null);
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      if (kind === 'favorites') setItems((await listFavorites({ limit: 200 })).data.items);
      else if (kind === 'recent') setItems((await listRecent({ limit: 200 })).data.items);
      else if (kind === 'changes') setChanges((await listChanges({ days: 30, limit: 200 })).data.items);
      else if (kind === 'search') setItems((await searchResources({ query: initialQuery, limit: 200 })).data.items);
      else if (kind === 'photos') setItems((await searchResources({ query: '', type: 'image', limit: 200 })).data.items);
      else setItems((await searchResources({ query: '', type: 'audio', limit: 200 })).data.items);
    } catch (error_) {
      setError(error_ instanceof ApiError ? error_.message : errorMessage(error_));
    } finally {
      setLoading(false);
    }
  }, [kind, initialQuery]);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    setQuery(initialQuery);
  }, [initialQuery]);

  const unfavorite = async (item: Item) => {
    setBusy(true);
    try {
      await removeFavorite({ type: item.type, id: item.id });
      await load();
    } catch (error_) {
      setError(errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const submitSearch = () => navigate(`/search?q=${encodeURIComponent(query.trim())}`);

  const openFolder = (item: Item) => {
    if (item.type === 'folder' && item.id) navigate(`/files/${encodeURIComponent(item.id)}`);
  };

  const view: ViewMode = kind === 'photos' ? 'grid' : 'list';
  const quickActions = (item: Item) => (
    <>
      {item.type === 'file' ? (
        <button type="button" className="rlist__action rlist__action--label pressable" onClick={() => startNativeDownload(fileOriginalUrl(item.id), item.name)}>
          {t('common.download')}
        </button>
      ) : null}
      {kind === 'favorites' ? (
        <button type="button" className="rlist__action rlist__action--label pressable" onClick={() => void unfavorite(item)} disabled={busy}>
          {t('library.unfavorite')}
        </button>
      ) : null}
    </>
  );

  return (
    <div className="page">
      <PageHeader
        title={t(TITLE[kind])}
        description={t(HINT[kind])}
        actions={
          kind === 'search' ? (
            <form
              className="library-search"
              onSubmit={(event) => {
                event.preventDefault();
                submitSearch();
              }}
            >
              <Search size={14} />
              <input value={query} onChange={(event) => setQuery(event.target.value)} placeholder={t('library.searchPlaceholder')} aria-label={t('common.search')} data-testid="library-search-input" />
              <Button type="submit" variant="primary" size="sm" label={t('common.search')} />
            </form>
          ) : kind === 'recent' ? (
            <Button type="button" variant="secondary" size="sm" label={t('library.clearRecent')} icon={<Trash2 size={14} />} isDisabled={items.length === 0 || busy} onClick={() => void (async () => {
              setBusy(true);
              try {
                await clearRecent();
                await load();
              } catch (error_) {
                setError(errorMessage(error_));
              } finally {
                setBusy(false);
              }
            })()} />
          ) : null
        }
      />
      <div className="page__body">
        {error ? <Banner status="error" title={error} isDismissable onDismiss={() => setError(null)} className="files__banner" /> : null}
        {kind === 'changes' ? (
          <ChangeList changes={changes} loading={loading} locale={locale} onOpen={setViewer} />
        ) : (
          <ResourceList
            items={items}
            view={view}
            loading={loading}
            onOpen={(item) => (item.type === 'file' ? setViewer(item) : openFolder(item))}
            quickActions={quickActions}
            isSelectable={false}
            emptyTitle={kind === 'search' && initialQuery ? t('library.noResults', { query: initialQuery }) : t('common.empty')}
            emptyActions={
              kind === 'favorites' ? (
                <span className="library-hint">
                  <Star size={14} /> {t('library.favoritesEmptyHint')}
                </span>
              ) : undefined
            }
          />
        )}
      </div>
      <FileViewerModal file={viewer} onClose={() => setViewer(null)} />
    </div>
  );
}

function ChangeList({ changes, loading, locale, onOpen }: { changes: ChangeItem[]; loading: boolean; locale: string; onOpen: (item: Item) => void }) {
  const t = useT();
  if (loading) return <Text color="secondary">{t('common.loading')}</Text>;
  if (!changes.length) return <Text color="secondary">{t('common.empty')}</Text>;
  return (
    <ul className="changes">
      {changes.map((entry) => (
        <li key={`${entry.resource.id}-${entry.changed_at}`} className="changes__row" data-testid="changes-row">
          <button type="button" className="changes__main pressable" onClick={() => onOpen(entry.resource)} disabled={entry.resource.type !== 'file'}>
            <span className="changes__name">{entry.resource.path || entry.resource.name}</span>
            <span className="changes__meta">
              {t('library.changedBy', { id: entry.modifier_id.slice(0, 8) })} · {formatDateTime(entry.changed_at, locale)}
            </span>
          </button>
          <Download size={14} className="changes__icon" />
        </li>
      ))}
    </ul>
  );
}
