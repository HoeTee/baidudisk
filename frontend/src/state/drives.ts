import { useSyncExternalStore } from 'react';
import { listDrives, personalDrive, sharedDrives } from '../api/drives';
import type { Drive } from '../api/types';
import { meId } from '../api/types';
import { getSession } from './session';

export interface DrivesState {
  drives: Drive[];
  personal: Drive | null;
  shared: Drive[];
  loading: boolean;
  error: string | null;
}

let state: DrivesState = { drives: [], personal: null, shared: [], loading: false, error: null };
const listeners = new Set<() => void>();
let inflight: Promise<Drive[]> | undefined;
let loadedFor: string | undefined;

function set(patch: Partial<DrivesState>) {
  state = { ...state, ...patch };
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Fetch the caller's drives once per user; `force` bypasses the cache. */
export function loadDrives(force = false): Promise<Drive[]> {
  const me = getSession().me;
  const userId = me ? meId(me) : '';
  if (!force && loadedFor === userId && state.drives.length) return Promise.resolve(state.drives);
  inflight ??= listDrives()
    .then(({ data }) => {
      loadedFor = userId;
      set({ drives: data, personal: personalDrive(data, userId) ?? null, shared: sharedDrives(data), loading: false, error: null });
      return data;
    })
    .catch((error: unknown) => {
      set({ loading: false, error: error instanceof Error ? error.message : String(error) });
      throw error;
    })
    .finally(() => {
      inflight = undefined;
    });
  set({ loading: true, error: null });
  return inflight;
}

export function getDrives(): DrivesState {
  return state;
}

export function useDrives(): DrivesState {
  return useSyncExternalStore(subscribe, getDrives, getDrives);
}

/** Test helper. */
export function __resetDrives(): void {
  state = { drives: [], personal: null, shared: [], loading: false, error: null };
  inflight = undefined;
  loadedFor = undefined;
  listeners.clear();
}
