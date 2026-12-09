import { Card } from '@astryxdesign/core/Card';
import { Heading } from '@astryxdesign/core/Heading';
import { Text } from '@astryxdesign/core/Text';
import type { ReactNode } from 'react';
import { useT } from '../i18n';
import './pages.css';

export function PlaceholderPage({ title, hint, icon }: { title: string; hint?: string; icon?: ReactNode }) {
  return (
    <div className="page">
      <header className="page__header">
        <Heading level={2} className="page__title">
          {title}
        </Heading>
      </header>
      <div className="page__body">
        <Card variant="muted" className="placeholder">
          {icon ? <div className="placeholder__icon">{icon}</div> : null}
          <Text className="placeholder__text">{hint ?? title}</Text>
        </Card>
      </div>
    </div>
  );
}

/** Shown while GET /api/config is in flight. */
export function BootPage() {
  const t = useT();
  return (
    <div className="boot" role="status" aria-live="polite">
      <span className="boot__spinner" aria-hidden="true" />
      <Text>{t('boot.loading')}</Text>
    </div>
  );
}
