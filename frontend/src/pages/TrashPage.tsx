import { Trash2 } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { ApiError, errorMessage } from '../api/client';
import { emptyTrash, listTrash, purgeTrash, restoreTrash } from '../api/files';
import type { TrashItem } from '../api/types';
import { ConfirmDialog } from '../components/Modal';
import { PageHeader } from '../components/PageHeader';
import { FileViewerModal } from '../components/FileViewerModal';
import { ResourceList } from '../components/ResourceList';
import { useLocale, useT } from '../i18n';
import { formatDate } from '../lib/ui';
import './pages.css';

type Pending = { kind: 'purge'; item: TrashItem } | { kind: 'empty' } | null;

/** `/trash` — restore, purge, empty. Every row shows when it expires. */
export function TrashPage() {
  const t = useT();
  const locale = useLocale();
  const [items, setItems] = useState<TrashItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [pending, setPending] = useState<Pending>(null);
  const [busy, setBusy] = useState(false);
  const [viewer, setViewer] = useState<TrashItem | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const { data } = await listTrash({ limit: 200 });
      setItems(data.items);
    } catch (error_) {
      setError(error_ instanceof ApiError ? error_.message : errorMessage(error_));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const restore = async (item: TrashItem) => {
    setBusy(true);
    setError(null);
    try {
      await restoreTrash(item.id, item.etag);
      setNotice(t('trash.restored', { name: item.name }));
      await load();
    } catch (error_) {
      setError(errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const confirm = async () => {
    if (!pending) return;
    setBusy(true);
    setError(null);
    try {
      if (pending.kind === 'purge') {
        await purgeTrash(pending.item.id, pending.item.etag);
        setNotice(t('trash.purged', { name: pending.item.name }));
      } else {
        await emptyTrash();
        setNotice(t('trash.emptied'));
      }
      setPending(null);
      await load();
    } catch (error_) {
      setError(errorMessage(error_));
      setPending(null);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="page">
      <PageHeader
        title={t('category.trash')}
        description={t('trash.hint')}
        actions={
          <Button type="button" variant="destructive" label={t('trash.emptyAll')} icon={<Trash2 size={15} />} isDisabled={items.length === 0 || busy} onClick={() => setPending({ kind: 'empty' })} data-testid="trash-empty-btn" />
        }
      />
      <div className="page__body">
        {notice ? <Banner status="success" title={notice} isDismissable onDismiss={() => setNotice(null)} className="files__banner" /> : null}
        {error ? <Banner status="error" title={error} isDismissable onDismiss={() => setError(null)} className="files__banner" /> : null}
        <ResourceList
          items={items}
          view="list"
          loading={loading}
          isSelectable={false}
          onOpen={(item) => setViewer(item as TrashItem)}
          emptyTitle={t('trash.empty')}
          emptyDescription={t('trash.emptyHint')}
          quickActions={(item) => (
            <>
              <button type="button" className="rlist__action rlist__action--label pressable" onClick={() => void restore(item as TrashItem)} disabled={busy} data-testid="trash-restore-btn">
                {t('trash.restore')}
              </button>
              <button type="button" className="rlist__action rlist__action--label pressable rlist__action--danger" onClick={() => setPending({ kind: 'purge', item: item as TrashItem })} data-testid="trash-purge-btn">
                {t('trash.purge')}
              </button>
            </>
          )}
          badge={(item) => {
            const trashed = item as TrashItem;
            return (
              <span className="trash-when">
                {t('trash.deletedAt', { date: formatDate(trashed.trashed_at, locale) })}
                {trashed.expires_at ? ` · ${t('trash.expires', { date: formatDate(trashed.expires_at, locale) })}` : ''}
              </span>
            );
          }}
        />
      </div>
      <ConfirmDialog
        isOpen={pending !== null}
        title={pending?.kind === 'purge' ? t('trash.purgeTitle') : t('trash.emptyTitle')}
        message={pending?.kind === 'purge' ? t('trash.purgeHint', { name: pending.item.name }) : t('trash.emptyHintConfirm')}
        confirmLabel={pending?.kind === 'purge' ? t('trash.purge') : t('trash.emptyAll')}
        busy={busy}
        onConfirm={confirm}
        onClose={() => setPending(null)}
      />
      <FileViewerModal file={viewer} onClose={() => setViewer(null)} />
    </div>
  );
}
