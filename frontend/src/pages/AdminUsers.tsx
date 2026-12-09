import { ArrowLeftRight, Pencil } from 'lucide-react';
import { useCallback, useEffect, useRef, useState } from 'react';
import { Avatar } from '@astryxdesign/core/Avatar';
import { Badge } from '@astryxdesign/core/Badge';
import { Button } from '@astryxdesign/core/Button';
import { Text } from '@astryxdesign/core/Text';
import { uuid } from '../api/client';
import {
  executeHandoff,
  listAdminUsers,
  previewHandoff,
  promoteToInternal,
  setAdminUserActive,
  setAdminUserQuota,
  setAdminUserRole
} from '../api/team';
import type { AdminUser, HandoffInput, HandoffPreview } from '../api/types';
import { Modal } from '../components/Modal';
import { useT } from '../i18n';
import { formatBytes } from '../lib/ui';
import './admin.css';

/** Users & accounts with the asset handoff (offboarding) flow. */
export function AdminUsers({ onError }: { onError: (message: string) => void }) {
  const t = useT();
  const [users, setUsers] = useState<AdminUser[]>([]);
  const [loading, setLoading] = useState(true);
  const [editTarget, setEditTarget] = useState<AdminUser | null>(null);
  const [handoffTarget, setHandoffTarget] = useState<AdminUser | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      setUsers((await listAdminUsers({ limit: 200 })).data.items);
    } catch (error_) {
      onError(error_ instanceof Error ? error_.message : String(error_));
    } finally {
      setLoading(false);
    }
  }, [onError]);

  useEffect(() => {
    void load();
  }, [load]);

  const refresh = async () => {
    await load();
    if (editTarget) setEditTarget((await listAdminUsers({ limit: 200 }).catch(() => ({ data: { items: [] } }))).data.items.find((user) => user.id === editTarget.id) ?? null);
    if (handoffTarget) setHandoffTarget((await listAdminUsers({ limit: 200 }).catch(() => ({ data: { items: [] } }))).data.items.find((user) => user.id === handoffTarget.id) ?? null);
  };

  return (
    <div className="admin-table" data-testid="admin-users">
      {loading ? <Text color="secondary">{t('common.loading')}</Text> : null}
      {!loading && users.length === 0 ? <Text color="secondary">{t('common.empty')}</Text> : null}
      <ul className="admin-table__list">
        {users.map((user) => (
          <li key={user.id} className="admin-table__row" data-testid="admin-user-row">
            <Avatar name={user.username ?? user.email} size={32} shape="circle" />
            <span className="admin-table__body">
              <span className="admin-table__title">
                {user.username ?? user.email}
                <Badge variant={user.role === 'owner' ? 'warning' : user.role === 'admin' ? 'info' : 'neutral'} label={user.role} />
                {user.is_external ? <Badge variant="purple" label={t('admin.external')} /> : null}
                {user.active === false ? <Badge variant="error" label={t('admin.inactive')} /> : null}
                {user.is_online ? <Badge variant="success" label={t('profile.online')} /> : null}
              </span>
              <span className="admin-table__meta">
                {user.email} · {formatBytes(user.used_bytes ?? 0)} / {user.quota_bytes ? formatBytes(user.quota_bytes) : t('storage.unlimited')}
              </span>
            </span>
            <Button type="button" variant="ghost" size="sm" label={t('admin.editUser')} icon={<Pencil size={14} />} onClick={() => setEditTarget(user)} data-testid="admin-user-edit-btn" />
            <Button type="button" variant="secondary" size="sm" label={t('admin.handoff')} icon={<ArrowLeftRight size={14} />} onClick={() => setHandoffTarget(user)} data-testid="admin-user-handoff-btn" />
          </li>
        ))}
      </ul>
      <UserActionsModal user={editTarget} onClose={() => setEditTarget(null)} onSaved={() => void refresh()} />
      <HandoffModal user={handoffTarget} users={users} onClose={() => setHandoffTarget(null)} onDone={() => void refresh()} />
    </div>
  );
}

const ROLES = ['user', 'admin', 'owner'];

function UserActionsModal({ user, onClose, onSaved }: { user: AdminUser | null; onClose: () => void; onSaved: () => void }) {
  const t = useT();
  const [role, setRole] = useState('user');
  const [active, setActive] = useState(true);
  const [quotaGb, setQuotaGb] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    if (!user) return;
    setRole(user.role);
    setActive(user.active !== false);
    setQuotaGb(user.quota_bytes ? String(Math.round(user.quota_bytes / 1024 ** 3)) : '');
    setError(null);
  }, [user]);
  const run = async (action: () => Promise<unknown>) => {
    setBusy(true);
    setError(null);
    try {
      await action();
      onSaved();
    } catch (error_) {
      setError(error_ instanceof Error ? error_.message : String(error_));
    } finally {
      setBusy(false);
    }
  };
  const save = () =>
    run(async () => {
      if (!user) return;
      if (role !== user.role) await setAdminUserRole(user.id, role);
      if (active !== (user.active !== false)) await setAdminUserActive(user.id, active);
      const bytes = quotaGb ? Number(quotaGb) * 1024 ** 3 : null;
      if ((bytes ?? null) !== (user.quota_bytes ?? null)) await setAdminUserQuota(user.id, bytes);
      onClose();
    });
  return (
    <Modal isOpen={user !== null} onClose={onClose} title={t('admin.editUser')} description={user?.email} testId="admin-user-dialog" width={460} footer={
      <>
        <Button type="button" variant="secondary" label={t('common.cancel')} onClick={onClose} />
        <Button type="button" variant="primary" label={t('common.save')} isLoading={busy} onClick={() => void save()} data-testid="admin-user-save-btn" />
      </>
    }>
      {error ? <Text className="share__error">{error}</Text> : null}
      <div className="form-stack">
        <label className="share__field">
          <span className="share__label">{t('admin.role')}</span>
          <select className="share__select" value={role} onChange={(event) => setRole(event.target.value)} data-testid="admin-user-role">
            {ROLES.map((value) => (
              <option key={value} value={value}>
                {value}
              </option>
            ))}
          </select>
        </label>
        <label className="share__toggle">
          <input type="checkbox" checked={active} onChange={(event) => setActive(event.target.checked)} data-testid="admin-user-active" />
          <span>{t('admin.accountActive')}</span>
        </label>
        <label className="share__field">
          <span className="share__label">{t('admin.quotaGb')}</span>
          <input className="share__input" type="number" min="0" value={quotaGb} placeholder={t('storage.unlimited')} onChange={(event) => setQuotaGb(event.target.value)} data-testid="admin-user-quota" />
        </label>
        {user?.is_external ? (
          <Button type="button" variant="secondary" label={t('admin.promoteInternal')} isLoading={busy} onClick={() => void run(() => promoteToInternal(user.id))} />
        ) : null}
      </div>
    </Modal>
  );
}

