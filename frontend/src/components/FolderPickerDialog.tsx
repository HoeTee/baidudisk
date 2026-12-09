import { ArrowLeft, ChevronRight, Folder, FolderOpen } from 'lucide-react';
import { useEffect, useState } from 'react';
import { Button } from '@astryxdesign/core/Button';
import { Text } from '@astryxdesign/core/Text';
import { errorMessage } from '../api/client';
import { listFolderResources, listFolderRoots } from '../api/folders';
import type { Item } from '../api/types';
import { useT } from '../i18n';
import { Modal } from './Modal';

interface FolderPickerDialogProps {
  isOpen: boolean;
  title: string;
  description?: string;
  /** Folders the caller refuses as a destination (the moved folder itself, its parent). */
  excluded?: string[];
  onPick: (folderId: string, folder: { id: string; name: string } | null) => void;
  onClose: () => void;
}

interface Crumb {
  id: string;
  name: string;
}

/** Baidu-style move/copy destination picker: drive roots → drill down → "select here". */
export function FolderPickerDialog({ isOpen, title, description, excluded = [], onPick, onClose }: FolderPickerDialogProps) {
  const t = useT();
  const [chain, setChain] = useState<Crumb[]>([]);
  const [roots, setRoots] = useState<Item[]>([]);
  const [folders, setFolders] = useState<Item[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!isOpen) return;
    setChain([]);
    setError(null);
    let cancelled = false;
    setLoading(true);
    listFolderRoots()
      .then(({ data }) => {
        if (cancelled) return;
        setRoots(data);
        setFolders(data);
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
  }, [isOpen, setFolders]);

  const drill = (folder: Crumb) => {
    setChain((current) => [...current, folder]);
    setLoading(true);
    setError(null);
    listFolderResources(folder.id, { resource_types: 'folder', limit: 200 })
      .then(({ data }) => setFolders(data.items.filter((entry) => entry.type === 'folder')))
      .catch((error_: unknown) => setError(errorMessage(error_)))
      .finally(() => setLoading(false));
  };

  const jump = (index: number) => {
    const next = chain.slice(0, index + 1);
    setChain(next);
    setLoading(true);
    setError(null);
    const target = next.at(-1);
    const request = target
      ? listFolderResources(target.id, { resource_types: 'folder', limit: 200 }).then(({ data }) => data.items.filter((entry) => entry.type === 'folder'))
      : Promise.resolve(roots);
    request.then(setFolders).catch((error_: unknown) => setError(errorMessage(error_))).finally(() => setLoading(false));
  };

  const current = chain.at(-1) ?? null;
  const currentId = current?.id ?? null;
  const canPick = currentId !== null && !excluded.includes(currentId);
  const listing = folders.filter((folder) => !excluded.includes(folder.id));

  return (
    <Modal
      isOpen={isOpen}
      onClose={onClose}
      title={title}
      description={description}
      testId="folder-picker-dialog"
      width={560}
      footer={
        <>
          <Button type="button" variant="secondary" label={t('common.cancel')} onClick={onClose} />
          <Button
            type="button"
            variant="primary"
            label={t('picker.selectHere')}
            isDisabled={!canPick || loading}
            onClick={() => currentId && onPick(currentId, current)}
            data-testid="folder-picker-confirm"
          />
        </>
      }
    >
      <nav className="picker__crumbs" aria-label={t('picker.location')}>
        <button type="button" className="picker__crumb pressable" onClick={() => jump(-1)}>
          <FolderOpen size={14} />
          {t('picker.allLocations')}
        </button>
        {chain.map((crumb, index) => (
          <span key={crumb.id} className="picker__crumb-wrap">
            <ChevronRight size={13} className="picker__sep" />
            <button type="button" className={`picker__crumb pressable${index === chain.length - 1 ? ' picker__crumb--current' : ''}`} onClick={() => jump(index)}>
              {crumb.name}
            </button>
          </span>
        ))}
      </nav>
      {error ? <Text className="share__error">{error}</Text> : null}
      {chain.length ? (
        <button type="button" className="picker__up pressable" onClick={() => jump(chain.length - 2)}>
          <ArrowLeft size={14} />
          {t('picker.upOneLevel')}
        </button>
      ) : null}
      <ul className="picker__list">
        {loading ? (
          <li className="picker__hint">{t('common.loading')}</li>
        ) : listing.length === 0 ? (
          <li className="picker__hint">{t('picker.noFolders')}</li>
        ) : (
          listing.map((folder) => (
            <li key={folder.id}>
              <button type="button" className="picker__row pressable" onClick={() => drill({ id: folder.id, name: folder.name })} data-testid="picker-folder-row">
                <span className="picker__icon">
                  <Folder size={17} />
                </span>
                <span className="picker__name">{folder.name}</span>
                <ChevronRight size={14} className="picker__chevron" />
              </button>
            </li>
          ))
        )}
      </ul>
    </Modal>
  );
}
