import { apiDelete, apiGet, apiPatch, apiPost, apiPut } from './client';
import type { Drive, DriveInput, Grant, GrantInput, PolicyBag, PolicyDrift, Subject, TeamPage } from './types';

export const DRIVES = '/drives';

/** GET /api/drives — every drive the caller can see; the personal drive is ordered first. */
export function listDrives(signal?: AbortSignal) {
  return apiGet<Drive[]>(DRIVES, undefined, { signal });
}

/** The caller's personal drive (default_for_user === userId), falling back to the first `personal` kind. */
export function personalDrive(drives: Drive[], userId?: string): Drive | undefined {
  if (userId) {
    const own = drives.find((d) => d.default_for_user === userId);
    if (own) return own;
  }
  return drives.find((d) => d.kind === 'personal') ?? drives[0];
}

export function sharedDrives(drives: Drive[]): Drive[] {
  return drives.filter((d) => d.kind === 'shared');
}

/** POST /api/drives — create a shared drive; kind must be 'shared'. */
export function createDrive(input: DriveInput) {
  return apiPost<Drive>(DRIVES, input);
}

/** DELETE /api/drives/{id} — 204. */
export function deleteDrive(id: string) {
  return apiDelete<void>(`${DRIVES}/${encodeURIComponent(id)}`);
}

/** PATCH /api/drives/{id}/quota */
export function updateDriveQuota(id: string, quotaBytes: number | null) {
  return apiPatch<Drive>(`${DRIVES}/${encodeURIComponent(id)}/quota`, { quota_bytes: quotaBytes });
}

/** GET /api/drives/{id}/members */
export function listDriveMembers(id: string) {
  return apiGet<TeamPage<Grant>>(`${DRIVES}/${encodeURIComponent(id)}/members`);
}

/** POST /api/drives/{id}/members — grant a subject a role (201). */
export function setDriveMember(id: string, input: GrantInput) {
  return apiPost<Grant>(`${DRIVES}/${encodeURIComponent(id)}/members`, input);
}

/** PATCH /api/drives/{id}/members/{kind}/{sid} — change an existing member's role. */
export function updateDriveMember(id: string, subject: Subject, input: Omit<GrantInput, 'subject'>) {
  return apiPatch<Grant>(
    `${DRIVES}/${encodeURIComponent(id)}/members/${subject.type}/${encodeURIComponent(subject.id)}`,
    { ...input, subject, resource: { type: 'drive', id } }
  );
}

/** DELETE /api/drives/{id}/members/{kind}/{sid} — 204. */
export function removeDriveMember(id: string, subject: Subject) {
  return apiDelete<void>(
    `${DRIVES}/${encodeURIComponent(id)}/members/${subject.type}/${encodeURIComponent(subject.id)}`
  );
}

/** PATCH /api/drives/{id}/policies — null removes a knob (inherit the default). */
export function updateDrivePolicies(id: string, policies: PolicyBag) {
  return apiPatch<Drive>(`${DRIVES}/${encodeURIComponent(id)}/policies`, policies);
}

/** GET /api/admin/drive-policies/defaults/{kind} */
export function getDrivePolicyDefaults(kind: 'personal' | 'shared') {
  return apiGet<PolicyBag>(`/admin/drive-policies/defaults/${kind}`);
}

/** PUT /api/admin/drive-policies/defaults/{kind} — dry_run=true previews without saving. */
export function putDrivePolicyDefaults(kind: 'personal' | 'shared', policies: PolicyBag, dryRun = false) {
  return apiPut<PolicyBag>(`/admin/drive-policies/defaults/${kind}`, policies, {
    query: dryRun ? { dry_run: 'true' } : undefined
  });
}

/** GET /api/admin/drive-policies/drift — a bare array of drives whose knobs diverge from the defaults. */
export function getDrivePolicyDrift() {
  return apiGet<PolicyDrift[]>('/admin/drive-policies/drift');
}

/** GET /api/admin/drives — every drive, admin only. */
export function listAllDrives() {
  return apiGet<Drive[]>('/admin/drives');
}
