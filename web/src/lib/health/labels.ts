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
  'downloads.unresolved': 'Downloads have stayed unresolved',
  'downloads.cleanup_blocked': 'Download client cleanup is blocked',
  'downloads.tv_client_settings': 'NZBFast settings for TV differ from the required values',
  'platform.job_backlog': 'Job queue is backing up',
  'platform.job_abandoned': 'A job exceeded its timeout',
  'platform.job_failed': 'Jobs failed permanently',
  'platform.tool_missing': 'Jobs are waiting for a required tool',
  'platform.backup_stale': 'Backup is older than the configured maximum age',
  'platform.backup_unavailable': 'Backup directory cannot be read',
  'platform.backup_failed': 'The last scheduled backup failed',
  'platform.no_external_backup': 'External database backups are not confirmed',
  'platform.colocation': 'Downloads are on a different filesystem from a library root',
  'platform.clock_skew': 'Node clock differs from the database clock',
  'platform.listener_down': 'Database notification listener is disconnected',
  'platform.sqlite_integrity': 'The database failed its integrity check',
  'platform.check_failed': 'A health check could not run',
  'metadata.source_degraded': 'A metadata source rejected its credentials',
  'platform.plugin_cache': 'Plug-in compilation cache is not writable',
  'platform.plugin_disabled': 'A plug-in was disabled after repeated failures',
  'metadata.tmdb_terms_purged': 'TMDb data was purged after its 180-day limit',
  'metadata.removed_upstream': 'Removed from the metadata provider',
  'metadata.merge_blocked': 'TVDB merge has unresolved episode matches',
  'metadata.tmdb_movies_missing': 'Some movies no longer exist on TMDb'
};

export const severityLabels: Record<Schema['HealthSeverity'], string> = {
  error: 'Error',
  warning: 'Warning',
  info: 'Info'
};

export function healthTitle(code: string) {
  return healthTitles[code] ?? code;
}
