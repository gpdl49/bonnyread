import type { Schema } from './api';

/**
 * The persisted offline snapshot (API-103): the last dashboard, queue and
 * job views, kept per server by the desktop app so they can be shown
 * read-only while the server is unreachable. Browsers keep only the
 * in-memory views of the open page.
 */
export type Snapshot = {
  version: 1;
  savedAt: string;
  meta: Schema['Meta'];
  items: Schema['Item'][];
  downloads: Schema['Download'][];
  jobs: Schema['Job'][];
};

type NativeWindow = Window & {
  __BR_NATIVE__?: boolean;
  __TAURI_INTERNALS__?: { invoke: (command: string, args?: Record<string, unknown>) => Promise<unknown> };
};

function native() {
  const win = typeof window === 'undefined' ? undefined : (window as NativeWindow);
  return win?.__BR_NATIVE__ && win.__TAURI_INTERNALS__ ? win.__TAURI_INTERNALS__ : undefined;
}

export function nativeTransportAvailable() {
  return native() !== undefined;
}

export async function saveSnapshot(snapshot: Omit<Snapshot, 'version' | 'savedAt'>) {
  const tauri = native();
  if (!tauri) return;
  const value: Snapshot = { version: 1, savedAt: new Date().toISOString(), ...snapshot };
  await tauri.invoke('snapshot_save', { snapshot: JSON.stringify(value) });
}

export async function loadSnapshot(): Promise<Snapshot | undefined> {
  const tauri = native();
  if (!tauri) return undefined;
  const text = await tauri.invoke('snapshot_load');
  if (typeof text !== 'string') return undefined;
  const value = JSON.parse(text) as Partial<Snapshot>;
  if (value.version !== 1 || !value.meta || !Array.isArray(value.items) ||
      !Array.isArray(value.downloads) || !Array.isArray(value.jobs) || typeof value.savedAt !== 'string') {
    return undefined;
  }
  return value as Snapshot;
}
