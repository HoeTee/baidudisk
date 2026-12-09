import { Download, RefreshCw } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Card } from '@astryxdesign/core/Card';
import { Tab, TabList } from '@astryxdesign/core/TabList';
import { Text } from '@astryxdesign/core/Text';
import { useNavigate } from 'react-router-dom';
import { errorMessage } from '../api/client';
import { exportOperationsCsv, getAdminDashboard, listOperations, type OperationsFilter } from '../api/team';
import type { OperationRecord } from '../api/types';
import { useLocale, useT } from '../i18n';
import { formatBytes, formatDateTime } from '../lib/ui';
import { AdminDrives } from './AdminDrives';
import { AdminUsers } from './AdminUsers';
import './admin.css';

export type AdminSection = 'overview' | 'users' | 'drives' | 'operations';

const SECTIONS: { key: AdminSection; path: string; label: string }[] = [
  { key: 'overview', path: '/admin', label: 'admin.overview' },
  { key: 'users', path: '/admin/users', label: 'admin.users' },
  { key: 'drives', path: '/admin/drives', label: 'admin.drives' },
  { key: 'operations', path: '/admin/operations', label: 'admin.operations' }
];

/** `/admin/*` — Overview, Users, Shared Drives, Operations Audit Log. */
export function AdminPage({ section }: { section: AdminSection }) {
  const t = useT();
  const navigate = useNavigate();
  const [error, setError] = useState<string | null>(null);
  return (
    <div className="page">
      <header className="page-header">
        <div className="page-header__text">
          <h2 className="page__title">{t('nav.admin')}</h2>
          <TabList value={section} onChange={(value) => navigate(SECTIONS.find((entry) => entry.key === value)?.path ?? '/admin')} aria-label={t('nav.admin')}>
            {SECTIONS.map((entry) => (
              <Tab key={entry.key} value={entry.key} label={t(entry.label)} />
            ))}
          </TabList>
        </div>
      </header>
      <div className="page__body">
        {error ? <Banner status="error" title={error} isDismissable onDismiss={() => setError(null)} className="files__banner" /> : null}
        {section === 'overview' ? <Overview onError={setError} /> : null}
        {section === 'users' ? <AdminUsers onError={setError} /> : null}
        {section === 'drives' ? <AdminDrives onError={setError} /> : null}
        {section === 'operations' ? <Operations onError={setError} /> : null}
      </div>
    </div>
  );
}

function Overview({ onError }: { onError: (message: string) => void }) {
  const t = useT();
  const [dashboard, setDashboard] = useState<Record<string, unknown> | null>(null);
  const [loading, setLoading] = useState(true);
  const load = useCallback(async () => {
    setLoading(true);
    try {
      setDashboard((await getAdminDashboard()).data);
    } catch (error_) {
      onError(errorMessage(error_));
    } finally {
      setLoading(false);
    }
  }, [onError]);
  useEffect(() => {
    void load();
  }, [load]);
  const entries = Object.entries(dashboard ?? {});
  return (
    <div className="overview" data-testid="admin-overview">
      <div className="overview__head">
        <Text color="secondary">{loading ? t('common.loading') : t('admin.overviewHint')}</Text>
        <Button type="button" variant="ghost" size="sm" label={t('common.refresh')} icon={<RefreshCw size={14} />} onClick={() => void load()} />
      </div>
      {entries.length === 0 && !loading ? <Text color="secondary">{t('common.empty')}</Text> : null}
      <div className="overview__grid">
        {entries.map(([key, value]) => (
          <Card key={key} variant="default" padding={4} className="overview__card" data-testid="admin-overview-card">
            <Text size="sm" color="secondary" className="overview__key">
              {t(`admin.metric.${key}`, undefined, key)}
            </Text>
            {typeof value === 'number' ? (
              <span className="overview__value">{value >= 1024 ** 3 ? formatBytes(value) : value.toLocaleString()}</span>
            ) : typeof value === 'string' ? (
              <span className="overview__value overview__value--text">{value}</span>
            ) : Array.isArray(value) ? (
              <dl className="overview__list">
                {value.flatMap((entry, index) =>
                  entry && typeof entry === 'object' ? (
                    Object.entries(entry as Record<string, unknown>).map(([sub, subValue]) => (
                      <div key={`${index}-${sub}`} className="overview__pair">
                        <dt>{sub}</dt>
                        <dd>{typeof subValue === 'number' ? (subValue >= 1024 ** 3 ? formatBytes(subValue) : subValue.toLocaleString()) : String(subValue)}</dd>
                      </div>
                    ))
                  ) : (
                    <div key={index} className="overview__pair">
                      <dt>{index}</dt>
                      <dd>{String(entry)}</dd>
                    </div>
                  )
                )}
              </dl>
            ) : value && typeof value === 'object' ? (
              <dl className="overview__list">
                {Object.entries(value as Record<string, unknown>).map(([sub, subValue]) => (
                  <div key={sub} className="overview__pair">
                    <dt>{sub}</dt>
                    <dd>{typeof subValue === 'number' ? subValue.toLocaleString() : String(subValue)}</dd>
                  </div>
                ))}
              </dl>
            ) : (
              <span className="overview__value">{String(value)}</span>
            )}
          </Card>
        ))}
      </div>
    </div>
  );
}

