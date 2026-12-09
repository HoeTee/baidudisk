import { Download, History, RotateCcw } from 'lucide-react';
import { useEffect, useState } from 'react';
import { Badge } from '@astryxdesign/core/Badge';
import { Button } from '@astryxdesign/core/Button';
import { Text } from '@astryxdesign/core/Text';
import { startNativeDownload } from '../api/archives';
import { errorMessage } from '../api/client';
import { listVersions, restoreVersion, versionContentUrl } from '../api/history';
import type { Item, Version } from '../api/types';
import { useLocale, useT } from '../i18n';
import { extensionOf } from '../lib/fileTypes';
import { formatBytes, formatDateTime } from '../lib/ui';
import { Modal } from './Modal';

interface VersionHistoryDialogProps {
  file: Item | null;
  onClose: () => void;
  /** Called after a restore so the caller can re-list the folder. */
  onRestored?: () => void;
}

/** Version list with per-revision download and "restore as new version". */
export function VersionHistoryDialog({ file, onClose, onRestored }: VersionHistoryDialogProps) {
  const t = useT();
  const locale = useLocale();
  const [versions, setVersions] = useState<Version[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);

  useEffect(() => {
    if (!file) return;
    let cancelled = false;
    setLoading(true);
    setError(null);
    listVersions(file.id, { limit: 100 })
      .then(({ data }) => {
        if (!cancelled) setVersions(data.items);
      })
      .catch((error_: unknown) => {
        if (!cancelled) setError(errorMessage(error_));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [file]);

  const download = (version: Version) => {
    if (!file) return;
    const ext = extensionOf(file.name);
    const stem = ext ? file.name.slice(0, -(ext.length + 1)) : file.name;
    startNativeDownload(versionContentUrl(file.id, version.id), `${stem} (${version.id.slice(0, 8)})${ext ? `.${ext}` : ''}`);
  };

  const restore = async (version: Version) => {
    if (!file) return;
    setBusyId(version.id);
    setError(null);
    try {
      await restoreVersion(file.id, version.id);
      onRestored?.();
      const { data } = await listVersions(file.id, { limit: 100 });
      setVersions(data.items);
    } catch (error_: unknown) {
      setError(errorMessage(error_));
    } finally {
      setBusyId(null);
    }
  };

  return (
    <Modal isOpen={file !== null} onClose={onClose} title={t('versions.title')} description={file?.name} testId="version-history-dialog" width={560}>
      {error ? <Text className="share__error">{error}</Text> : null}
      {loading ? (
        <Text color="secondary">{t('common.loading')}</Text>
      ) : versions.length === 0 ? (
        <Text color="secondary">{t('versions.empty')}</Text>
      ) : (
        <ul className="versions">
          {versions.map((version, index) => {
            const isCurrent = file?.version_id ? file.version_id === version.id : index === 0;
            return (
              <li key={version.id} className="versions__row" data-testid="version-row">
                <span className="versions__icon">
                  <History size={16} />
                </span>
                <span className="versions__body">
                  <span className="versions__title">
                    {isCurrent ? t('versions.current') : t('versions.revision', { id: version.id.slice(0, 8) })}
                    {isCurrent ? (
                      <Badge variant="info" label={t('versions.currentBadge')} />
                    ) : null}
                  </span>
                  <span className="versions__meta">
                    {formatBytes(version.size_bytes)} · {version.created_at ? formatDateTime(version.created_at, locale) : '—'}
                  </span>
                </span>
                <span className="versions__actions">
                  <Button type="button" variant="ghost" size="sm" label={t('common.download')} icon={<Download size={15} />} onClick={() => download(version)} />
                  {isCurrent ? null : (
                    <Button
                      type="button"
                      variant="secondary"
                      size="sm"
                      label={t('versions.restore')}
                      icon={<RotateCcw size={15} />}
                      isLoading={busyId === version.id}
                      isDisabled={busyId !== null && busyId !== version.id}
                      onClick={() => void restore(version)}
                    />
                  )}
                </span>
              </li>
            );
          })}
        </ul>
      )}
    </Modal>
  );
}
