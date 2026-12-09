import { useState } from 'react';
import { Button } from '@astryxdesign/core/Button';
import { useT } from '../i18n';
import './pages.css';

export function UnreachablePage({ message }: { message?: string | null }) {
  const t = useT();
  const [retrying, setRetrying] = useState(false);
  return (
    <div className="boot boot--error">
      <div className="boot__card glass glass--strong">
        <h2 className="boot__title">{t('boot.unreachable')}</h2>
        <p className="boot__hint">{t('boot.unreachableHint')}</p>
        {message ? <p className="boot__message">{message}</p> : null}
        <Button
          variant="primary"
          label={t('common.retry')}
          isLoading={retrying}
          onClick={() => {
            setRetrying(true);
            window.location.reload();
          }}
        />
      </div>
    </div>
  );
}
