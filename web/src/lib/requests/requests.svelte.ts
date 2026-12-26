import { APIError, type Schema } from '$lib/api';
import {
  IdempotencyKeys,
  createRequestAPI,
  noRequestAccess,
  requestProblem,
  type ExternalTarget,
  type KindQuota,
  type RequestAccess,
  type RequestSchema,
  type RequestSlot,
  type UserRequest
} from './requests';

type Result<T> = { data?: T; error?: unknown; response: Response };

async function settle<T>(pending: Promise<Result<T>>) {
  const { data, error, response } = await pending;
  if (!response.ok) throw new APIError(response.status, error as Schema['Problem'] | undefined);
  if (data === undefined) throw new Error('The server returned no data.');
  return { data, etag: response.headers.get('ETag') ?? undefined };
}

function createdMessage(request: UserRequest) {
  if (request.status === 'pending') return 'Request submitted for approval.';
  return request.fulfilledAt ? 'Request approved and fulfilled.' : 'Request approved; it will be fulfilled when the library is ready.';
}

export type TVRequestDraft = {
  seriesId: string;
  /** Empty means the whole series. */
  seasonIds: string[];
  includeSpecials: boolean;
  /** Queue one search per wanted, aired, regular episode in scope at fulfilment. Off unless chosen. */
  searchOnFulfil: boolean;
};

/** The choices for a request that names a discovery result; the preset and specials are TV only. */
export type ExternalRequestOptions = {
  includeSpecials?: boolean;
  searchOnFulfil: boolean;
  /** The slot of the request, from movieSlots or tvSlots; a TV request defaults to tvSlot. */
  slotId?: string;
};

/**
 * The principal's own requests, their ETags and quotas. Every call is gated
 * by `access`, which only allows operations the server advertises.
 */
export class RequestBook {
  items = $state<UserRequest[]>([]);
  nextCursor = $state<string | null>(null);
  loaded = $state(false);
  quota = $state<KindQuota>();
  movieQuota = $state<KindQuota>();
  /** The slots this principal may request movies in, default first; undefined until loaded. */
  movieSlots = $state<RequestSlot[]>();
  /** The slots this principal may request TV in, default first; undefined until loaded. */
  tvSlots = $state<RequestSlot[]>();
  /** The TV slot chosen in a picker; tvSlot falls back to the first requestable one. */
  chosenTVSlot = $state('');
  /** Titles of targets requested here, keyed by catalog ID, so the list can name them. */
  names = $state<Record<string, string>>({});
  quotaLoaded = $state(false);
  busy = $state('');
  error = $state('');
  notice = $state('');
  overlap = $state<readonly string[]>([]);
  access = $state<RequestAccess>(noRequestAccess);

  private readonly api;
  private readonly etags = new Map<string, string>();
  private readonly keys = new IdempotencyKeys();
  private readonly requests = new AbortController();

  constructor(base: string, private readonly userId: () => string | undefined, private readonly unauthenticated: () => void) {
    this.api = createRequestAPI(base);
  }

  dispose() {
    this.requests.abort();
  }

  /** Own requests only: an approver's list can include other requesters'. */
  private own(items: UserRequest[]) {
    const id = this.userId();
    return items.filter((item) => item.requestedBy === id);
  }

  private fail(cause: unknown, fallback: string) {
    if (this.requests.signal.aborted) return;
    if (cause instanceof APIError && cause.status === 401) {
      this.unauthenticated();
      return;
    }
    const { message, overlap } = requestProblem(cause, fallback);
    this.error = message;
    this.overlap = overlap ?? [];
  }

  private remember(item: UserRequest, etag?: string) {
    if (etag) this.etags.set(item.id, etag);
    const known = this.items.some(({ id }) => id === item.id);
    this.items = known ? this.items.map((prior) => prior.id === item.id ? item : prior) : [item, ...this.items];
  }

