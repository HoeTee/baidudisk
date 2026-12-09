import { Copy, Check, Trash2, ShieldCheck, Send, Inbox } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { Badge } from '@astryxdesign/core/Badge';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Tab, TabList } from '@astryxdesign/core/TabList';
import { Text } from '@astryxdesign/core/Text';
import { useNavigate } from 'react-router-dom';
import { startNativeDownload } from '../api/archives';
import { ApiError, errorMessage } from '../api/client';
import { fileOriginalUrl } from '../api/files';
import { deleteShare, listGrants, listIncomingGrants, listMyShares, listOutgoingGrants, revokeGrant } from '../api/sharing';
import type { Grant, Item, ShareLink } from '../api/types';
import { FileViewerModal } from '../components/FileViewerModal';
import { Modal } from '../components/Modal';
import { PageHeader } from '../components/PageHeader';
import { ResourceList } from '../components/ResourceList';
import { useLocale, useT } from '../i18n';
import { formatDate, formatDateTime } from '../lib/ui';
import './pages.css';

export type SharingMode = 'mine' | 'incoming';

/** A granted row; `resource_type` is kept so a drive grant can be told apart from a folder item. */
type GrantedRow = Item & { resource_type?: string };

/** `/shared` (my links + outgoing grants) and `/shared-with-me` (incoming grants). */
export function SharingPage({ mode }: { mode: SharingMode }) {
  const t = useT();
  const navigate = useNavigate();
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [viewer, setViewer] = useState<Item | null>(null);
  const [grantItem, setGrantItem] = useState<Item | null>(null);

  return (
    <div className="page">
      <PageHeader
        title={mode === 'mine' ? t('category.myShares') : t('category.sharedWithMe')}
        description={mode === 'mine' ? t('sharing.mineHint') : t('sharing.incomingHint')}
        actions={
          <TabList value={mode} onChange={(value) => navigate(value === 'incoming' ? '/shared-with-me' : '/shared')} aria-label={t('nav.shared')}>
            <Tab value="mine" label={t('category.myShares')} icon={<Send size={15} />} />
            <Tab value="incoming" label={t('category.sharedWithMe')} icon={<Inbox size={15} />} />
          </TabList>
        }
      />
      <div className="page__body">
        {notice ? <Banner status="success" title={notice} isDismissable onDismiss={() => setNotice(null)} className="files__banner" /> : null}
        {error ? <Banner status="error" title={error} isDismissable onDismiss={() => setError(null)} className="files__banner" /> : null}
        {mode === 'mine' ? (
          <>
            <MyLinks
              onError={setError}
              onNotice={setNotice}
              onPreview={setViewer}
            />
            <GrantedItems
              kind="outgoing"
              onError={setError}
              onNotice={setNotice}
              onPreview={setViewer}
              onManage={setGrantItem}
            />
          </>
        ) : (
          <GrantedItems kind="incoming" onError={setError} onNotice={setNotice} onPreview={setViewer} />
        )}
      </div>
      <FileViewerModal file={viewer} onClose={() => setViewer(null)} />
      <GrantsDialog item={grantItem} onClose={() => setGrantItem(null)} onNotice={setNotice} onError={setError} />
    </div>
  );
}

function useCopy() {
  const [copied, setCopied] = useState<string | null>(null);
  const copy = async (link: ShareLink) => {
    const url = link.url ?? `${window.location.origin}/s/${link.token ?? ''}`;
    try {
      await navigator.clipboard.writeText(url);
    } catch {
      const area = document.createElement('textarea');
      area.value = url;
      document.body.append(area);
      area.select();
      document.execCommand('copy');
      area.remove();
    }
    setCopied(link.id);
    setTimeout(() => setCopied(null), 1600);
  };
  return { copied, copy };
}

interface SectionProps {
  onError: (message: string) => void;
  onNotice: (message: string) => void;
  onPreview: (item: Item) => void;
}