const ACTOR_KINDS = ['', 'user', 'share', 'system'] as const;

function Operations({ onError }: { onError: (message: string) => void }) {
  const t = useT();
  const locale = useLocale();
  const [records, setRecords] = useState<OperationRecord[]>([]);
  const [cursor, setCursor] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [exporting, setExporting] = useState(false);
  const [actorKind, setActorKind] = useState('');
  const [action, setAction] = useState('');
  const [driveId, setDriveId] = useState('');

  const filter = (): OperationsFilter => ({ actor_kind: actorKind || undefined, action: action.trim() || undefined, drive_id: driveId.trim() || undefined, limit: 100 });

  const load = useCallback(
    async (nextCursor?: string) => {
      setLoading(true);
      try {
        const { data } = await listOperations({ ...filter(), cursor: nextCursor });
        setCursor(data.next_cursor);
        setRecords((current) => (nextCursor ? [...current, ...data.items] : data.items));
      } catch (error_) {
        onError(errorMessage(error_));
      } finally {
        setLoading(false);
      }
    },
    [actorKind, action, driveId, onError]
  );

  useEffect(() => {
    void load();
  }, [load]);

  const exportCsv = async () => {
    setExporting(true);
    try {
      await exportOperationsCsv(filter());
    } catch (error_) {
      onError(errorMessage(error_));
    } finally {
      setExporting(false);
    }
  };

  return (
    <div className="ops" data-testid="admin-operations">
      <form
        className="ops__filters"
        onSubmit={(event) => {
          event.preventDefault();
          void load();
        }}
      >
        <select className="share__select" value={actorKind} onChange={(event) => setActorKind(event.target.value)} aria-label={t('admin.actorKind')} data-testid="ops-actor-kind">
          {ACTOR_KINDS.map((kind) => (
            <option key={kind} value={kind}>
              {kind ? t(`admin.actor.${kind}`, undefined, kind) : t('admin.actorKind')}
            </option>
          ))}
        </select>
        <input className="share__input" value={action} onChange={(event) => setAction(event.target.value)} placeholder={t('admin.actionFilter')} aria-label={t('admin.actionFilter')} data-testid="ops-action" />
        <input className="share__input" value={driveId} onChange={(event) => setDriveId(event.target.value)} placeholder={t('admin.driveFilter')} aria-label={t('admin.driveFilter')} data-testid="ops-drive" />
        <Button type="submit" variant="secondary" size="sm" label={t('common.search')} isLoading={loading} />
        <Button type="button" variant="primary" size="sm" label={t('admin.exportCsv')} icon={<Download size={14} />} isLoading={exporting} onClick={() => void exportCsv()} data-testid="ops-export-btn" />
      </form>
      <ul className="ops__list">
        {records.length === 0 && !loading ? (
          <li className="ops__hint">{t('common.empty')}</li>
        ) : (
          records.map((record) => (
            <li key={record.event_id} className="ops__row" data-testid="ops-row">
              <span className="ops__time">{formatDateTime(record.occurred_at, locale)}</span>
              <span className="ops__actor">
                {record.actor?.kind ?? '—'} · {record.actor?.name ?? record.actor?.id.slice(0, 8) ?? '—'}
              </span>
              <span className="ops__action">{record.action}</span>
              <span className="ops__drive" title={record.target?.name ?? record.drive_id}>
                {record.target?.name ?? record.drive_id?.slice(0, 8) ?? '—'}
              </span>
            </li>
          ))
        )}
      </ul>
      {cursor ? (
        <div className="ops__more">
          <Button type="button" variant="secondary" size="sm" label={t('admin.loadMore')} isLoading={loading} onClick={() => void load(cursor)} />
        </div>
      ) : null}
    </div>
  );
}
