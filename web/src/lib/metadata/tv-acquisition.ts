import { APIError } from '$lib/api';

export const tvGrabPath = '/api/v1/tv/searches/{searchId}/results/{resultId}/grab';

export function episodeCode(season: number, episode: number) {
  return `S${String(season).padStart(2, '0')}E${String(episode).padStart(2, '0')}`;
}

export function acquisitionError(cause: unknown, unauthenticated: () => void, fallback: string) {
  if (cause instanceof APIError) {
    if (cause.status === 401) {
      unauthenticated();
      return '';
    }
    if (cause.status === 403 || cause.status === 404) return 'This action is unavailable or outside your access.';
    if (cause.problem?.code === 'search_expired') return 'Search results expired. Start a new episode search.';
    if (cause.problem?.code === 'idempotency_in_progress') return 'This request is still being processed. Try again shortly.';
  }
  return fallback;
}
