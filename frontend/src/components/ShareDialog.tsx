import { Check, Copy, Link2, Lock, Trash2, Upload } from 'lucide-react';
import { useEffect, useState } from 'react';
import { Badge } from '@astryxdesign/core/Badge';
import { Button } from '@astryxdesign/core/Button';
import { Text } from '@astryxdesign/core/Text';
import { TextInput } from '@astryxdesign/core/TextInput';
import { errorMessage } from '../api/client';
import { createShare, deleteShare, listMyShares } from '../api/sharing';
import type { Item, ShareLink, ShareMode } from '../api/types';
import { useT } from '../i18n';
import { formatDate } from '../lib/ui';
import { Modal } from './Modal';

const EXPIRIES = ['never', '1', '7', '30'] as const;
type Expiry = (typeof EXPIRIES)[number];

interface ShareDialogProps {
  /** One item, or the whole selection for a batch share (download links only). */
  items: Item[];
  onClose: () => void;
}

function localeOf(): string {
  return typeof document !== 'undefined' && document.documentElement.lang ? document.documentElement.lang : 'zh';
}

/** Share link composer: password, expiry, download cap, preview-only and the folder collection box. */
export function ShareDialog({ items, onClose }: ShareDialogProps) {
  const t = useT();
  const locale = localeOf();
  const key = items.map((item) => item.id).join('|');
  const single = items.length === 1 ? items[0] : undefined;
  const isFolder = single?.type === 'folder';
  const [password, setPassword] = useState('');
  const [expiry, setExpiry] = useState<Expiry>('never');
  const [maxDownloads, setMaxDownloads] = useState('');
  const [previewOnly, setPreviewOnly] = useState(false);
  const [mode, setMode] = useState<ShareMode>('download');
  const [existing, setExisting] = useState<ShareLink[]>([]);
  const [created, setCreated] = useState<ShareLink[]>([]);
  const [busy, setBusy] = useState(false);
  const [copied, setCopied] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!items.length) return;
    setPassword('');
    setExpiry('never');
    setMaxDownloads('');
    setPreviewOnly(false);
    setMode('download');
    setCreated([]);
    setError(null);
    let cancelled = false;
    Promise.all(items.map((item) => listMyShares({ item_id: item.id, item_type: item.type }).catch(() => ({ data: [] as ShareLink[] }))))
      .then((pages) => {
        if (cancelled) return;
        const seen = new Set<string>();
        setExisting(pages.flatMap(({ data }) => data).filter((link) => (seen.has(link.id) ? false : (seen.add(link.id), true))));
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, [key]);

  const linkUrl = (link: ShareLink) => link.url ?? `${window.location.origin}/s/${link.token ?? ''}`;

  const copy = async (link: ShareLink) => {
    const url = linkUrl(link);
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

  const submit = async () => {
    if (!items.length) return;
    setBusy(true);
    setError(null);
    const cap = Number.parseInt(maxDownloads, 10);
    const expiresAt = expiry === 'never' ? null : new Date(Date.now() + Number(expiry) * 86400_000).toISOString();
    const links: ShareLink[] = [];
    try {
      for (const item of items) {
        const { data } = await createShare({
          item_id: item.id,
          item_type: item.type,
          item_name: item.name,
          password: password || undefined,
          expires_at: expiresAt,
          max_downloads: Number.isFinite(cap) && cap > 0 ? cap : undefined,
          preview_only: previewOnly,
          mode: item.type === 'folder' ? mode : undefined
        });
        links.push(data);
      }
      setCreated(links);
      setExisting((current) => [...links, ...current.filter((link) => !links.some((entry) => entry.id === link.id))]);
    } catch (error_) {
      setError(errorMessage(error_));
      setCreated(links);
    } finally {
      setBusy(false);
    }
  };

  const revoke = async (link: ShareLink) => {
    await deleteShare(link.id).catch(() => undefined);
    setExisting((links) => links.filter((entry) => entry.id !== link.id));
    setCreated((current) => current.filter((entry) => entry.id !== link.id));
  };

  return (
    <Modal
      isOpen={items.length > 0}
      onClose={onClose}
      title={t('share.title')}
      description={single ? single.name : t('share.batchDescription', { count: items.length })}
      testId="share-dialog"
      width={540}
      footer={
        <>
          <Button type="button" variant="secondary" label={t('common.close')} onClick={onClose} />
          <Button type="button" variant="primary" label={t('share.create')} isLoading={busy} isDisabled={!items.length} onClick={() => void submit()} data-testid="share-create-btn" />
        </>
      }
    >
      {error ? <Text className="share__error">{error}</Text> : null}
      {created.length ? (
        <div className="share__created" data-testid="share-created">
          <Text weight="medium">{t('share.createdTitle')}</Text>
          <ul className="share__list">
            {created.map((link) => (
              <li key={link.id} className="share__item" data-testid="share-created-item">
                <div className="share__item-body">
                  <span className="share__item-name">{link.item_name}</span>
                  <input className="share__link-input" readOnly value={linkUrl(link)} onFocus={(event) => event.target.select()} aria-label={t('share.link')} data-testid="share-created-url" />
                  <span className="share__tags">
                    {link.has_password ? (
                      <Badge variant="warning" label={t('share.hasPassword')} icon={<Lock size={12} />} />
                    ) : null}
                    {link.mode === 'upload_only' ? (
                      <Badge variant="info" label={t('share.modeUploadOnly')} icon={<Upload size={12} />} />
                    ) : null}
                    {link.expires_at ? <Badge variant="neutral" label={`${t('share.expires')} ${formatDate(link.expires_at, locale)}`} /> : null}
                    {link.max_downloads ? <Badge variant="neutral" label={t('share.maxDownloadsValue', { count: link.max_downloads })} /> : null}
                  </span>
                </div>
                <Button type="button" variant="primary" size="sm" label={copied === link.id ? t('share.copied') : t('share.copy')} icon={copied === link.id ? <Check size={15} /> : <Copy size={15} />} onClick={() => void copy(link)} data-testid="share-copy-btn" />
              </li>
            ))}
          </ul>
          <Text size="sm" color="secondary" className="share__hint">
            {created.some((link) => link.mode === 'upload_only') ? t('share.uploadOnlyHint') : t('share.downloadHint')}
          </Text>
        </div>
      ) : (
        <div className="share__form">
          <TextInput
            label={t('share.password')}
            type="password"
            value={password}
            onChange={setPassword}
            placeholder={t('share.passwordPlaceholder')}
            description={t('share.passwordHint')}
            isLabelHidden={false}
            data-testid="share-password-input"
          />
          <div className="share__row">
            <label className="share__field">
              <span className="share__label">{t('share.expiry')}</span>
              <select className="share__select" value={expiry} onChange={(event) => setExpiry(event.target.value as Expiry)} data-testid="share-expiry-select">
                {EXPIRIES.map((value) => (
                  <option key={value} value={value}>
                    {value === 'never' ? t('share.expiryNever') : t('share.expiryDays', { days: value })}
                  </option>
                ))}
              </select>
            </label>
            <label className="share__field">
              <span className="share__label">{t('share.maxDownloads')}</span>
              <input className="share__input" type="number" min="1" value={maxDownloads} placeholder={t('share.unlimited')} onChange={(event) => setMaxDownloads(event.target.value)} data-testid="share-max-downloads-input" />
            </label>
          </div>
          {isFolder ? (
            <div className="share__modes" role="radiogroup" aria-label={t('share.mode')}>
              <button type="button" role="radio" aria-checked={mode === 'download'} className={`share__mode pressable${mode === 'download' ? ' share__mode--active' : ''}`} onClick={() => setMode('download')} data-testid="share-mode-download">
                <Link2 size={18} />
                <span className="share__mode-title">{t('share.modeDownload')}</span>
                <span className="share__mode-hint">{t('share.modeDownloadHint')}</span>
              </button>
              <button
                type="button"
                role="radio"
                aria-checked={mode === 'upload_only'}
                className={`share__mode pressable${mode === 'upload_only' ? ' share__mode--active' : ''}`}
                onClick={() => {
                  setMode('upload_only');
                  setPreviewOnly(false);
                }}
                data-testid="share-mode-upload-only"
              >
                <Upload size={18} />
                <span className="share__mode-title">{t('share.modeUploadOnly')}</span>
                <span className="share__mode-hint">{t('share.modeUploadOnlyHint')}</span>
              </button>
            </div>
          ) : null}
          <label className="share__toggle">
            <input type="checkbox" checked={previewOnly} disabled={mode === 'upload_only'} onChange={(event) => setPreviewOnly(event.target.checked)} data-testid="share-preview-only" />
            <span>{t('share.previewOnly')}</span>
          </label>
        </div>
      )}
      {existing.length ? (
        <section className="share__existing">
          <Text weight="medium" className="share__section-title">
            {t('share.existing', { count: existing.length })}
          </Text>
          <ul className="share__list">
            {existing.map((link) => (
              <li key={link.id} className="share__item">
                <div className="share__item-body">
                  <span className="share__item-name" title={linkUrl(link)}>
                    {link.item_name}
                  </span>
                  <span className="share__item-meta">
                    {t('share.downloadsCount', { count: link.download_count })}
                    {link.max_downloads ? ` / ${link.max_downloads}` : ''} · {formatDate(link.created_at, locale)}
                    {link.has_password ? ` · ${t('share.hasPassword')}` : ''}
                    {link.mode === 'upload_only' ? ` · ${t('share.modeUploadOnly')}` : ''}
                  </span>
                </div>
                <Button type="button" variant="ghost" size="sm" label={copied === link.id ? t('share.copied') : t('share.copy')} onClick={() => void copy(link)} />
                <button type="button" className="share__revoke pressable" onClick={() => void revoke(link)} aria-label={t('share.revoke')} title={t('share.revoke')} data-testid="share-revoke-btn">
                  <Trash2 size={15} />
                </button>
              </li>
            ))}
          </ul>
        </section>
      ) : null}
    </Modal>
  );
}