/** Preview first, then an idempotent execute: one key per open, reused on retry. */
function HandoffModal({ user, users, onClose, onDone }: { user: AdminUser | null; users: AdminUser[]; onClose: () => void; onDone: () => void }) {
  const t = useT();
  const key = useRef(uuid());
  const [target, setTarget] = useState('');
  const [transferDrives, setTransferDrives] = useState(true);
  const [batchSize, setBatchSize] = useState('100');
  const [preview, setPreview] = useState<HandoffPreview | null>(null);
  const [result, setResult] = useState<HandoffPreview | null>(null);
  const [busy, setBusy] = useState<'preview' | 'execute' | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!user) return;
    key.current = uuid();
    setTarget('');
    setTransferDrives(true);
    setBatchSize('100');
    setPreview(null);
    setResult(null);
    setError(null);
  }, [user]);

  const input = (): HandoffInput => ({
    target_user_id: target || undefined,
    transfer_sole_owner_drives: transferDrives,
    batch_size: Number.parseInt(batchSize, 10) || undefined
  });

  const candidates = users.filter((candidate) => candidate.id !== user?.id && !candidate.is_external && candidate.active !== false);

  const runPreview = async () => {
    if (!user) return;
    setBusy('preview');
    setError(null);
    setResult(null);
    try {
      setPreview((await previewHandoff(user.id, input())).data);
    } catch (error_) {
      setError(error_ instanceof Error ? error_.message : String(error_));
    } finally {
      setBusy(null);
    }
  };

  const execute = async () => {
    if (!user) return;
    setBusy('execute');
    setError(null);
    try {
      setResult((await executeHandoff(user.id, { ...input(), idempotency_key: key.current }, key.current)).data);
      onDone();
    } catch (error_) {
      setError(error_ instanceof Error ? error_.message : String(error_));
    } finally {
      setBusy(null);
    }
  };

  return (
    <Modal isOpen={user !== null} onClose={onClose} title={t('admin.handoffTitle', { name: user?.username ?? user?.email ?? '' })} description={t('admin.handoffHint')} testId="admin-handoff-dialog" width={560} footer={
      <>
        <Button type="button" variant="secondary" label={t('common.cancel')} onClick={onClose} />
        <Button type="button" variant="secondary" label={t('admin.preview')} isLoading={busy === 'preview'} isDisabled={!target || busy !== null} onClick={() => void runPreview()} data-testid="admin-handoff-preview-btn" />
        <Button type="button" variant="primary" label={t('admin.execute')} isLoading={busy === 'execute'} isDisabled={!preview || busy !== null} onClick={() => void execute()} data-testid="admin-handoff-execute-btn" />
      </>
    }>
      {error ? <Text className="share__error">{error}</Text> : null}
      <div className="form-stack">
        <label className="share__field">
          <span className="share__label">{t('admin.handoffTarget')}</span>
          <select className="share__select" value={target} onChange={(event) => { setTarget(event.target.value); setPreview(null); }} data-testid="admin-handoff-target">
            <option value="">{t('admin.pickUser')}</option>
            {candidates.map((candidate) => (
              <option key={candidate.id} value={candidate.id}>
                {candidate.username ?? candidate.email}
              </option>
            ))}
          </select>
        </label>
        <label className="share__toggle">
          <input type="checkbox" checked={transferDrives} onChange={(event) => setTransferDrives(event.target.checked)} data-testid="admin-handoff-transfer-drives" />
          <span>{t('admin.transferSoleOwnerDrives')}</span>
        </label>
        <label className="share__field">
          <span className="share__label">{t('admin.batchSize')}</span>
          <input className="share__input" type="number" min="1" value={batchSize} onChange={(event) => setBatchSize(event.target.value)} data-testid="admin-handoff-batch-size" />
        </label>
      </div>
      {preview ? <Summary title={t('admin.previewResult')} data={preview} testId="admin-handoff-preview" /> : null}
      {result ? <Summary title={t('admin.executeResult')} data={result} testId="admin-handoff-result" /> : null}
    </Modal>
  );
}

function Summary({ title, data, testId }: { title: string; data: Record<string, unknown>; testId: string }) {
  return (
    <div className="summary" data-testid={testId}>
      <Text weight="medium">{title}</Text>
      <dl className="overview__list">
        {Object.entries(data).map(([key, value]) => (
          <div key={key} className="overview__pair">
            <dt>{key}</dt>
            <dd>{typeof value === 'object' && value !== null ? JSON.stringify(value) : String(value)}</dd>
          </div>
        ))}
      </dl>
    </div>
  );
}
