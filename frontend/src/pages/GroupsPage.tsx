import { Pencil, Trash2, UserPlus, X } from 'lucide-react';
import { useCallback, useEffect, useState } from 'react';
import { Avatar } from '@astryxdesign/core/Avatar';
import { Badge } from '@astryxdesign/core/Badge';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Heading } from '@astryxdesign/core/Heading';
import { Text } from '@astryxdesign/core/Text';
import { ApiError, errorMessage } from '../api/client';
import { addGroupMember, createGroup, deleteGroup, listGroupMembers, listGroups, removeGroupMember, renameGroup, searchDirectory, type PickerUser } from '../api/team';
import type { Team, TeamMember } from '../api/types';
import { ConfirmDialog, PromptDialog } from '../components/Modal';
import { PageHeader } from '../components/PageHeader';
import { useT } from '../i18n';
import './pages.css';

/** The built-in virtual group: no row, cannot be renamed, deleted or edited. */
export const INTERNAL_GROUP_ID = '00000000-0000-0000-0000-000000000001';

/** `/groups` — list, create, rename, delete and membership. */
export function GroupsPage() {
  const t = useT();
  const [groups, setGroups] = useState<Team[]>([]);
  const [selected, setSelected] = useState<Team | null>(null);
  const [members, setMembers] = useState<TeamMember[]>([]);
  const [membersLoading, setMembersLoading] = useState(false);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [createOpen, setCreateOpen] = useState(false);
  const [renameTarget, setRenameTarget] = useState<Team | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<Team | null>(null);
  const [busy, setBusy] = useState(false);
  const [nameError, setNameError] = useState<string | null>(null);
  const [memberQuery, setMemberQuery] = useState('');
  const [directory, setDirectory] = useState<PickerUser[]>([]);
  const isInternal = selected?.id === INTERNAL_GROUP_ID || selected?.is_virtual === true;

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const { data } = await listGroups({ limit: 200 });
      setGroups(data.items);
    } catch (error_) {
      setError(error_ instanceof ApiError ? error_.message : errorMessage(error_));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const loadMembers = useCallback(async (group: Team) => {
    setMembersLoading(true);
    try {
      setMembers((await listGroupMembers(group.id)).data);
    } catch (error_) {
      setError(errorMessage(error_));
    } finally {
      setMembersLoading(false);
    }
  }, []);

  useEffect(() => {
    if (!selected) return;
    const current = groups.find((group) => group.id === selected.id) ?? selected;
    void loadMembers(current);
  }, [selected, groups, loadMembers]);

  useEffect(() => {
    if (!memberQuery.trim() || !selected || isInternal) {
      setDirectory([]);
      return;
    }
    const controller = new AbortController();
    const timer = setTimeout(() => {
      searchDirectory(memberQuery.trim(), { limit: 10, include_self: true }, controller.signal)
        .then(({ data }) => setDirectory(data.items))
        .catch(() => undefined);
    }, 250);
    return () => {
      controller.abort();
      clearTimeout(timer);
    };
  }, [memberQuery, selected, isInternal]);

  const guard = async (action: () => Promise<void>, success?: string) => {
    setBusy(true);
    setError(null);
    try {
      await action();
      if (success) setNotice(success);
    } catch (error_) {
      setError(errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const create = async (name: string) => {
    setNameError(null);
    setBusy(true);
    try {
      const { data } = await createGroup({ name });
      setCreateOpen(false);
      setNotice(t('groups.created', { name }));
      await load();
      setSelected(data);
    } catch (error_) {
      setNameError(errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const rename = async (name: string) => {
    if (!renameTarget) return;
    setNameError(null);
    setBusy(true);
    try {
      await renameGroup(renameTarget.id, { name });
      setRenameTarget(null);
      setNotice(t('groups.renamed', { name }));
      await load();
    } catch (error_) {
      setNameError(errorMessage(error_));
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    if (!deleteTarget) return;
    setBusy(true);
    try {
      await deleteGroup(deleteTarget.id);
      setSelected(null);
      setMembers([]);
      setDeleteTarget(null);
      setNotice(t('groups.deleted', { name: deleteTarget.name }));
      await load();
    } catch (error_) {
      setError(errorMessage(error_));
      setDeleteTarget(null);
    } finally {
      setBusy(false);
    }
  };

  const addMember = async (user: PickerUser) => {
    if (!selected) return;
    await guard(async () => {
      await addGroupMember(selected.id, { user_id: user.id });
      setMemberQuery('');
      setDirectory([]);
      await loadMembers(selected);
    }, t('groups.memberAdded', { name: user.username ?? user.email }));
  };

  const removeMember = async (member: TeamMember) => {
    if (!selected || !member.id) return;
    await guard(async () => {
      await removeGroupMember(selected.id, { type: member.type, id: member.id });
      await loadMembers(selected);
    }, t('groups.memberRemoved'));
  };

  return (
    <div className="page">
      <PageHeader
        title={t('nav.groups')}
        description={t('groups.hint')}
        actions={
          <Button type="button" variant="primary" label={t('groups.create')} icon={<UserPlus size={15} />} onClick={() => setCreateOpen(true)} data-testid="group-create-btn" />
        }
      />
      <div className="page__body">
        {notice ? <Banner status="success" title={notice} isDismissable onDismiss={() => setNotice(null)} className="files__banner" /> : null}
        {error ? <Banner status="error" title={error} isDismissable onDismiss={() => setError(null)} className="files__banner" /> : null}
        <div className="groups">
          <ul className="groups__list" data-testid="groups-list">
            {loading ? (
              <li className="groups__hint">{t('common.loading')}</li>
            ) : (
              groups.map((group) => (
                <li key={group.id}>
                  <button
                    type="button"
                    className={`groups__row pressable${selected?.id === group.id ? ' groups__row--active' : ''}`}
                    onClick={() => setSelected(group)}
                    data-testid="group-row"
                  >
                    <span className="groups__name">{group.name}</span>
                    <span className="groups__meta">
                      {group.is_virtual || group.id === INTERNAL_GROUP_ID ? t('groups.internal') : t('groups.memberCount', { count: group.member_count ?? 0 })}
                    </span>
                  </button>
                </li>
              ))
            )}
          </ul>
          <section className="groups__detail" data-testid="group-detail">
            {!selected ? (
              <Text color="secondary" className="groups__hint">
                {t('groups.selectHint')}
              </Text>
            ) : (
              <>
                <header className="groups__head">
                  <div className="groups__heading">
                    <Heading level={3} className="groups__title">
                      {selected.name}
                      {isInternal ? <Badge variant="info" label={t('groups.internalBadge')} /> : null}
                    </Heading>
                    {selected.description ? (
                      <Text size="sm" color="secondary">
                        {selected.description}
                      </Text>
                    ) : null}
                  </div>
                  {isInternal ? null : (
                    <div className="groups__tools">
                      <Button type="button" variant="ghost" size="sm" label={t('common.rename')} icon={<Pencil size={14} />} onClick={() => setRenameTarget(selected)} />
                      <Button type="button" variant="ghost" size="sm" label={t('common.delete')} icon={<Trash2 size={14} />} onClick={() => setDeleteTarget(selected)} data-testid="group-delete-btn" />
                    </div>
                  )}
                </header>
                {isInternal ? (
                  <Text size="sm" color="secondary" className="groups__hint">
                    {t('groups.internalHint')}
                  </Text>
                ) : (
                  <div className="groups__add">
                    <input
                      value={memberQuery}
                      onChange={(event) => setMemberQuery(event.target.value)}
                      placeholder={t('groups.searchMember')}
                      aria-label={t('groups.searchMember')}
                      data-testid="group-member-search"
                    />
                    {directory.length ? (
                      <ul className="groups__directory glass glass--strong">
                        {directory.map((user) => (
                          <li key={user.id}>
                            <button type="button" className="groups__candidate pressable" onClick={() => void addMember(user)} disabled={busy} data-testid="group-candidate">
                              <Avatar name={user.username ?? user.email} size={24} shape="circle" />
                              <span className="groups__candidate-name">{user.username ?? user.email}</span>
                              <span className="groups__candidate-mail">{user.email}</span>
                            </button>
                          </li>
                        ))}
                      </ul>
                    ) : null}
                  </div>
                )}
                <ul className="members">
                  {membersLoading ? (
                    <li className="groups__hint">{t('common.loading')}</li>
                  ) : members.length === 0 ? (
                    <li className="groups__hint">{t('groups.noMembers')}</li>
                  ) : (
                    members.map((member) => (
                      <li key={`${member.type}-${member.id}`} className="members__row" data-testid="group-member-row">
                        <Avatar name={member.name ?? member.email ?? member.id} size={32} shape="circle" />
                        <span className="members__body">
                          <span className="members__name">{member.name ?? member.email ?? member.id}</span>
                          <span className="members__meta">
                            {member.email ? `${member.email} · ` : ''}
                            {member.type === 'group' ? t('sharing.group') : t('sharing.user')}
                            {member.role ? ` · ${member.role}` : ''}
                          </span>
                        </span>
                        {isInternal ? null : (
                          <button type="button" className="members__remove pressable" onClick={() => void removeMember(member)} aria-label={t('groups.removeMember')} title={t('groups.removeMember')} disabled={busy} data-testid="group-member-remove-btn">
                            <X size={15} />
                          </button>
                        )}
                      </li>
                    ))
                  )}
                </ul>
              </>
            )}
          </section>
        </div>
      </div>
      <PromptDialog isOpen={createOpen} title={t('groups.create')} label={t('groups.nameLabel')} submitLabel={t('common.save')} busy={busy} error={nameError} onSubmit={create} onClose={() => setCreateOpen(false)} testId="group-create-dialog" inputTestId="group-name-input" />
      <PromptDialog isOpen={renameTarget !== null} title={t('common.rename')} label={t('groups.nameLabel')} initialValue={renameTarget?.name ?? ''} submitLabel={t('common.save')} busy={busy} error={nameError} onSubmit={rename} onClose={() => setRenameTarget(null)} testId="group-rename-dialog" inputTestId="group-rename-input" />
      <ConfirmDialog isOpen={deleteTarget !== null} title={t('groups.deleteTitle', { name: deleteTarget?.name ?? '' })} message={t('groups.deleteHint')} confirmLabel={t('common.delete')} busy={busy} onConfirm={remove} onClose={() => setDeleteTarget(null)} testId="group-delete-dialog" />
    </div>
  );
}
