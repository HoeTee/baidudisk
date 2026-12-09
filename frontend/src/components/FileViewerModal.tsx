import { Download, ExternalLink, FileQuestion } from 'lucide-react';
import { useEffect, useState } from 'react';
import { Button } from '@astryxdesign/core/Button';
import { Text } from '@astryxdesign/core/Text';
import { ApiError } from '../api/client';
import { fileOriginalUrl, filePreviewUrl } from '../api/files';
import type { Item } from '../api/types';
import { getEditorUrl, hostPageUrl, supportedExtensions, wopiEnabled } from '../api/wopi';
import { useT } from '../i18n';
import { extensionOf, previewKind } from '../lib/fileTypes';
import { formatBytes } from '../lib/ui';
import { startNativeDownload } from '../api/archives';
import { useSession } from '../state/session';
import { Modal } from './Modal';
import { FileTypeIcon } from './FileTypeIcon';

const TEXT_PREVIEW_LIMIT = 2 * 1024 * 1024;
const PDF_PREVIEW_LIMIT = 50 * 1024 * 1024;

type OfficeState =
  | { status: 'idle' }
  | { status: 'checking' }
  | { status: 'ready'; url: string }
  | { status: 'unavailable' };

/** Authenticated original bytes URL (`?original=true`, optional `&share=<linkId>`). */
function originalUrl(id: string, share?: string): string {
  const base = fileOriginalUrl(id);
  return share ? `${base}&share=${encodeURIComponent(share)}` : base;
}

/** Server representation URL (`/api/web/files/{id}/preview`, optional `?share=<linkId>`). */
function previewStreamUrl(id: string, share?: string): string {
  const base = filePreviewUrl(id);
  return share ? `${base}?share=${encodeURIComponent(share)}` : base;
}

interface FileViewerModalProps {
  file: Item | null;
  onClose: () => void;
  /** Public-link ring selection (`?share=<link id>`) for visitor requests. */
  share?: string;
}

/**
 * Single-click viewer:
 * - Office documents (.docx/.xlsx/.pptx/...) go through the WOPI gate: when
 *   `features.wopi !== true`, zero `/api/wopi/*` or `/wopi/*` requests are fired.
 *   When enabled, checks `/wopi/supported-extensions`, mints a short-lived token
 *   via `GET /api/wopi/editor-url`, and frames `/wopi/edit/{id}?access_token=...`.
 * - PDFs fetch authenticated original bytes into a same-origin `application/pdf`
 *   blob URL so every browser renders them natively in an `<iframe>`.
 * - Images, audio, video and text use authenticated preview/original URLs cleanly.
 */
