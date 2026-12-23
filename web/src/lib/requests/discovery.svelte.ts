import { APIError, type Schema } from '$lib/api';
import { createRequestAPI, requestProblem, tvRequestSlotId, type TVDiscoveryResult, type TVRequestTarget } from './requests';

/**
 * Requester TV discovery (api/openapi/p1-request-discovery.yaml): a TMDb
 * search, then the catalog handoff for one match in the request slot. The
 * server decides what is requestable; an absent series and one outside the
 * principal's request scope give the same not_in_catalog answer, so the UI
 * never tells them apart. Nothing is called unless `enabled` is set, which the
 * page derives from the advertised operations and the principal's grants.
 */
export class TVDiscovery {
  enabled = $state(false);
  results = $state<TVDiscoveryResult[]>([]);
  searched = $state('');
  busy = $state('');
  error = $state('');
  target = $state<TVRequestTarget>();
  /** The match that `target` answers for. */
  chosen = $state<TVDiscoveryResult>();

  private readonly api;
  private readonly requests = new AbortController();
  private sequence = 0;

  constructor(base: string, private readonly unauthenticated: () => void) {
    this.api = createRequestAPI(base);
  }

  dispose() {
    this.requests.abort();
  }

  private fail(cause: unknown, fallback: string) {
    if (this.requests.signal.aborted) return;
    if (cause instanceof APIError && cause.status === 401) {
      this.unauthenticated();
      return;
    }
    if (cause instanceof APIError && cause.status === 403) {
      this.error = 'You cannot find TV series to request.';
      return;
    }
    this.error = requestProblem(cause, fallback).message;
  }

  async search(query: string) {
    const q = query.trim();
    if (!this.enabled || !q) return;
    const run = ++this.sequence;
    this.busy = 'search';
    this.error = '';
    this.target = undefined;
    this.chosen = undefined;
    try {
      const { data, error, response } = await this.api.GET('/api/v1/discover/tv/search', {
        params: { query: { q } }, signal: this.requests.signal
      });
      if (run !== this.sequence) return;
      if (!response.ok || !data) throw new APIError(response.status, error as Schema['Problem'] | undefined);
      this.results = data.results;
      this.searched = q;
    } catch (cause) {
      if (run !== this.sequence) return;
      this.results = [];
      this.searched = '';
      this.fail(cause, 'Could not search TMDb.');
    } finally {
      if (run === this.sequence) this.busy = '';
    }
  }

  async check(result: TVDiscoveryResult) {
    if (!this.enabled) return;
    const run = ++this.sequence;
    this.busy = `check:${result.tmdbId}`;
    this.error = '';
    this.target = undefined;
    this.chosen = result;
    try {
      const { data, error, response } = await this.api.GET('/api/v1/discover/tv/{tmdbId}/request-target', {
        params: { path: { tmdbId: result.tmdbId }, query: { slotId: tvRequestSlotId } }, signal: this.requests.signal
      });
      if (run !== this.sequence) return;
      if (!response.ok || !data) throw new APIError(response.status, error as Schema['Problem'] | undefined);
      this.target = data;
    } catch (cause) {
      if (run !== this.sequence) return;
      this.chosen = undefined;
      this.fail(cause, 'Could not check whether this series can be requested.');
    } finally {
      if (run === this.sequence) this.busy = '';
    }
  }
}
