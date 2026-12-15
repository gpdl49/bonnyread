import type { Schema } from '$lib/api';

export type ConditionType = Schema['CustomFormatConditionType'];
export type ConditionKind = 'text' | 'values' | 'range';
export type RankKey = NonNullable<Schema['ReleaseEvaluation']['lostTo']>['key'];

export const movieSlots = ['480p', '720p', '1080p', '2160p'] as const;
export type MovieSlot = (typeof movieSlots)[number];

/** Condition types in the order the editor offers them, with how each reads its arguments (EVL-038). */
export const conditionTypes: { type: ConditionType; label: string; kind: ConditionKind }[] = [
  { type: 'release_title', label: 'Release title', kind: 'text' },
  { type: 'release_group', label: 'Release group', kind: 'text' },
  { type: 'edition', label: 'Edition', kind: 'text' },
  { type: 'source', label: 'Source', kind: 'values' },
  { type: 'resolution', label: 'Resolution', kind: 'values' },
  { type: 'quality_modifier', label: 'Quality modifier', kind: 'values' },
  { type: 'quality', label: 'Quality', kind: 'values' },
  { type: 'codec', label: 'Video codec', kind: 'values' },
  { type: 'hdr', label: 'HDR format', kind: 'values' },
  { type: 'audio', label: 'Audio', kind: 'values' },
  { type: 'container', label: 'Container', kind: 'values' },
  { type: 'language', label: 'Language', kind: 'values' },
  { type: 'indexer_flag', label: 'Indexer flag', kind: 'values' },
  { type: 'indexer', label: 'Indexer', kind: 'values' },
  { type: 'protocol', label: 'Protocol', kind: 'values' },
  { type: 'size', label: 'Size (bytes)', kind: 'range' },
  { type: 'year', label: 'Year', kind: 'range' }
];

export function conditionKind(type: ConditionType): ConditionKind {
  return conditionTypes.find((entry) => entry.type === type)?.kind ?? 'values';
}

export function conditionLabel(type: ConditionType) {
  return conditionTypes.find((entry) => entry.type === type)?.label ?? type;
}

/** The rank keys of EVL-100, as the release list names the one a release lost on. */
export const rankKeyLabels: Record<RankKey, string> = {
  quality: 'quality',
  revision: 'revision',
  score: 'custom format score',
  protocol: 'protocol',
  indexer_priority: 'indexer priority',
  peers: 'peers',
  age: 'age',
  size: 'size',
  release_id: 'release ID'
};

export function signed(score: number) {
  return score > 0 ? `+${score}` : String(score);
}

export function languageLabel(language?: string) {
  if (!language || language === 'any') return 'Any';
  if (language === 'original') return 'Original';
  return language;
}