export function FileViewerModal({ file, onClose, share }: FileViewerModalProps) {
  const t = useT();
  const session = useSession();
  const config = session.config;
  const kind = file ? previewKind(file) : 'none';
  const [office, setOffice] = useState<OfficeState>({ status: 'idle' });

  useEffect(() => {
    if (!file || previewKind(file) !== 'office') {
      setOffice({ status: 'idle' });
      return;
    }
    if (!config || !wopiEnabled(config) || share) {
      setOffice({ status: 'unavailable' });
      return;
    }
    let cancelled = false;
    setOffice({ status: 'checking' });
    const extension = extensionOf(file.name);
    (async () => {
      try {
        const list = await supportedExtensions(config);
        if (cancelled) return;
        if (!list.includes(extension)) {
          setOffice({ status: 'unavailable' });
          return;
        }
        let minted;
        try {
          minted = await getEditorUrl(config, file.id, 'edit');
        } catch {
          minted = await getEditorUrl(config, file.id, 'view');
        }
        if (cancelled) return;
        setOffice({ status: 'ready', url: hostPageUrl(config, file.id, minted.data.access_token) });
      } catch {
        if (!cancelled) setOffice({ status: 'unavailable' });
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [file, config, share]);

  const download = () => {
    if (file) startNativeDownload(originalUrl(file.id, share), file.name);
  };

  const fallback = (
    <div className="viewer__fallback">
      {file ? <FileTypeIcon item={file} size={40} /> : <FileQuestion size={40} />}
      <Text weight="medium">{t('viewer.noPreview')}</Text>
      <Text size="sm" color="secondary">
        {t('viewer.noPreviewHint', { size: file ? formatBytes(file.size) : '0 B' })}
      </Text>
      <Button type="button" variant="primary" label={t('common.download')} icon={<Download size={16} />} onClick={download} />
    </div>
  );

  const renderBody = () => {
    if (!file) return null;
    switch (kind) {
      case 'image':
        return <ImagePreview id={file.id} name={file.name} share={share} />;
      case 'video':
        return <video className="viewer__media" src={previewStreamUrl(file.id, share)} controls autoPlay playsInline />;
      case 'audio':
        return <AudioPreview id={file.id} name={file.name} share={share} />;
      case 'pdf':
        return file.size <= PDF_PREVIEW_LIMIT ? <PdfPreview id={file.id} name={file.name} share={share} fallback={fallback} /> : fallback;
      case 'text':
        return file.size <= TEXT_PREVIEW_LIMIT ? <TextPreview id={file.id} share={share} /> : fallback;
      case 'office':
        if (office.status === 'checking') {
          return (
            <div className="viewer__fallback" data-testid="viewer-office-loading">
              <FileTypeIcon item={file} size={40} />
              <Text color="secondary">{t('common.loading')}</Text>
            </div>
          );
        }
        if (office.status === 'ready') {
          return (
            <iframe
              className="viewer__frame"
              src={office.url}
              title={file.name}
              allow="clipboard-read; clipboard-write"
              data-testid="viewer-office-frame"
            />
          );
        }
        return fallback;
      default:
        return fallback;
    }
  };

  const wide = kind === 'image' || kind === 'office' || kind === 'pdf';

  return (
    <Modal
      isOpen={file !== null}
      onClose={onClose}
      title={file?.name ?? ''}
      width={kind === 'office' || kind === 'pdf' ? 1140 : wide ? 960 : 640}
      testId="file-viewer-dialog"
      className="viewer"
      footer={
        <>
          <span className="viewer__meta">{file ? formatBytes(file.size) : ''}</span>
          {kind === 'office' && office.status === 'ready' ? (
            <Button
              type="button"
              variant="secondary"
              label={t('common.open')}
              icon={<ExternalLink size={15} />}
              onClick={() => window.open(office.url, '_blank', 'noopener,noreferrer')}
            />
          ) : null}
          <Button type="button" variant="secondary" label={t('common.download')} icon={<Download size={16} />} onClick={download} isDisabled={!file} />
          <Button type="button" variant="primary" label={t('common.close')} onClick={onClose} data-testid="file-viewer-close-btn" />
        </>
      }
    >
      <div className={`viewer__stage viewer__stage--${kind}`}>{renderBody()}</div>
    </Modal>
  );
}

function ImagePreview({ id, name, share }: { id: string; name: string; share?: string }) {
  const [src, setSrc] = useState<string>(() => (extensionOf(name) === 'png' ? previewStreamUrl(id, share) : originalUrl(id, share)));
  const [triedOriginal, setTriedOriginal] = useState(() => extensionOf(name) !== 'png');

  useEffect(() => {
    const isPng = extensionOf(name) === 'png';
    setSrc(isPng ? previewStreamUrl(id, share) : originalUrl(id, share));
    setTriedOriginal(!isPng);
  }, [id, name, share]);

  return (
    <img
      className="viewer__media"
      src={src}
      alt={name}
      onError={() => {
        if (!triedOriginal) {
          setTriedOriginal(true);
          setSrc(originalUrl(id, share));
        }
      }}
    />
  );
}

function PdfPreview({ id, name, share, fallback }: { id: string; name: string; share?: string; fallback: React.ReactNode }) {
  const t = useT();
  const [blobUrl, setBlobUrl] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    let cancelled = false;
    let created: string | null = null;
    setBlobUrl(null);
    setFailed(false);
    fetch(originalUrl(id, share), { credentials: 'include' })
      .then(async (response) => {
        if (!response.ok) throw new ApiError(response.status, 'request_failed', originalUrl(id, share), response.statusText);
        return response.arrayBuffer();
      })
      .then((buf) => {
        if (cancelled) return;
        created = URL.createObjectURL(new Blob([buf], { type: 'application/pdf' }));
        setBlobUrl(created);
      })
      .catch(() => {
        if (!cancelled) setFailed(true);
      });
    return () => {
      cancelled = true;
      if (created) URL.revokeObjectURL(created);
    };
  }, [id, share]);

  if (failed) return <>{fallback}</>;
  if (!blobUrl) {
    return (
      <div className="viewer__fallback">
        <Text color="secondary">{t('common.loading')}</Text>
      </div>
    );
  }
  return <iframe className="viewer__frame" src={blobUrl} title={name} data-testid="viewer-pdf-frame" />;
}

function AudioPreview({ id, name, share }: { id: string; name: string; share?: string }) {
  return (
    <div className="viewer__audio">
      <FileTypeIcon item={{ type: 'file', name, category: 'Audio' }} size={44} />
      <audio src={previewStreamUrl(id, share)} controls autoPlay />
    </div>
  );
}

function TextPreview({ id, share }: { id: string; share?: string }) {
  const t = useT();
  const [text, setText] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let cancelled = false;
    setText(null);
    setFailed(false);
    const url = originalUrl(id, share);
    fetch(url, { credentials: 'include' })
      .then(async (response) => {
        if (!response.ok) throw new ApiError(response.status, 'request_failed', url, response.statusText);
        return response.text();
      })
      .then((body) => {
        if (!cancelled) setText(body);
      })
      .catch(() => {
        if (!cancelled) setFailed(true);
      });
    return () => {
      cancelled = true;
    };
  }, [id, share]);
  if (failed) return <Text color="secondary">{t('common.networkError')}</Text>;
  return <pre className="viewer__text">{text ?? t('common.loading')}</pre>;
}