  async refreshAll() {
    await Promise.all([this.loadQuota(), this.list(), this.loadSlots('tv')]);
  }

  async loadQuota() {
    if (!this.access.quota) return;
    try {
      const { data } = await settle(this.api.GET('/api/v1/users/me/quota', { signal: this.requests.signal }));
      this.quota = data.tv;
      this.movieQuota = data.movie;
      this.quotaLoaded = true;
    } catch (cause) {
      this.fail(cause, 'Could not load your request quota.');
    }
  }

  /** The TV slot new TV requests use: the chosen one if requestable, else the first (the default when requestable). */
  get tvSlot(): RequestSlot | undefined {
    return this.tvSlots?.find(({ id }) => id === this.chosenTVSlot) ?? this.tvSlots?.[0];
  }

  /** Loads the slots this principal may request a media kind in (listMyRequestSlots). */
  async loadSlots(kind: 'movie' | 'tv') {
    if (kind === 'movie' ? !this.access.discoverMovies : !this.access.create) return;
    try {
      const { data } = await settle(this.api.GET('/api/v1/users/me/request-slots/{kind}', {
        params: { path: { kind } }, signal: this.requests.signal
      }));
      if (kind === 'movie') this.movieSlots = data.items;
      else this.tvSlots = data.items;
    } catch (cause) {
      this.fail(cause, `Could not load the slots you can request ${kind === 'movie' ? 'movies' : 'TV series'} in.`);
    }
  }

  async list(cursor?: string) {
    if (!this.access.list || this.busy) return;
    this.busy = 'list';
    this.error = '';
    try {
      const { data } = await settle(this.api.GET('/api/v1/requests', {
        params: { query: { cursor } }, signal: this.requests.signal
      }));
      const page = this.own(data.items);
      if (cursor) {
        const known = new Set(this.items.map(({ id }) => id));
        this.items = [...this.items, ...page.filter(({ id }) => !known.has(id))];
      } else {
        this.items = page;
      }
      this.nextCursor = data.nextCursor;
      this.loaded = true;
    } catch (cause) {
      this.fail(cause, 'Could not load your requests.');
    } finally {
      this.busy = '';
    }
  }

  /** Reads one request, sending its ETag so an unchanged request costs a 304. */
  private async read(id: string) {
    const known = this.etags.get(id);
    const { data, error, response } = await this.api.GET('/api/v1/requests/{id}', {
      params: { path: { id }, header: known ? { 'If-None-Match': known } : {} }, signal: this.requests.signal
    });
    if (response.status === 304) return { changed: false, etag: known };
    if (!response.ok) throw new APIError(response.status, error as Schema['Problem'] | undefined);
    if (!data) throw new Error('The server returned no data.');
    const etag = response.headers.get('ETag') ?? undefined;
    this.remember(data, etag);
    return { changed: true, etag };
  }

  async refresh(id: string) {
    if (!this.access.refresh || this.busy) return;
    this.busy = `refresh:${id}`;
    this.error = '';
    this.notice = '';
    try {
      const { changed } = await this.read(id);
      this.notice = changed ? 'Request status updated.' : 'Request status is unchanged.';
    } catch (cause) {
      if (cause instanceof APIError && cause.status === 404) this.forget(id);
      this.fail(cause, 'Could not refresh the request.');
    } finally {
      this.busy = '';
    }
  }

  private forget(id: string) {
    this.items = this.items.filter((item) => item.id !== id);
    this.etags.delete(id);
  }

