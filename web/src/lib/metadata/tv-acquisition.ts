import { APIError } from '$lib/api';

export const tvGrabPath = '/api/v1/tv/searches/{searchId}/results/{resultId}/grab';
export const tvRetryImportPath = '/api/v1/tv/downloads/{downloadId}/retry-import';

export function supportsTVCommand(base: string, path: string, operationId: string, signal: AbortSignal,
  unauthenticated: () => void) {
  return supportsTVOperation(base, path, 'post', operationId, signal, unauthenticated);
}

export async function supportsTVOperation(base: string, path: string, method: 'get' | 'post', operationId: string,
  signal: AbortSignal, unauthenticated: () => void) {
  try {
    const response = await fetch(`${base}/api/v1/openapi.json`, { cache: 'no-store', signal });
    if (response.status === 401) unauthenticated();
    if (!response.ok) return false;
    type Operation = { operationId?: string; responses?: Record<string, unknown> };
    const spec: { paths?: Record<string, Partial<Record<typeof method, Operation>>> } = await response.json();
    const operation = spec.paths?.[path]?.[method];
    return operation?.operationId === operationId && Boolean(operation.responses?.[method === 'get' ? '200' : '202']);
  } catch {
    return false;
  }
}

export async function tvCommand<T>(keys: Map<string, string>, action: string, run: (key: string) => Promise<T>) {
  const key = keys.get(action) ??
    Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, '0')).join('');
  try {
    const result = await run(key);
    keys.delete(action);
    return result;
  } catch (cause) {
    if (!(cause instanceof APIError) || cause.status >= 500 || cause.problem?.code === 'idempotency_in_progress') {
      keys.set(action, key);
    } else {
      keys.delete(action);
    }
    throw cause;
  }
}

export function episodeCode(season: number, episode: number) {
  return `S${String(season).padStart(2, '0')}E${String(episode).padStart(2, '0')}`;
}

/** A daily episode is identified by its local air date, a standard one by its number. */
export function episodeLabel(daily: boolean, season: number, episode: { number: number; airDate?: string }) {
  return daily && episode.airDate ? episode.airDate : episodeCode(season, episode.number);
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
