import type { Schema } from './api';

export const adoptionMatchLabels: Record<Schema['LibraryAdoptionCandidate']['match'], string> = {
  external_id: 'External ID match',
  title_only: 'Title match',
  ambiguous: 'Ambiguous match',
  unmatched: 'Unmatched'
};

export const adoptionMatchTone: Record<Schema['LibraryAdoptionCandidate']['match'], 'good' | 'warn' | 'neutral'> = {
  external_id: 'good',
  title_only: 'neutral',
  ambiguous: 'warn',
  unmatched: 'warn'
};

export const extraKindLabels: Record<Schema['LibraryExtra']['kind'], string> = {
  subtitle: 'Subtitle',
  nfo: 'NFO',
  image: 'Image'
};

export const settingsStatusLabels: Record<Schema['SettingsPreviewField']['status'], string> = {
  mapped: 'Mapped',
  manual: 'Manual',
  unsupported: 'Unsupported'
};

export const settingsSourceLabels: Record<Schema['SettingsSource'], string> = {
  radarr: 'Radarr',
  sonarr: 'Sonarr'
};

export const downloadPhases: Record<Schema['Download']['phase'], string> = {
  submitting: 'Submitting',
  submission_unknown: 'Submission unknown',
  downloading: 'Downloading',
  duplicate_held: 'Duplicate held',
  extracting: 'Extracting',
  processing: 'Processing',
  import_blocked: 'Import blocked',
  importing: 'Importing',
  imported: 'Imported',
  failed: 'Failed',
  abandoned: 'Abandoned'
};

export const releaseUnavailableLabel = 'This release is no longer available from the indexer.';
