import type { Schema } from './api';

type Options = Schema['NamingOptions'];
type PlanEntry = Schema['RenamePlan']['entries'][number];
type ImportField = Schema['NamingSchemeImport']['fields'][number];

export type NamingKind = 'movie' | 'tv';

export const builtinSchemeId = 'builtin:movie';

/** The built-in scheme of each kind (DOM-044 fallback). */
export const builtinSchemeIds: Record<NamingKind, string> = { movie: builtinSchemeId, tv: 'builtin:tv' };

export const kindLabels: Record<NamingKind, string> = { movie: 'Movies', tv: 'TV' };

export const rangeStyleLabels: Record<NonNullable<Options['rangeStyle']>, string> = {
  prefixed_range: 'Prefixed range (S01E01-E03)',
  extend: 'Extend (S01E01-02-03)',
  duplicate: 'Duplicate (S01E01.S01E02)',
  repeat: 'Repeat (S01E01E02E03)',
  scene: 'Scene (S01E01-E02-E03)',
  range: 'Range (S01E01-03)'
};

export const colonModeLabels: Record<Options['colonMode'], string> = {
  delete: 'Delete the colon',
  dash: 'Replace with a dash',
  space_dash: 'Replace with space and dash',
  space_dash_space: 'Replace with space, dash, space',
  smart: 'Smart replace',
  custom: 'Custom replacement'
};

export const illegalModeLabels: Record<Options['illegalMode'], string> = {
  replace: 'Replace illegal characters',
  delete: 'Delete illegal characters'
};

export const planStatusLabels: Record<PlanEntry['status'], string> = {
  unchanged: 'Unchanged',
  rename: 'Would rename',
  blocked: 'Blocked'
};

export const planStatusTone: Record<PlanEntry['status'], 'good' | 'warn' | 'neutral'> = {
  unchanged: 'good',
  rename: 'neutral',
  blocked: 'warn'
};

export const planReasonLabels: Record<NonNullable<PlanEntry['reason']>, string> = {
  adopted_read_only: 'Adopted in place; read-only',
  collision: 'Collides with another path',
  empty_path: 'Template produced no usable path',
  invalid_scheme: 'Scheme is invalid',
  missing: 'File is missing on disk'
};

export const planKindLabels: Record<PlanEntry['kind'], string> = {
  movie: 'Movie',
  tv: 'TV'
};

export const skipReasonLabels: Record<Schema['RenameSkip']['reason'], string> = {
  not_planned: 'No longer planned for rename',
  changed: 'Changed since the plan was computed',
  occupied: 'Destination already exists',
  root_unavailable: 'Library root unavailable or read-only',
  failed: 'Rename failed'
};

export const importStatusLabels: Record<ImportField['status'], string> = {
  mapped: 'Mapped',
  manual: 'Manual',
  defaulted: 'Defaulted'
};

export const importStatusTone: Record<ImportField['status'], 'good' | 'warn' | 'neutral'> = {
  mapped: 'good',
  manual: 'warn',
  defaulted: 'neutral'
};

export const issueFieldLabels: Record<'name' | 'containerFolder' | 'file' | 'seasonFolder' | 'specialsFolder' | 'fileDaily' | 'fileAnime' | 'options', string> = {
  name: 'Name',
  containerFolder: 'Folder',
  file: 'File',
  seasonFolder: 'Season folder',
  specialsFolder: 'Specials folder',
  fileDaily: 'Daily episode file',
  fileAnime: 'Anime episode file',
  options: 'Options'
};

/** Short operator-facing text for the renderer's issue codes (internal/domain/naming/types.go). */
const issueText: Record<string, string> = {
  unknown_token: 'Unknown token',
  stray_brace: 'Unmatched brace',
  file_token_in_container: 'File-only token in the folder template',
  invalid_args: 'Invalid token arguments',
  empty_template: 'Template is empty',
  unknown_slot: 'Unknown template slot',
  backslash: 'Backslash separates folders',
  illegal_literal_character: 'Illegal character in literal text',
  traversal: 'Folder level cleans to nothing',
  missing_identity: 'Needs the title or an ID',
  missing_year: 'Needs the release year',
  unknown_range_style: 'Unknown multi-episode style',
  control_character: 'Control character',
  unknown_colon_mode: 'Unknown colon mode',
  unknown_illegal_mode: 'Unknown illegal-character mode',
  invalid_custom_colon: 'Invalid custom colon replacement',
  missing_value: 'A token had no value',
  reserved_name_escaped: 'Reserved name escaped',
  token_shortened: 'Token shortened to fit',
  component_truncated: 'Path component truncated',
  empty_component: 'Empty path component',
  invalid_extension: 'Invalid extension',
  empty_path: 'No usable path'
};

export function describeIssue(code: string) {
  return issueText[code] ?? code.replaceAll('_', ' ');
}
