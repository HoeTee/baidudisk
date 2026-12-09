import { apiDelete, apiGet, apiPatch, apiPost, apiPut, request } from './client';
import type { AuthResponse, BasicUser, Me, SelfUser, ServerConfig, SessionsPage } from './types';

export const AUTH = '/auth';
export const SESSION_COOKIE = 'oxicloud_session';

export interface Identity {
  version: string;
  source_sha: string;
}

/** GET /api/config — public boot config (initialized flag + feature flags). */
export function getConfig(signal?: AbortSignal) {
  return apiGet<ServerConfig>('/config', undefined, { signal, cache: 'no-store' });
}

/** GET /api/version */
export function getVersion(signal?: AbortSignal) {
  return apiGet<Identity>('/version', undefined, { signal });
}

export interface SetupInput {
  username: string;
  email: string;
  password: string;
}

/** POST /api/setup — first-owner bootstrap. 201 with the owner user; does NOT create a session. */
export function setup(input: SetupInput) {
  return apiPost<BasicUser>('/setup', input);
}

export interface LoginInput {
  username: string;
  password: string;
  dpop_jkt?: string;
}

/** POST /api/auth/login — sets httpOnly session cookies; body carries the user. */
export function login(input: LoginInput) {
  return apiPost<AuthResponse>('/auth/login', input);
}

/** GET /api/auth/me — 401 when the session is gone. */
export function getMe(signal?: AbortSignal) {
  return apiGet<Me>('/auth/me', undefined, { signal, cache: 'no-store' });
}

/** POST /api/auth/refresh — rotates the access cookie from the refresh cookie. */
export function refresh() {
  return request<AuthResponse>('/auth/refresh', { method: 'POST', body: undefined });
}

/** POST /api/auth/logout — 204, clears cookies. */
export function logout() {
  return apiPost<void>('/auth/logout');
}

export interface ProfilePatch {
  username?: string;
  given_name?: string;
  family_name?: string;
  preferred_locale?: string;
  notify_on_share?: boolean;
  ui_preferences?: Record<string, unknown>;
}

/** PATCH /api/auth/me/profile */
export function updateProfile(patch: ProfilePatch) {
  return apiPatch<SelfUser>('/auth/me/profile', patch);
}

export interface PasswordChange {
  current_password: string;
  new_password: string;
}

/** PUT /api/auth/change-password */
export function changePassword(input: PasswordChange) {
  return apiPut<{ message: string }>('/auth/change-password', input);
}

export interface SessionFilter {
  limit?: number;
  offset?: number;
  active?: boolean;
  revoked?: boolean;
  online?: boolean;
}

/** GET /api/auth/sessions */
export function listSessions(filter: SessionFilter = {}) {
  return apiGet<SessionsPage>('/auth/sessions', { ...filter });
}

/** DELETE /api/auth/sessions/{id} */
export function revokeSession(id: string) {
  return apiDelete<{ message: string }>(`/auth/sessions/${encodeURIComponent(id)}`);
}
