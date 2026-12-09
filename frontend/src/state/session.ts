import { useSyncExternalStore } from 'react';
import { ApiError, setUnauthorizedHandler } from '../api/client';
import {
  getConfig,
  getMe,
  login as apiLogin,
  logout as apiLogout,
  refresh as apiRefresh,
  updateProfile,
  type LoginInput
} from '../api/auth';
import { meLocale, type Me, type ServerConfig } from '../api/types';
import { hasStoredLocale, onLocalePersisted, setLocale, getLocale } from '../i18n';

export type SessionStatus = 'booting' | 'unauthenticated' | 'authenticated' | 'unreachable';

export interface SessionState {
  status: SessionStatus;
  config: ServerConfig | null;
  me: Me | null;
  error: string | null;
}

let state: SessionState = { status: 'booting', config: null, me: null, error: null };
const listeners = new Set<() => void>();
let booting: Promise<SessionState> | undefined;
let syncLocale = true;

function set(patch: Partial<SessionState>) {
  state = { ...state, ...patch };
  for (const listener of listeners) listener();
}

export function getSession(): SessionState {
  return state;
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Read the session: 200 → signed in, 401 → try one refresh. Anything else propagates. */
async function readSession(): Promise<Pick<SessionState, 'status' | 'me'>> {
  try {
    const { data: me } = await getMe();
    adoptServerLocale(me);
    return { status: 'authenticated', me };
  } catch (error) {
    if (!(error instanceof ApiError) || error.status !== 401) throw error;
    try {
      const { data } = await apiRefresh();
      adoptServerLocale(data.user);
      return { status: 'authenticated', me: data.user };
    } catch {
      return { status: 'unauthenticated', me: null };
    }
  }
}

/** Load config, then probe the session: 200 → signed in, 401 → try one refresh. */
export function bootstrap(): Promise<SessionState> {
  if (state.status !== 'booting') return Promise.resolve(state);
  booting ??= (async () => {
    try {
      const { data: config } = await getConfig();
      if (!config.initialized) {
        set({ status: 'unauthenticated', config, me: null, error: null });
        return state;
      }
      set({ ...(await readSession()), config, error: null });
    } catch (error) {
      set({ status: 'unreachable', config: null, me: null, error: error instanceof Error ? error.message : String(error) });
    }
    return state;
  })();
  return booting;
}

/**
 * Re-read the session for a page outside the shell, such as a public share
 * that offers a signed-in action. Unlike `bootstrap` it asks the server every
 * time, so a session that expired while the page stayed open, or one opened in
 * another tab, is what the next action sees.
 */
export async function probeSession(): Promise<SessionState> {
  if (state.status === 'booting') return bootstrap();
  try {
    set({ ...(await readSession()), error: null });
  } catch (error) {
    set({ error: error instanceof Error ? error.message : String(error) });
  }
  return state;
}

/** After an explicit language choice, mirror it to the profile (best effort). */
export function enableLocaleSync(enabled: boolean): void {
  syncLocale = enabled;
}

/** A user's saved profile locale wins only when this browser has no explicit local choice. */
function adoptServerLocale(me: Me): void {
  if (!syncLocale || hasStoredLocale()) return;
  const preferred = meLocale(me);
  if (preferred && (preferred === 'zh' || preferred === 'en') && preferred !== getLocale()) {
    setLocale(preferred as 'zh' | 'en');
  }
}

onLocalePersisted((locale) => {
  if (state.status === 'authenticated') {
    void updateProfile({ preferred_locale: locale }).catch(() => undefined);
  }
});

setUnauthorizedHandler(() => {
  if (state.status === 'authenticated') set({ status: 'unauthenticated', me: null });
});

export async function login(input: LoginInput): Promise<Me> {
  const { data } = await apiLogin(input);
  set({ status: 'authenticated', me: data.user, error: null });
  return data.user;
}

export async function logout(): Promise<void> {
  try {
    await apiLogout();
  } finally {
    set({ status: 'unauthenticated', me: null });
  }
}

/** Re-read the current user (after a profile edit, for instance). */
export async function reloadMe(): Promise<Me | null> {
  if (state.status !== 'authenticated') return null;
  const { data } = await getMe();
  set({ me: data });
  return data;
}

/** Re-read the boot config (after first-time setup, for instance). */
export async function reloadConfig(): Promise<ServerConfig> {
  const { data } = await getConfig();
  set({ config: data });
  return data;
}

export function useSession(): SessionState {
  return useSyncExternalStore(subscribe, getSession, getSession);
}

export function isSignedIn(session: SessionState): boolean {
  return session.status === 'authenticated' && session.me !== null;
}

/** Test helper: reset to a fresh boot state. */
export function __resetSession(): void {
  state = { status: 'booting', config: null, me: null, error: null };
  booting = undefined;
  listeners.clear();
}
