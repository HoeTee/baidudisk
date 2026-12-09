import { ArrowLeft, ChevronRight, Folder, FolderOpen, FolderPlus, HardDrive } from 'lucide-react';
import { useEffect, useState } from 'react';
import { Button } from '@astryxdesign/core/Button';
import { Text } from '@astryxdesign/core/Text';
import { errorMessage } from '../api/client';
import { createFolder, listFolderResources, listFolderRoots } from '../api/folders';
import type { Item } from '../api/types';
import { useT } from '../i18n';
import { getDrives, loadDrives } from '../state/drives';
import { Modal, PromptDialog } from './Modal';

interface SaveToDriveModalProps {
  isOpen: boolean;
  /** The shared item the copy is made from. */
  itemName: string;
  /** A refusal of the last save, kept inline so a retry stays in the dialog. */
  error?: string | null;
  busy?: boolean;
  onSave: (folderId: string, folderName: string) => void;
  onClose: () => void;
}

interface Crumb {
  id: string;
  name: string;
}

const subfolders = (id: string) =>
  listFolderResources(id, { resource_types: 'folder', limit: 200 }).then(({ data }) => data.items.filter((entry) => entry.type === 'folder'));

/**
 * Baidu-style "save to my drive" destination picker. It opens inside the
 * personal drive, lists every drive the caller can reach under "all
 * locations", and lets a new subfolder be made on the spot. The save itself
 * stays with the caller: the dialog only names the folder.
 */
export function SaveToDriveModal({ isOpen, itemName, error, busy = false, onSave, onClose }: SaveToDriveModalProps) {
  const t = useT();
  const [chain, setChain] = useState<Crumb[]>([]);
  const [roots, setRoots] = useState<Item[]>([]);
  const [folders, setFolders] = useState<Item[]>([]);
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [newOpen, setNewOpen] = useState(false);
  const [newBusy, setNewBusy] = useState(false);
  const [newError, setNewError] = useState<string | null>(null);
  const current = chain.at(-1) ?? null;

  useEffect(() => {
    if (!isOpen) return;
    let cancelled = false;
    setChain([]);
    setLoadError(null);
    setLoading(true);
    (async () => {
      try {
        await loadDrives().catch(() => []);
        const { data } = await listFolderRoots();
        if (cancelled) return;
        setRoots(data);
        // Open inside the personal drive; a caller without one picks a drive.
        const personal = data.find((root) => root.id === getDrives().personal?.root_folder_id);
        setChain(personal ? [{ id: personal.id, name: personal.name }] : []);
        setFolders(personal ? await subfolders(personal.id) : data);
      } catch (error_) {
        if (!cancelled) setLoadError(errorMessage(error_));
      } finally {
        if (!cancelled) setLoading(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [isOpen]);

  const show = (next: Crumb[], request: Promise<Item[]>) => {
    setChain(next);
    setLoading(true);
    setLoadError(null);
    request.then(setFolders).catch((error_: unknown) => setLoadError(errorMessage(error_))).finally(() => setLoading(false));
  };
  const drill = (folder: Crumb) => show([...chain, folder], subfolders(folder.id));
  const jump = (index: number) => {
    const next = chain.slice(0, index + 1);
    const target = next.at(-1);
    show(next, target ? subfolders(target.id) : Promise.resolve(roots));
  };

  const createNewFolder = async (name: string) => {
    if (!current) return;
    setNewBusy(true);
    setNewError(null);
    try {
      const { data } = await createFolder(name, current.id);
      setNewOpen(false);
      drill({ id: data.id, name: data.name });
    } catch (error_) {
      setNewError(errorMessage(error_));
    } finally {
      setNewBusy(false);
    }
  };

  const listing = chain.length ? folders : roots;

  return (
    <>
      <Modal
        isOpen={isOpen}
        onClose={onClose}
        title={t('saveToDrive.title')}
        description={t('saveToDrive.hint', { name: itemName })}
        testId="save-to-drive-dialog"
        width={560}
        footer={
          <>
            <Button type="button" variant="secondary" label={t('common.cancel')} onClick={onClose} isDisabled={busy} />
            <Button
              type="button"
              variant="primary"
              label={busy ? t('saveToDrive.saving') : t('saveToDrive.saveHere')}
              isDisabled={!current || loading}
              isLoading={busy}
              onClick={() => current && onSave(current.id, current.name)}
              data-testid="save-to-drive-confirm"
            />
          </>
        }
      >
        <nav className="picker__crumbs" aria-label={t('saveToDrive.location')}>
          <button type="button" className="picker__crumb pressable" onClick={() => jump(-1)}>
            <FolderOpen size={14} />
            {t('saveToDrive.allLocations')}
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
        {loadError || error ? <Text className="share__error">{loadError ?? error}</Text> : null}
        {chain.length ? (
          <button type="button" className="picker__up pressable" onClick={() => jump(chain.length - 2)}>
            <ArrowLeft size={14} />
            {t('saveToDrive.upOneLevel')}
          </button>
        ) : null}
        <ul className="picker__list">
          {loading ? (
            <li className="picker__hint">{t('common.loading')}</li>
          ) : (
            <>
              {listing.map((entry) => (
                <li key={entry.id}>
                  <button type="button" className="picker__row pressable" onClick={() => drill({ id: entry.id, name: entry.name })} data-testid="save-to-drive-folder-row">
                    <span className="picker__icon">{chain.length ? <Folder size={17} /> : <HardDrive size={17} />}</span>
                    <span className="picker__name">{entry.name}</span>
                    <ChevronRight size={14} className="picker__chevron" />
                  </button>
                </li>
              ))}
              {current ? (
                <li>
                  <button type="button" className="picker__row pressable" onClick={() => setNewOpen(true)} disabled={busy} data-testid="save-to-drive-new-folder">
                    <span className="picker__icon">
                      <FolderPlus size={17} />
                    </span>
                    <span className="picker__name">{t('saveToDrive.newFolder')}</span>
                  </button>
                </li>
              ) : null}
            </>
          )}
          {!loading && listing.length === 0 ? (
            <li className="picker__hint">{t(current ? 'saveToDrive.noFolders' : 'common.empty')}</li>
          ) : null}
        </ul>
      </Modal>
      <PromptDialog
        isOpen={newOpen}
        title={t('saveToDrive.newFolder')}
        label={t('files.newFolderName')}
        submitLabel={t('common.save')}
        busy={newBusy}
        error={newError}
        onSubmit={createNewFolder}
        onClose={() => setNewOpen(false)}
        testId="save-to-drive-new-dialog"
        inputTestId="save-to-drive-new-input"
      />
    </>
  );
}
