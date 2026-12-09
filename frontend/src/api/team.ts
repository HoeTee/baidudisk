import { apiDelete, apiGet, apiPatch, apiPost, apiPut, parseError } from './client';
import type {
  AdminUser,
  Grant,
  GrantInput,
  HandoffInput,
  HandoffPreview,
  OperationRecord,
  QuotaPatch,
  Team,
  TeamMember,
  TeamPage
} from './types';

export const GROUPS = '/groups';
export const ADMIN_USERS = '/admin/users';
export const OPERATIONS = '/admin/operations';

export interface PageOptions {
  limit?: number;
  offset?: number;
  q?: string;
}

/* ------------------------------------------------------------------ groups */

/** GET /api/groups */
export function listGroups(opts: PageOptions = {}, signal?: AbortSignal) {
  return apiGet<TeamPage<Team>>(GROUPS, opts, { signal });
}

/** GET /api/groups/search?q= */
export function searchGroups(q: string, opts: PageOptions = {}, signal?: AbortSignal) {
  return apiGet<TeamPage<Team>>(`${GROUPS}/search`, { ...opts, q }, { signal });
}

export interface GroupInput {
  name?: string;
  description?: string;
}

/** POST /api/groups — 201. */
export function createGroup(input: GroupInput) {
  return apiPost<Team>(GROUPS, input);
}

/** GET /api/groups/{id} */
export function getGroup(id: string) {
  return apiGet<Team>(`${GROUPS}/${encodeURIComponent(id)}`);
}

/** PATCH /api/groups/{id} — rename / redescribe. */
export function renameGroup(id: string, input: GroupInput) {
  return apiPatch<Team>(`${GROUPS}/${encodeURIComponent(id)}`, input);
}

/** DELETE /api/groups/{id} — 204. */
export function deleteGroup(id: string) {
  return apiDelete<void>(`${GROUPS}/${encodeURIComponent(id)}`);
}

/** GET /api/groups/{id}/members */
export function listGroupMembers(id: string) {
  return apiGet<TeamMember[]>(`${GROUPS}/${encodeURIComponent(id)}/members`);
}

/** POST /api/groups/{id}/members — add exactly one of user_id | group_id. */
export function addGroupMember(id: string, member: { user_id: string } | { group_id: string }) {
  return apiPost<Team>(`${GROUPS}/${encodeURIComponent(id)}/members`, member);
}

/** DELETE /api/groups/{id}/members/user/{uid} | .../group/{gid} — 204. */
export function removeGroupMember(id: string, member: { type: 'user' | 'group'; id: string }) {
  return apiDelete<void>(`${GROUPS}/${encodeURIComponent(id)}/members/${member.type}/${encodeURIComponent(member.id)}`);
}

/* ------------------------------------------------------------- admin users */

/** `GET /api/admin/users` wraps each account as `{user, active, has_password, storage_*}` with page metadata beside it. */
export interface AdminUsersPage {
  limit: number;
  offset: number;
  total: number;
  users: {
    user: { id: string; username: string | null; email: string; role: string; is_external: boolean; given_name?: string; family_name?: string };
    active?: boolean;
    has_password?: boolean;
    storage_used_bytes?: number;
    storage_quota_bytes?: number | null;
  }[];
}

/** GET /api/admin/users — flattened to `AdminUser` rows (the shape the TS types promised). */
export function listAdminUsers(opts: PageOptions = {}, signal?: AbortSignal) {
  return apiGet<AdminUsersPage>(ADMIN_USERS, opts, { signal }).then((result) => ({
    ...result,
    data: {
      items: result.data.users.map((row) => ({
        ...row.user,
        active: row.active,
        used_bytes: row.storage_used_bytes,
        quota_bytes: row.storage_quota_bytes ?? null
      })),
      next: null,
      total: result.data.total
    }
  }));
}

/** GET /api/admin/users/{id} */
export function getAdminUser(id: string) {
  return apiGet<AdminUser>(`${ADMIN_USERS}/${encodeURIComponent(id)}`);
}

/** GET /api/users/{id} — public profile of any user (for share pickers). */
export function getUserProfile(id: string) {
  return apiGet<AdminUser>(`/users/${encodeURIComponent(id)}`);
}

/** A system address-book card; the picker only needs the id, a display name and one e-mail. */
interface DirectoryCard {
  id: string;
  full_name?: string | null;
  email?: { email: string; is_primary?: boolean }[] | null;
}

export interface PickerUser {
  id: string;
  username: string | null;
  email: string;
}

/** GET /api/address-books/system/contacts?search=&include_self= — cards flattened to picker users. */
export function searchDirectory(search: string, opts: PageOptions & { include_self?: boolean } = {}, signal?: AbortSignal) {
  return apiGet<DirectoryCard[]>('/address-books/system/contacts', { ...opts, search, include_self: opts.include_self ? 'true' : undefined }, { signal }).then((result) => ({
    ...result,
    data: {
      items: result.data.map((card): PickerUser => ({
        id: card.id,
        username: card.full_name ?? null,
        email: card.email?.find((entry) => entry.is_primary)?.email ?? card.email?.[0]?.email ?? ''
      })),
      next: null
    }
  }));
}

