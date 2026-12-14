import type { Schema } from './api';

type Options = Schema['NamingOptions'];
type PlanEntry = Schema['RenamePlan']['entries'][number];
type ImportField = Schema['NamingSchemeImport']['fields'][number];

export const builtinSchemeId = 'builtin:movie';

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
  invalid_scheme: 'Scheme is invalid'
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

export const issueFieldLabels: Record<'name' | 'containerFolder' | 'file' | 'options', string> = {
  name: 'Name',
  containerFolder: 'Movie folder',
  file: 'File',
  options: 'Options'
};

/** Short operator-facing text for the renderer's issue codes (internal/naming/types.go). */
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
  missing_identity: 'Needs the movie title or an ID',
  missing_year: 'Needs the release year',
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
