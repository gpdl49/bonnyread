import type { Schema } from '$lib/api';

export const tvSeasonSearchPath = '/api/v1/tv/series/{seriesId}/seasons/{seasonId}/searches';
/** Season recommendations can be polled for 60 minutes after the job is queued. */
export const tvSeasonSearchTTL = 60 * 60_000;

type Candidate = Schema['TVSeasonCandidate'];

/** An episode has aired once its release time (or local air date) has passed. */
export function aired(episode: Schema['TVEpisode'], now: number) {
  if (episode.releaseAt) return Date.parse(episode.releaseAt) <= now;
  if (episode.airDate) return episode.airDate <= new Date(now).toISOString().slice(0, 10);
  return false;
}

/**
 * Why a season cannot be searched, or '' when the browser sees no blocker.
 * The server rechecks scope and eligibility and stays authoritative.
 */
export function seasonSearchBlock(details: Schema['TVSeriesDetails'], season: Schema['TVSeason'], now: number) {
  if (!details.monitoringConfigured) return 'TV monitoring is not configured on this server.';
  if (details.seriesType.selected === 'daily') return 'Search for a daily episode by its air date.';
  if (details.seriesType.selected !== 'standard') return 'Season search is available for standard numbering only.';
  if (season.number <= 0) return 'Specials cannot be searched as a season.';
  if (!season.episodes.some((episode) => episode.monitored && aired(episode, now))) {
    return 'Monitor an aired episode to search this season.';
  }
  return '';
}

/** Recommended picks first, then alternatives, both by selection rank, then everything else. */
export function orderCandidates(candidates: Candidate[]) {
  const group = (candidate: Candidate) => candidate.selected ? 0 : candidate.fallback ? 1 : 2;
  return [...candidates].sort((a, b) => group(a) - group(b) ||
    (a.rank ?? Number.MAX_SAFE_INTEGER) - (b.rank ?? Number.MAX_SAFE_INTEGER));
}

export function episodeList(numbers: number[]) {
  return [...new Set(numbers)].sort((a, b) => a - b).map((number) => `E${String(number).padStart(2, '0')}`).join(', ');
}

/** What the recommended picks would fill or upgrade, and which wanted episodes stay uncovered. */
export function seasonCoverage(result: Schema['TVSeasonRecommendations'], season: Schema['TVSeason']) {
  const picks = result.indexers.flatMap(({ candidates }) => candidates.filter(({ selected }) => selected));
  const gain = new Set(picks.flatMap(({ gain }) => gain));
  const wanted = season.episodes.filter(({ wanted }) => wanted).map(({ number }) => number);
  return {
    picks: picks.length,
    gain: [...gain].sort((a, b) => a - b),
    uncovered: wanted.filter((number) => !gain.has(number))
  };
}

export const outcomeLabels: Record<Schema['TVSeasonIndexerResult']['outcome'], string> = {
  ok: 'Searched', skipped: 'Skipped', error: 'Failed', budget_denied: 'Budget exhausted'
};

export const verdictLabels: Record<Candidate['verdict'], string> = {
  accept: 'Accepted', reject: 'Rejected', defer: 'Deferred'
};
