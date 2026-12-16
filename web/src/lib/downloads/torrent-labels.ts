import type { Schema } from '$lib/api';

type Torrent = Schema['DownloadTorrent'];

export const retentionLabels: Record<Torrent['retention'], string> = {
  none: 'Not in client',
  active: 'In client',
  seeding: 'Seeding',
  removed: 'Removed from client',
  vanished: 'Removed outside Bonnyread'
};

export const obligationModeLabels: Record<Schema['SeedObligationMode'], string> = {
  ratio_or_time: 'ratio or time',
  ratio_and_time: 'ratio and time',
  time_only: 'time only'
};

// Typed failure and retention codes (05-downloads DLD-004). Unknown codes
// fall back to the code itself.
export const torrentReasonLabels: Record<string, string> = {
  no_progress: 'Stalled: no download progress',
  torrent_error: 'The torrent client reported an error',
  missing_files: 'The torrent client cannot find the files',
  seed_goal_met: 'Seed goal met',
  seeding_obligation: 'Seeding until the obligation is met',
  failure_disposition: 'Removing after the failure',
  kept_private_failure: 'Kept seeding after the failure (private tracker or unknown)',
  removed: 'Torrent removed; data kept',
  removed_with_data: 'Torrent and data removed',
  data_kept_library_hardlink: 'Torrent removed; data kept because a library file shares it',
  data_kept_outside_download_root: 'Torrent removed; data kept because it is outside the download folder',
  client_removed_externally: 'The torrent was removed in the client'
};

export function duration(seconds: number) {
  if (seconds < 60) return `${Math.max(0, Math.round(seconds))} s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes} min`;
  const hours = Math.floor(minutes / 60);
  const rest = minutes % 60;
  if (hours < 48) return rest ? `${hours} h ${rest} min` : `${hours} h`;
  const days = Math.floor(hours / 24);
  const left = hours % 24;
  return left ? `${days} d ${left} h` : `${days} d`;
}

// Fraction of the seed obligation that is done, for a progress bar.
export function obligationProgress(torrent: Torrent) {
  const o = torrent.obligation;
  if (!o || torrent.obligationMet) return 1;
  const ratio = o.minRatio > 0 ? Math.min((torrent.ratio ?? 0) / o.minRatio, 1) : undefined;
  const time = o.minSeconds > 0 ? Math.min((torrent.seedingSeconds ?? 0) / o.minSeconds, 1) : undefined;
  const parts = o.mode === 'time_only' ? [time] : [ratio, time];
  const known = parts.filter((part): part is number => part !== undefined);
  if (!known.length) return 1;
  return o.mode === 'ratio_or_time' ? Math.max(...known) : Math.min(...known);
}