function MyLinks({ onError, onNotice }: SectionProps) {
  const t = useT();
  const locale = useLocale();
  const [links, setLinks] = useState<ShareLink[]>([]);
  const [loading, setLoading] = useState(true);
  const { copied, copy } = useCopy();

  const load = useCallback(async () => {
    setLoading(true);
    try {
      setLinks((await listMyShares({ per_page: 100 })).data);
    } catch (error_) {
      onError(error_ instanceof ApiError ? error_.message : errorMessage(error_));
    } finally {
      setLoading(false);
    }
  }, [onError]);

  useEffect(() => {
    void load();
  }, [load]);

  const revoke = async (link: ShareLink) => {
    try {
      await deleteShare(link.id);
      onNotice(t('sharing.linkRevoked', { name: link.item_name }));
      await load();
    } catch (error_) {
      onError(errorMessage(error_));
    }
  };

  return (
    <section className="share-section" data-testid="my-shares-section">
      <div className="share-section__head">
        <Text weight="medium" className="share-section__title">
          {t('sharing.links', { count: links.length })}
        </Text>
      </div>
      {loading ? (
        <Text color="secondary">{t('common.loading')}</Text>
      ) : links.length === 0 ? (
        <Text color="secondary" className="share-section__empty">
          {t('sharing.noLinks')}
        </Text>
      ) : (
        <ul className="share__list">
          {links.map((link) => (
            <li key={link.id} className="share__item" data-testid="share-link-row">
              <div className="share__item-body">
                <span className="share__item-name">{link.item_name}</span>
                <span className="share__item-url">{link.url ?? `${window.location.origin}/s/${link.token ?? ''}`}</span>
                <span className="share__item-meta">
                  {t('share.downloadsCount', { count: link.download_count })}
                  {link.max_downloads ? ` / ${link.max_downloads}` : ''} · {formatDate(link.created_at, locale)}
                  {link.has_password ? ` · ${t('share.hasPassword')}` : ''}
                  {link.mode === 'upload_only' ? ` · ${t('share.modeUploadOnly')}` : ''}
                </span>
              </div>
              <span className="share__tags">
                {link.expires_at ? <Badge variant={Date.parse(link.expires_at) < Date.now() ? 'error' : 'neutral'} label={`${t('share.expires')} ${formatDate(link.expires_at, locale)}`} /> : null}
              </span>
              <Button type="button" variant="ghost" size="sm" label={copied === link.id ? t('share.copied') : t('share.copy')} icon={copied === link.id ? <Check size={15} /> : <Copy size={15} />} onClick={() => void copy(link)} />
              <button type="button" className="share__revoke pressable" onClick={() => void revoke(link)} aria-label={t('share.revoke')} title={t('share.revoke')} data-testid="share-link-revoke-btn">
                <Trash2 size={15} />
              </button>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

interface GrantedProps extends SectionProps {
  kind: 'incoming' | 'outgoing';
  onManage?: (item: Item) => void;
}

function GrantedItems({ kind, onError, onPreview, onManage }: GrantedProps) {
  const t = useT();
  const navigate = useNavigate();
  const [items, setItems] = useState<GrantedRow[]>([]);
  const [loading, setLoading] = useState(true);
  const load = useCallback(async () => {
    setLoading(true);
    try {
      const { data } = kind === 'incoming' ? await listIncomingGrants({ limit: 200 }) : await listOutgoingGrants({ limit: 200 });
      setItems(data.items);
    } catch (error_) {
      onError(error_ instanceof ApiError ? error_.message : errorMessage(error_));
    } finally {
      setLoading(false);
    }
  }, [kind, onError]);
  useEffect(() => {
    void load();
  }, [load]);

  // A granted drive arrives as `resource_type: "drive"`; it opens at its root instead of a viewer.
  const open = (item: GrantedRow) => {
    if (item.resource_type === 'drive') navigate(`/files?drive=${encodeURIComponent(item.id)}`);
    else if (item.type === 'file') onPreview(item);
    else navigate(`/files/${encodeURIComponent(item.id)}`);
  };

  return (
    <section className="share-section" data-testid={`${kind}-grants-section`}>
      <Text weight="medium" className="share-section__title">
        {kind === 'incoming' ? t('sharing.incomingItems', { count: items.length }) : t('sharing.outgoingItems', { count: items.length })}
      </Text>
      <ResourceList
        items={items}
        view="list"
        loading={loading}
        isSelectable={false}
        onOpen={open}
        emptyTitle={t('common.empty')}
        quickActions={(item) => (
          <>
            {item.type === 'file' ? (
              <button type="button" className="rlist__action rlist__action--label pressable" onClick={() => startNativeDownload(fileOriginalUrl(item.id), item.name)}>
                {t('common.download')}
              </button>
            ) : null}
            {onManage ? (
              <button type="button" className="rlist__action rlist__action--label pressable" onClick={() => onManage({ ...item, type: (item as GrantedRow).resource_type ?? item.type } as Item)} data-testid="sharing-manage-grants-btn">
                {t('sharing.manageGrants')}
              </button>
            ) : null}
          </>
        )}
      />
    </section>
  );
}

function GrantsDialog({ item, onClose, onNotice, onError }: { item: Item | null; onClose: () => void; onNotice: (message: string) => void; onError: (message: string) => void }) {
  const t = useT();
  const locale = useLocale();
  const [grants, setGrants] = useState<Grant[]>([]);
  const [loading, setLoading] = useState(false);
  useEffect(() => {
    if (!item) return;
    let cancelled = false;
    setLoading(true);
    listGrants({ type: item.type, id: item.id })
      .then(({ data }) => {
        if (!cancelled) setGrants(data);
      })
      .catch((error_: unknown) => {
        if (!cancelled) onError(errorMessage(error_));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [item, onError]);

  const revoke = async (grant: Grant) => {
    try {
      await revokeGrant(grant.id);
      setGrants((current) => current.filter((entry) => entry.id !== grant.id));
      onNotice(t('sharing.grantRevoked'));
    } catch (error_) {
      onError(errorMessage(error_));
    }
  };

  return (
    <Modal isOpen={item !== null} onClose={onClose} title={t('sharing.grantsFor', { name: item?.name ?? '' })} testId="grants-dialog" width={560}>
      {loading ? <Text color="secondary">{t('common.loading')}</Text> : null}
      {!loading && grants.length === 0 ? <Text color="secondary">{t('sharing.noGrants')}</Text> : null}
      <ul className="grants">
        {grants.map((grant) => (
          <li key={grant.id} className="grants__row" data-testid="grant-row">
            <span className="grants__icon">
              <ShieldCheck size={16} />
            </span>
            <span className="grants__body">
              <span className="grants__title">
                {grant.subject.type === 'group' ? t('sharing.group') : t('sharing.user')} · {grant.subject.id.slice(0, 8)}
                <Badge variant={grant.role === 'owner' ? 'warning' : grant.role === 'editor' ? 'info' : 'neutral'} label={grant.role} />
              </span>
              <span className="grants__meta">
                {formatDateTime(grant.granted_at, locale)}
                {grant.expires_at ? ` · ${t('share.expires')} ${formatDate(grant.expires_at, locale)}` : ''}
              </span>
            </span>
            <Button type="button" variant="secondary" size="sm" label={t('share.revoke')} onClick={() => void revoke(grant)} data-testid="grant-revoke-btn" />
          </li>
        ))}
      </ul>
    </Modal>
  );
}
