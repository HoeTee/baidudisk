import { X } from 'lucide-react';
import { AnimatePresence, motion } from 'motion/react';
import { useEffect, useId, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { Button } from '@astryxdesign/core/Button';
import { Heading } from '@astryxdesign/core/Heading';
import { Text } from '@astryxdesign/core/Text';
import { TextInput } from '@astryxdesign/core/TextInput';
import { useT } from '../i18n';
import { crossfade, spring } from '../lib/ui';

interface ModalProps {
  isOpen: boolean;
  onClose: () => void;
  title: string;
  description?: string;
  children: ReactNode;
  footer?: ReactNode;
  width?: number;
  testId?: string;
  className?: string;
}

/** Apple-glass modal: a dimmed backdrop, a spring-scaled surface, Escape and outside-pointer dismissal. */
export function Modal({ isOpen, onClose, title, description, children, footer, width = 460, testId, className }: ModalProps) {
  const t = useT();
  const titleId = useId();
  const panelRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!isOpen) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose();
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [isOpen, onClose]);

  return (
    <AnimatePresence>
      {isOpen ? (
        <motion.div
          className="modal"
          initial={{ opacity: 0 }}
          animate={{ opacity: 1 }}
          exit={{ opacity: 0 }}
          transition={crossfade}
          onPointerDown={(event) => {
            if (event.target === event.currentTarget) onClose();
          }}
        >
          <motion.div
            ref={panelRef}
            role="dialog"
            aria-modal="true"
            aria-labelledby={titleId}
            className={`modal__panel glass glass--strong${className ? ` ${className}` : ''}`}
            style={{ width }}
            data-testid={testId}
            initial={{ opacity: 0, y: 18, scale: 0.97 }}
            animate={{ opacity: 1, y: 0, scale: 1 }}
            exit={{ opacity: 0, y: 10, scale: 0.98 }}
            transition={spring}
          >
            <header className="modal__header">
              <div className="modal__heading">
                <Heading level={2} id={titleId} className="modal__title">
                  {title}
                </Heading>
                {description ? (
                  <Text size="sm" color="secondary" className="modal__description">
                    {description}
                  </Text>
                ) : null}
              </div>
              <button type="button" className="modal__close pressable" onClick={onClose} aria-label={t('common.close')}>
                <X size={16} strokeWidth={2.4} />
              </button>
            </header>
            <div className="modal__body">{children}</div>
            {footer ? <footer className="modal__footer">{footer}</footer> : null}
          </motion.div>
        </motion.div>
      ) : null}
    </AnimatePresence>
  );
}

interface ConfirmDialogProps {
  isOpen: boolean;
  title: string;
  message: string;
  confirmLabel: string;
  cancelLabel?: string;
  danger?: boolean;
  busy?: boolean;
  onConfirm: () => void | Promise<void>;
  onClose: () => void;
  testId?: string;
}

/** Destructive-or-not confirmation built on AlertDialog semantics: explicit action, Escape cancels. */
export function ConfirmDialog({ isOpen, title, message, confirmLabel, cancelLabel, danger = true, busy = false, onConfirm, onClose, testId }: ConfirmDialogProps) {
  const t = useT();
  return (
    <Modal
      isOpen={isOpen}
      onClose={onClose}
      title={title}
      width={400}
      testId={testId}
      footer={
        <>
          <Button type="button" variant="secondary" label={cancelLabel ?? t('common.cancel')} onClick={onClose} isDisabled={busy} />
          <Button
            type="button"
            variant={danger ? 'destructive' : 'primary'}
            label={confirmLabel}
            isLoading={busy}
            onClick={() => {
              void onConfirm();
            }}
          />
        </>
      }
    >
      <Text>{message}</Text>
    </Modal>
  );
}

interface PromptDialogProps {
  isOpen: boolean;
  title: string;
  label: string;
  initialValue?: string;
  submitLabel: string;
  busy?: boolean;
  error?: string | null;
  onSubmit: (value: string) => void | Promise<void>;
  onClose: () => void;
  testId?: string;
  inputTestId?: string;
}

/** Single-field name prompt (new folder, rename). Submits on Enter; trims and refuses blank names. */
export function PromptDialog({ isOpen, title, label, initialValue = '', submitLabel, busy = false, error, onSubmit, onClose, testId, inputTestId }: PromptDialogProps) {
  const t = useT();
  const [value, setValue] = useState(initialValue);
  const [touched, setTouched] = useState(false);
  useEffect(() => {
    if (isOpen) {
      setValue(initialValue);
      setTouched(false);
    }
  }, [isOpen, initialValue]);
  const blank = !value.trim();
  const invalid = touched && blank;
  const submit = () => {
    setTouched(true);
    if (blank || busy) return;
    void onSubmit(value.trim());
  };
  return (
    <Modal
      isOpen={isOpen}
      onClose={onClose}
      title={title}
      width={400}
      testId={testId}
      footer={
        <>
          <Button type="button" variant="secondary" label={t('common.cancel')} onClick={onClose} isDisabled={busy} />
          <Button type="button" variant="primary" label={submitLabel} isDisabled={blank} isLoading={busy} onClick={submit} />
        </>
      }
    >
      <form
        onSubmit={(event) => {
          event.preventDefault();
          submit();
        }}
      >
        <TextInput
          label={label}
          isLabelHidden
          value={value}
          onChange={setValue}
          placeholder={label}
          isRequired
          hasAutoFocus
          status={invalid ? { type: 'error', message: t('common.nameRequired') } : error ? { type: 'error', message: error } : undefined}
          data-testid={inputTestId}
        />
      </form>
    </Modal>
  );
}
