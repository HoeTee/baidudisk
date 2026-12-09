import { Settings2, AlertTriangle } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { Badge } from '@astryxdesign/core/Badge';
import { Button } from '@astryxdesign/core/Button';
import { Text } from '@astryxdesign/core/Text';
import { getDrivePolicyDefaults, getDrivePolicyDrift, listAllDrives, putDrivePolicyDefaults, updateDrivePolicies } from '../api/drives';
import type { Drive, PolicyBag, PolicyDrift } from '../api/types';
import { Modal } from '../components/Modal';
import { useT } from '../i18n';
import { formatBytes } from '../lib/ui';
import './admin.css';

type Knob = boolean | number | string | null;

/** Every drive with its policy bag, the per-kind defaults (dry-run first) and the drift report. */
export function AdminDrives({ onError }: { onError: (message: string) => void }) {
  const t = useT();
  const [drives, setDrives] = useState<Drive[]>([]);
  const [loading, setLoading] = useState(true);
  const [policyTarget, setPolicyTarget] = useState<Drive | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      setDrives((await listAllDrives()).data);
    } catch (error_) {
      onError(error_ instanceof Error ? error_.message : String(error_));
    } finally {
      setLoading(false);
    }
  }, [onError]);

  useEffect(() => {
    void load();
  }, [load]);

  return (
    <div className="admin-drives" data-testid="admin-drives">
      <section>
        <Text weight="medium" className="share-section__title">
          {t('admin.allDrives', { count: drives.length })}
        </Text>
        {loading ? <Text color="secondary">{t('common.loading')}</Text> : null}
        <ul className="admin-table__list">
          {drives.map((drive) => (
            <li key={drive.id} className="admin-table__row" data-testid="admin-drive-row">
              <span className="admin-table__body">
                <span className="admin-table__title">
                  {drive.name}
                  <Badge variant={drive.kind === 'shared' ? 'info' : 'neutral'} label={drive.kind} />
                  <Badge variant="neutral" label={drive.caller_role} />
                </span>
                <span className="admin-table__meta">
                  {formatBytes(drive.used_bytes)} / {drive.quota_bytes ? formatBytes(drive.quota_bytes) : t('storage.unlimited')} · {Object.keys(drive.policies ?? {}).length} {t('admin.policyKnobs')}
                </span>
              </span>
              <Button type="button" variant="secondary" size="sm" label={t('admin.policies')} icon={<Settings2 size={14} />} onClick={() => setPolicyTarget(drive)} data-testid="admin-drive-policy-btn" />
            </li>
          ))}
        </ul>
      </section>
      <section className="admin-drives__defaults">
        <Text weight="medium" className="share-section__title">
          {t('admin.policyDefaults')}
        </Text>
        <PolicyDefaultsPanel kind="personal" onError={onError} />
        <PolicyDefaultsPanel kind="shared" onError={onError} />
      </section>
      <DriftPanel onError={onError} />
      <DrivePoliciesModal drive={policyTarget} onClose={() => setPolicyTarget(null)} onSaved={() => void load()} />
    </div>
  );
}

function PolicyEditor({ value, knobs, onChange, testPrefix }: { value: PolicyBag; knobs: Record<string, Knob>; onChange: (key: string, value: Knob) => void; testPrefix: string }) {
  const t = useT();
  const keys = Array.from(new Set([...Object.keys(knobs), ...Object.keys(value)])).sort();
  if (!keys.length) return <Text color="secondary">{t('admin.noPolicies')}</Text>;
  return (
    <div className="policy">
      {keys.map((key) => {
        const sample = knobs[key];
        const current = value[key];
        if (typeof sample === 'boolean' || typeof current === 'boolean' || current === undefined) {
          return (
            <label key={key} className="policy__row" title={t('admin.policyInheritHint')}>
              <input type="checkbox" checked={current === true} onChange={(event) => onChange(key, event.target.checked ? true : null)} data-testid={`${testPrefix}-${key}`} />
              <span className="policy__key">{key}</span>
              <span className="policy__hint">{current === undefined || current === null ? t('admin.inherit') : String(current)}</span>
            </label>
          );
        }
        if (typeof sample === 'number' || typeof current === 'number') {
          return (
            <label key={key} className="policy__row">
              <span className="policy__key">{key}</span>
              <input className="share__input" type="number" value={current === undefined || current === null ? '' : String(current)} placeholder={t('admin.inherit')} onChange={(event) => onChange(key, event.target.value === '' ? null : Number(event.target.value))} data-testid={`${testPrefix}-${key}`} />
            </label>
          );
        }
        return (
          <label key={key} className="policy__row">
            <span className="policy__key">{key}</span>
            <input className="share__input" value={current === undefined || current === null ? '' : String(current)} placeholder={t('admin.inherit')} onChange={(event) => onChange(key, event.target.value === '' ? null : event.target.value)} data-testid={`${testPrefix}-${key}`} />
          </label>
        );
      })}
    </div>
  );
}