export interface CreateAccountInput {
  username: string;
  email: string;
  password: string;
  role: 'user' | 'admin' | 'owner' | string;
  quota_bytes?: number | null;
  is_external?: boolean;
  active?: boolean;
}

/** POST /api/admin/users — 201. */
export function createAdminUser(input: CreateAccountInput) {
  return apiPost<AdminUser>(ADMIN_USERS, input);
}

/** DELETE /api/admin/users/{id} */
export function deleteAdminUser(id: string) {
  return apiDelete<void>(`${ADMIN_USERS}/${encodeURIComponent(id)}`);
}

/** PUT /api/admin/users/{id}/active */
export function setAdminUserActive(id: string, active: boolean) {
  return apiPut<{ message: string }>(`${ADMIN_USERS}/${encodeURIComponent(id)}/active`, { active });
}

/** PUT /api/admin/users/{id}/role */
export function setAdminUserRole(id: string, role: string) {
  return apiPut<{ message: string }>(`${ADMIN_USERS}/${encodeURIComponent(id)}/role`, { role });
}

/** PUT /api/admin/users/{id}/password — admin reset. */
export function resetAdminUserPassword(id: string, newPassword: string) {
  return apiPut<{ message: string }>(`${ADMIN_USERS}/${encodeURIComponent(id)}/password`, { new_password: newPassword });
}

/** POST /api/admin/users/{id}/promote-to-internal — external → internal. */
export function promoteToInternal(id: string) {
  return apiPost<AdminUser>(`${ADMIN_USERS}/${encodeURIComponent(id)}/promote-to-internal`);
}

/** PUT /api/admin/users/{id}/quota */
export function setAdminUserQuota(id: string, quotaBytes: number | null) {
  return apiPut<AdminUser>(`${ADMIN_USERS}/${encodeURIComponent(id)}/quota`, { quota_bytes: quotaBytes } satisfies QuotaPatch);
}

/** POST /api/admin/users/{id}/handoff/preview — what an offboarding would move. */
export function previewHandoff(id: string, input: HandoffInput = {}) {
  return apiPost<HandoffPreview>(`${ADMIN_USERS}/${encodeURIComponent(id)}/handoff/preview`, input);
}

/** POST /api/admin/users/{id}/handoff — execute; needs target_user_id + idempotency key. */
export function executeHandoff(id: string, input: HandoffInput, idempotencyKey?: string) {
  const key = idempotencyKey ?? input.idempotency_key;
  return apiPost<HandoffPreview>(`${ADMIN_USERS}/${encodeURIComponent(id)}/handoff`, input, {
    headers: key ? { 'Idempotency-Key': key } : undefined
  });
}

/* ------------------------------------------------------------- operations */

export interface OperationsFilter {
  actor_kind?: string;
  actor_id?: string;
  action?: string;
  drive_id?: string;
  limit?: number;
  cursor?: string;
}

export interface OperationsPage {
  items: OperationRecord[];
  next_cursor: string | null;
  snapshot: string;
}

/** GET /api/admin/operations — the operation record log. */
export function listOperations(filter: OperationsFilter = {}, signal?: AbortSignal) {
  return apiGet<OperationsPage>(OPERATIONS, filter, { signal, cache: 'no-store' });
}

/** GET /api/admin/operations/export — CSV of the current filter page. */
export async function exportOperationsCsv(filter: OperationsFilter = {}, signal?: AbortSignal) {
  const query = new URLSearchParams();
  for (const [key, value] of Object.entries(filter)) {
    if (value !== undefined && value !== null && value !== '') query.set(key, String(value));
  }
  const path = `${OPERATIONS}/export${query.toString() ? `?${query}` : ''}`;
  const response = await fetch(`/api${path}`, { credentials: 'include', cache: 'no-store', signal });
  if (!response.ok) throw await parseError(response, path);
  const blob = await response.blob();
  const url = URL.createObjectURL(blob);
  const link = document.createElement('a');
  link.href = url;
  link.download = `oxicloud-operations-${new Date().toISOString().slice(0, 10)}.csv`;
  document.body.append(link);
  link.click();
  link.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

/** GET /api/admin/dashboard */
export function getAdminDashboard(signal?: AbortSignal) {
  return apiGet<Record<string, unknown>>('/admin/dashboard', undefined, { signal });
}

/* ------------------------------------------------------------------ grants */

export type { Grant, GrantInput };

export { createGrant, updateGrant, revokeGrant, listGrants, listIncomingGrants, listOutgoingGrants } from './sharing';
