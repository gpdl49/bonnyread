import type { Schema } from '$lib/api';

export const statusLabels = {
  idle: 'Not scanned yet',
  queued: 'Queued',
  running: 'Scanning',
  completed: 'Scanned',
  failed: 'Scan failed',
  root_unavailable: 'Root unavailable',
  root_empty: 'Root looks empty'
} satisfies Record<Schema['LibraryScanStatus'], string>;

export function statusTone(status: Schema['LibraryScanStatus']) {
  if (status === 'completed') return 'good';
  if (status === 'failed' || status === 'root_unavailable' || status === 'root_empty') return 'warn';
  return 'neutral';
}

export const countLabels = {
  scanned: 'checked',
  new: 'new',
  changed: 'changed',
  moved: 'moved',
  missing: 'missing',
  reappeared: 'reappeared',
  deleted: 'removed after the grace period',
  unmapped: 'unmapped',
  extrasAdded: 'extras linked',
  extrasRemoved: 'extras forgotten'
} satisfies Record<keyof Schema['LibraryScanCounts'], string>;

export const unmappedLabels = {
  item_folder: 'New file in a movie folder',
  new_folder: 'Folder not in the library'
} satisfies Record<Schema['UnmappedFile']['reason'], string>;