  async withdraw(id: string) {
    if (!this.access.withdraw || this.busy) return false;
    this.busy = `withdraw:${id}`;
    this.error = '';
    this.notice = '';
    this.overlap = [];
    try {
      let etag = this.etags.get(id);
      if (!etag) etag = (await this.read(id)).etag;
      if (!etag) throw new Error('The server did not return the request version.');
      const ifMatch = etag;
      const { data, etag: next } = await this.keys.run(`withdraw:${id}`, ifMatch, (key) => settle(
        this.api.POST('/api/v1/requests/{id}/withdraw', {
          params: { path: { id }, header: { 'Idempotency-Key': key, 'If-Match': ifMatch } }, signal: this.requests.signal
        })));
      this.remember(data, next);
      this.notice = 'Request withdrawn.';
      void this.loadQuota();
      return true;
    } catch (cause) {
      this.fail(cause, 'Could not withdraw the request.');
      if (cause instanceof APIError && cause.status === 404) this.forget(id);
      if (cause instanceof APIError && (cause.status === 412 || cause.status === 409)) {
        this.etags.delete(id);
        try {
          await this.read(id);
        } catch {
          // The error above already explains the failure.
        }
      }
      return false;
    } finally {
      this.busy = '';
    }
  }

  async create(draft: TVRequestDraft) {
    const slot = this.tvSlot;
    if (!this.access.create || this.busy || !slot) return undefined;
    this.busy = 'create';
    this.error = '';
    this.notice = '';
    this.overlap = [];
    const body: RequestSchema['CreateUserRequest'] = {
      target: draft.seasonIds.length ? { entityId: draft.seriesId, childEntityIds: draft.seasonIds } : { entityId: draft.seriesId },
      slotId: slot.id,
      includeSpecials: draft.seasonIds.length ? false : draft.includeSpecials,
      preset: 'all',
      searchOnFulfil: draft.searchOnFulfil
    };
    try {
      const { data, etag } = await this.keys.run('create', body, (key) => settle(this.api.POST('/api/v1/requests', {
        params: { header: { 'Idempotency-Key': key } }, body, signal: this.requests.signal
      })));
      if (data.requestedBy === this.userId()) this.remember(data, etag);
      this.notice = createdMessage(data);
      void this.loadQuota();
      return data;
    } catch (cause) {
      this.fail(cause, 'Could not submit the request.');
      return undefined;
    } finally {
      this.busy = '';
    }
  }

  /**
   * Requests a discovery result by provider id. The outcome goes back to the
   * caller, which shows it beside its own control rather than in `error`.
   */
  async createExternal(target: ExternalTarget, title: string, options: ExternalRequestOptions) {
    if (!this.access.create || this.busy) return undefined;
    const slotId = options.slotId ?? (target.mediaKind === 'tv' ? this.tvSlot?.id : undefined);
    if (!slotId) return { ok: false, message: `Choose a slot for the ${target.mediaKind === 'movie' ? 'movie' : 'series'}.` };
    const action = `create:${target.provider}:${target.mediaKind}:${target.id}`;
    this.busy = action;
    this.error = '';
    this.notice = '';
    this.overlap = [];
    const body: RequestSchema['CreateUserRequest'] = target.mediaKind === 'movie'
      ? { target, slotId, searchOnFulfil: options.searchOnFulfil }
      : {
          target, slotId, preset: 'all',
          includeSpecials: options.includeSpecials ?? false, searchOnFulfil: options.searchOnFulfil
        };
    try {
      const { data, etag } = await this.keys.run(action, body, (key) => settle(this.api.POST('/api/v1/requests', {
        params: { header: { 'Idempotency-Key': key } }, body, signal: this.requests.signal
      })));
      const id = 'itemId' in data.target ? data.target.itemId : 'entityId' in data.target ? data.target.entityId : undefined;
      if (id) this.names[id] = title;
      if (data.requestedBy === this.userId()) this.remember(data, etag);
      void this.loadQuota();
      return { ok: true, message: createdMessage(data) };
    } catch (cause) {
      if (this.requests.signal.aborted) return undefined;
      if (cause instanceof APIError && cause.status === 401) {
        this.unauthenticated();
        return undefined;
      }
      return { ok: false, message: requestProblem(cause, 'Could not submit the request.', target.mediaKind).message };
    } finally {
      this.busy = '';
    }
  }
}
