import { useEffect, useId, useState } from 'react';
import { Button } from '@astryxdesign/core/Button';
import { Text } from '@astryxdesign/core/Text';
import { useT } from '../i18n';
import type { ConflictChoice } from '../lib/uploadPipeline';
import { formatBytes } from '../lib/ui';
import { Modal } from './Modal';

export interface ConflictRequest {
  names: string[];
  sizes: number[];
  canReplace: boolean;
}

interface UploadConflictDialogProps {
  request: ConflictRequest | null;
  /** Always resolves — closing the dialog is a `skip`. */
  onResolve: (choice: ConflictChoice) => void;
}

/** Same-name picker upload: `skip` is the default, `keep both` auto-renames, `replace` pins the seen version. */
export function UploadConflictDialog({ request, onResolve }: UploadConflictDialogProps) {
  const t = useT();
  const name = useId();
  const [choice, setChoice] = useState<ConflictChoice>('skip');
  useEffect(() => {
    if (request) setChoice('skip');
  }, [request]);

  const radio = (value: ConflictChoice, label: string, hint: string, testId?: string) => (
    <label className={`conflict__choice${choice === value ? ' conflict__choice--active' : ''}`}>
      <input type="radio" name={name} value={value} checked={choice === value} onChange={() => setChoice(value)} data-testid={testId} />
      <span className="conflict__radio" aria-hidden="true" />
      <span className="conflict__choice-text">
        <span className="conflict__choice-label">{label}</span>
        <span className="conflict__choice-hint">{hint}</span>
      </span>
    </label>
  );

  return (
    <Modal
      isOpen={request !== null}
      onClose={() => onResolve('skip')}
      title={t('files.conflictTitle')}
      description={t('files.conflictDescription', { count: request?.names.length ?? 0 })}
      testId="upload-conflict-dialog"
      width={460}
      footer={
        <>
          <Button type="button" variant="secondary" label={t('files.conflictSkip')} onClick={() => onResolve('skip')} />
          <Button type="button" variant="primary" label={t('common.confirm')} onClick={() => onResolve(choice)} data-testid="upload-conflict-confirm" />
        </>
      }
    >
      <ul className="conflict__names">
        {(request?.names ?? []).map((item, index) => (
          <li key={item} className="conflict__name">
            <span className="conflict__name-text">{item}</span>
            <Text size="sm" color="secondary">
              {formatBytes(request?.sizes[index] ?? 0)}
            </Text>
          </li>
        ))}
      </ul>
      <div className="conflict__choices" role="radiogroup" aria-label={t('files.conflictTitle')}>
        {radio('skip', t('files.conflictSkip'), t('files.conflictSkipHint'))}
        {radio('keep_both', t('files.conflictKeepBoth'), t('files.conflictKeepBothHint'), 'upload-conflict-choice-keep-both')}
        {request?.canReplace ? radio('replace', t('files.conflictReplace'), t('files.conflictReplaceHint'), 'upload-conflict-choice-replace') : null}
      </div>
    </Modal>
  );
}