function DrivePoliciesModal({ drive, onClose, onSaved }: { drive: Drive | null; onClose: () => void; onSaved: () => void }) {
  const t = useT();
  const [defaults, setDefaults] = useState<Record<string, Knob>>({});
  const [value, setValue] = useState<PolicyBag>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    if (!drive) return;
    setValue({ ...(drive.policies ?? {}) });
    setError(null);
    getDrivePolicyDefaults(drive.kind)
      .then(({ data }) => setDefaults(data))
      .catch(() => setDefaults({}));
  }, [drive]);
  const save = async () => {
    if (!drive) return;
    setBusy(true);
    setError(null);
    try {
      await updateDrivePolicies(drive.id, value);
      onSaved();
      onClose();
    } catch (error_) {
      setError(error_ instanceof Error ? error_.message : String(error_));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal isOpen={drive !== null} onClose={onClose} title={t('admin.policiesTitle', { name: drive?.name ?? '' })} description={t('admin.policiesHint')} testId="admin-drive-policy-dialog" width={560} footer={
      <>
        <Button type="button" variant="ghost" label={t('admin.resetToDefaults')} onClick={() => setValue({})} isDisabled={busy} />
        <Button type="button" variant="secondary" label={t('common.cancel')} onClick={onClose} isDisabled={busy} />
        <Button type="button" variant="primary" label={t('common.save')} isLoading={busy} onClick={() => void save()} data-testid="admin-drive-policy-save" />
      </>
    }>
      {error ? <Text className="share__error">{error}</Text> : null}
      <PolicyEditor value={value} knobs={defaults} onChange={(key, next) => setValue((current) => ({ ...current, [key]: next }))} testPrefix="drive-policy" />
    </Modal>
  );
}

function PolicyDefaultsPanel({ kind, onError }: { kind: 'personal' | 'shared'; onError: (message: string) => void }) {
  const t = useT();
  const [value, setValue] = useState<PolicyBag>({});
  const [preview, setPreview] = useState<PolicyBag | null>(null);
  const [busy, setBusy] = useState<'preview' | 'save' | null>(null);
  useEffect(() => {
    getDrivePolicyDefaults(kind)
      .then(({ data }) => setValue(data))
      .catch((error_: unknown) => onError(error_ instanceof Error ? error_.message : String(error_)));
  }, [kind, onError]);
  const run = async (mode: 'preview' | 'save') => {
    setBusy(mode);
    try {
      const { data } = await putDrivePolicyDefaults(kind, value, mode === 'preview');
      if (mode === 'preview') setPreview(data);
      else setPreview(null);
    } catch (error_) {
      onError(error_ instanceof Error ? error_.message : String(error_));
    } finally {
      setBusy(null);
    }
  };
  return (
    <div className="defaults" data-testid={`admin-policy-defaults-${kind}`}>
      <div className="defaults__head">
        <Text weight="medium">{kind === 'shared' ? t('admin.sharedDrives') : t('admin.personalDrives')}</Text>
        <span className="defaults__tools">
          <Button type="button" variant="secondary" size="sm" label={t('admin.dryRun')} isLoading={busy === 'preview'} isDisabled={busy !== null} onClick={() => void run('preview')} data-testid={`admin-defaults-dry-run-${kind}`} />
          <Button type="button" variant="primary" size="sm" label={t('common.save')} isLoading={busy === 'save'} isDisabled={busy !== null || preview !== null} onClick={() => void run('save')} data-testid={`admin-defaults-save-${kind}`} />
        </span>
      </div>
      <PolicyEditor value={value} knobs={value} onChange={(key, next) => { setValue((current) => ({ ...current, [key]: next })); setPreview(null); }} testPrefix={`defaults-${kind}`} />
      {preview ? (
        <div className="defaults__preview" data-testid={`admin-defaults-preview-${kind}`}>
          <Text size="sm" color="secondary">
            {t('admin.dryRunResult')}
          </Text>
          <pre className="viewer__text">{JSON.stringify(preview, null, 2)}</pre>
        </div>
      ) : null}
    </div>
  );
}

function DriftPanel({ onError }: { onError: (message: string) => void }) {
  const t = useT();
  const [items, setItems] = useState<PolicyDrift[]>([]);
  const load = useCallback(() => {
    getDrivePolicyDrift()
      .then(({ data }) => setItems(Array.isArray(data) ? data : []))
      .catch((error_: unknown) => onError(error_ instanceof Error ? error_.message : String(error_)));
  }, [onError]);
  useEffect(() => {
    void load();
  }, [load]);
  return (
    <section className="admin-drives__drift" data-testid="admin-policy-drift">
      <div className="defaults__head">
        <Text weight="medium">{t('admin.policyDrift', { count: items.length })}</Text>
        <Button type="button" variant="ghost" size="sm" label={t('common.refresh')} onClick={() => void load()} />
      </div>
      {items.length === 0 ? (
        <Text color="secondary">{t('admin.noDrift')}</Text>
      ) : (
        <ul className="ops__list">
          {items.map((item) => (
            <li key={item.id} className="ops__row" data-testid="drift-row">
              <AlertTriangle size={14} className="ops__warn" />
              <span className="ops__actor">{item.name}</span>
              <span className="ops__action">{item.drift.join(', ')}</span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
