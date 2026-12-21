import type { Schema } from '$lib/api';

/** Readable titles for health issue codes. Unknown codes fall back to the code itself. */
export const healthTitles: Record<string, string> = {
  'platform.state_unwritable': 'State directory is not writable',
  'platform.temp_space': 'State directory is low on space',
  'platform.writer_lock_lost': 'SQLite writer lock is not held',
  'platform.sqlite_unavailable': 'Database does not answer',
  'platform.root_missing': 'Root folder is missing',
  'platform.root_access': 'Root folder access differs from its configuration',
  'platform.root_space': 'Root folder is low on space',
  'platform.root_unavailable': 'Root folder marker or access could not be verified',
  'downloads.client_unreachable': 'NZBFast is unreachable',
  'downloads.client_settings': 'NZBFast settings differ from the required values',
  'downloads.tv_client_settings': 'NZBFast settings for TV differ from the required values',
  'platform.job_backlog': 'Job queue is backing up',
  'platform.job_abandoned': 'A job exceeded its timeout',
  'platform.job_failed': 'Jobs failed permanently',
  'platform.backup_stale': 'Backup is older than the configured maximum age',
  'platform.backup_unavailable': 'Backup directory cannot be read',
  'platform.check_failed': 'A health check could not run',
  'metadata.source_degraded': 'A metadata source rejected its credentials'
};

export const severityLabels: Record<Schema['HealthSeverity'], string> = {
  error: 'Error',
  warning: 'Warning',
  info: 'Info'
};

export function healthTitle(code: string) {
  return healthTitles[code] ?? code;
}
