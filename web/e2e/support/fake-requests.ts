import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import type { Page, Route } from '@playwright/test';
import type { DiscoverySchema, KindQuota, RequestQuotas, RequestSchema, RequestSlot, UserRequest } from '../../src/lib/requests/requests';
import { repo } from './stack';

// A contract-shaped stand-in for the request API (the request, quota and
// discovery operations of api/openapi/first-live.yaml), for browser tests that need states the real
// server cannot reach quickly. It replaces every request operation the server
// advertises with its own subset and routes those paths. Responses are typed
// with the generated request types.

/** Whether a path belongs to the request contract (requests, quotas, policy, discovery). */
export const isRequestPath = (pathname: string) =>
  /\/api\/v1\/(requests(\/|$)|users\/(me|[^/]+)\/quota$|users\/me\/request-slots\/|discover\/|request-quota-defaults\/|users\/[^/]+\/quota-overrides\/|slot-definitions\/[^/]+\/request-rights$)/
    .test(pathname);

const advertised = {
  '/api/v1/requests': {
    get: { operationId: 'listUserRequests', responses: { 200: {} } },
    post: { operationId: 'createUserRequest', responses: { 201: {} } }
  },
  '/api/v1/requests/{id}': { get: { operationId: 'getUserRequest', responses: { 200: {}, 304: {} } } },
  '/api/v1/requests/{id}/withdraw': { post: { operationId: 'withdrawUserRequest', responses: { 200: {} } } },
  '/api/v1/users/me/quota': { get: { operationId: 'getMyRequestQuota', responses: { 200: {} } } },
  '/api/v1/users/me/request-slots/{kind}': { get: { operationId: 'listMyRequestSlots', responses: { 200: {} } } }
} as const;

/** Advertised only when `discovery` is set, so other specs see no discovery panels. */
const discoveryAdvertised = {
  '/api/v1/discover/tv/search': { get: { operationId: 'searchRequestableTV', responses: { 200: {} } } },
  '/api/v1/discover/tv/{tmdbId}/request-target': { get: { operationId: 'getTVRequestTarget', responses: { 200: {} } } },
  '/api/v1/discover/lists/movie/{list}': { get: { operationId: 'listMovieDiscovery', responses: { 200: {} } } }
} as const;

/** TMDb answers for the discovery routes; every TV match is outside the catalog. */
type Discovery = { tv: DiscoverySchema['TVDiscoveryResult'][]; movies: DiscoverySchema['DiscoveryResult'][] };

/** Fails if an operation this fake advertises is not in the request contract at that path. */
export async function assertAdvertisedMatchesDrafts() {
  const drafts = await readFile(join(repo, 'api/openapi/first-live.yaml'), 'utf8');
  for (const [path, methods] of Object.entries({ ...advertised, ...discoveryAdvertised })) {
    const start = drafts.indexOf(`\n  ${path}:\n`);
    if (start < 0) throw new Error(`${path} is not in the request contract`);
    const next = drafts.slice(start + 1).search(/\n {2}\/api\/|\n[a-z]/);
    const block = drafts.slice(start, next < 0 ? undefined : start + 1 + next);
    for (const [method, { operationId }] of Object.entries(methods)) {
      if (!new RegExp(`\\n {4}${method}:[\\s\\S]*?operationId: ${operationId}\\b`).test(block)) {
        throw new Error(`${method.toUpperCase()} ${path} is not ${operationId} in the request contract`);
      }
    }
  }
}

type Problem = { status: number; code: string; detail: string; extra?: Record<string, unknown>; headers?: Record<string, string> };

export class FakeRequests {
  readonly requests: UserRequest[] = [];
  /** Every request that reached a faked path, as `METHOD path`. */
  readonly calls: string[] = [];
  readonly createKeys: string[] = [];
  readonly withdrawals: { key: string; ifMatch: string }[] = [];
  quota: KindQuota = { limit: 3, days: 7, used: 0, remaining: 3, resetsAt: null };
  /** Bumps a request's version behind the browser's back before its next withdrawal. */
  staleBeforeWithdraw = new Set<string>();
  /** Replies once with this problem to the next create. */
  failNextCreate?: Problem;
  discovery?: Discovery;
  /** Set to report a movie quota too. */
  movieQuota?: KindQuota;
  /** The movie slots the principal may request in, default first. */
  movieSlots: RequestSlot[] = [
    { id: 'movie-1080p', name: '1080p', default: true, autoApprove: false },
    { id: 'movie-2160p', name: '2160p', default: false, autoApprove: false }
  ];
  /** The TV slots the principal may request in, default first. */
  tvSlots: RequestSlot[] = [
    { id: 'tv-hd', name: 'HD', default: true, autoApprove: false },
    { id: 'tv-uhd', name: 'UHD', default: false, autoApprove: false }
  ];
  /** The bodies of accepted and refused creates. */
  readonly createBodies: RequestSchema['CreateUserRequest'][] = [];
  private readonly versions = new Map<string, number>();
  private readonly receipts = new Map<string, { body: string; response: UserRequest; etag: string }>();
  private nextId = 700;

  constructor(public userId: string, private readonly seasons: (seriesId: string) => { id: string; number: number }[]) {}

  async install(page: Page) {
    await page.route('**/api/v1/openapi.json', async (route) => {
      const response = await route.fetch();
      const spec = await response.json();
      const published = Object.entries(spec.paths as Record<string, unknown>).filter(([path]) => !isRequestPath(path));
      await route.fulfill({ response, json: {
        ...spec, paths: { ...Object.fromEntries(published), ...advertised, ...(this.discovery ? discoveryAdvertised : {}) }
      } });
    });
    await page.route((url) => url.pathname.endsWith('/api/v1/users/me/quota') || /\/api\/v1\/requests(\/|$)/.test(url.pathname),
      (route) => this.handle(route));
    await page.route((url) => /\/api\/v1\/users\/me\/request-slots\/(movie|tv)$/.test(url.pathname), (route) => {
      const path = new URL(route.request().url()).pathname.replace(/^.*(\/api\/v1\/)/, '$1');
      this.calls.push(`GET ${path}`);
      const items = path.endsWith('/movie') ? this.movieSlots : this.tvSlots;
      return route.fulfill({ json: { items } satisfies RequestSchema['RequestSlotList'] });
    });
    if (this.discovery) {
      await page.route((url) => url.pathname.includes('/api/v1/discover/'), (route) => this.discover(route));
    }
  }

  private discover(route: Route) {
    const path = new URL(route.request().url()).pathname.replace(/^.*(\/api\/v1\/)/, '$1');
    this.calls.push(`${route.request().method()} ${path}`);
    const { tv, movies } = this.discovery!;
    if (path === '/api/v1/discover/tv/search') {
      const body: DiscoverySchema['TVDiscoveryResults'] = { results: tv };
      return route.fulfill({ json: body });
    }
    const target = path.match(/^\/api\/v1\/discover\/tv\/(\d+)\/request-target$/);
    if (target) {
      const slotId = new URL(route.request().url()).searchParams.get('slotId') ?? '';
      const body: DiscoverySchema['TVRequestTarget'] = this.tvSlots.some(({ id }) => id === slotId)
        ? { tmdbId: target[1]!, slotId, status: 'not_in_catalog' }
        : { tmdbId: target[1]!, slotId, status: 'slot_not_requestable' };
      return route.fulfill({ json: body });
    }
    if (path.startsWith('/api/v1/discover/lists/movie/')) {
      const body: DiscoverySchema['DiscoveryPage'] = { page: 1, totalPages: 1, libraryStatus: 'withheld', results: movies };
      return route.fulfill({ json: body });
    }
    return this.problem(route, { status: 404, code: 'not_found', detail: 'Not found.' });
  }

  private etag(id: string) {
    return `"r${id}v${this.versions.get(id) ?? 1}"`;
  }

  private bump(request: UserRequest) {
    this.versions.set(request.id, (this.versions.get(request.id) ?? 1) + 1);
  }

  private problem(route: Route, { status, code, detail, extra, headers }: Problem) {
    const body: RequestSchema['PlainProblem'] | Record<string, unknown> = {
      type: `https://bonnyread.dev/problems/${code}`, title: code, status, detail, instance: new URL(route.request().url()).pathname, code, ...extra
    };
    return route.fulfill({ status, headers: { 'Content-Type': 'application/problem+json', ...headers }, body: JSON.stringify(body) });
  }

  private units(request: Pick<UserRequest, 'target' | 'includeSpecials'>) {
    if (!('entityId' in request.target)) return 0;
    const children = request.target.childEntityIds ?? [];
    if (children.length) return children.length;
    return this.seasons(request.target.entityId).filter(({ number }) => number !== 0 || request.includeSpecials).length;
  }

  private covered(request: Pick<UserRequest, 'target' | 'includeSpecials'>) {
    if (!('entityId' in request.target)) return { whole: false, ids: new Set<string>() };
    const children = request.target.childEntityIds ?? [];
    if (children.length) return { whole: false, ids: new Set(children) };
    return { whole: true, ids: new Set(this.seasons(request.target.entityId)
      .filter(({ number }) => number !== 0 || request.includeSpecials).map(({ id }) => id)) };
  }

  private async handle(route: Route) {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace(/^.*(\/api\/v1\/)/, '$1');
    this.calls.push(`${request.method()} ${path}`);
    if (path === '/api/v1/users/me/quota') {
      const body: RequestQuotas = { tv: this.quota, ...(this.movieQuota ? { movie: this.movieQuota } : {}) };
      return route.fulfill({ json: body });
    }
    if (path === '/api/v1/requests' && request.method() === 'GET') {
      const page: RequestSchema['RequestPage'] = { items: [...this.requests].reverse(), nextCursor: null };
      return route.fulfill({ json: page });
    }
    if (path === '/api/v1/requests' && request.method() === 'POST') return this.create(route);
    const match = path.match(/^\/api\/v1\/requests\/(\d+)(\/withdraw)?$/);
    const found = match && this.requests.find(({ id }) => id === match[1]);
    if (!match || !found) return this.problem(route, { status: 404, code: 'not_found', detail: 'Request not found.' });
    if (!match[2] && request.method() === 'GET') {
      const etag = this.etag(found.id);
      if (request.headers()['if-none-match'] === etag) return route.fulfill({ status: 304, headers: { ETag: etag } });
      return route.fulfill({ headers: { ETag: etag }, json: found });
    }
    if (match[2] && request.method() === 'POST') return this.withdraw(route, found);
    return this.problem(route, { status: 405, code: 'method_not_allowed', detail: 'Method not allowed.' });
  }

  private async create(route: Route) {
    const request = route.request();
    const key = request.headers()['idempotency-key'];
    if (!key) return this.problem(route, { status: 400, code: 'validation_failed', detail: 'Idempotency-Key is required.' });
    this.createKeys.push(key);
    const raw = request.postData() ?? '';
    const body: RequestSchema['CreateUserRequest'] = JSON.parse(raw);
    const prior = this.receipts.get(key);
    if (prior) {
      if (prior.body !== raw) return this.problem(route, { status: 422, code: 'idempotency_key_reused', detail: 'Different body.' });
      return route.fulfill({ status: 201, headers: { ETag: prior.etag, 'Idempotent-Replayed': 'true' }, json: prior.response });
    }
    if (this.failNextCreate) {
      const failure = this.failNextCreate;
      this.failNextCreate = undefined;
      return this.problem(route, failure);
    }
    this.createBodies.push(body);
    if ('provider' in body.target) return this.createExternal(route, key, raw, body, body.target);
    if (body.preset !== 'all' || typeof body.searchOnFulfil !== 'boolean' || !('entityId' in body.target) || !this.tvSlots.some(({ id }) => id === body.slotId)) {
      return this.problem(route, { status: 422, code: 'validation_failed', detail: 'Only complete TV series and seasons can be requested.' });
    }
    const candidate = { target: body.target, includeSpecials: body.includeSpecials ?? false };
    const mine = this.covered(candidate);
    const entityId = body.target.entityId;
    const overlap = this.requests.filter((existing) => {
      if (existing.status !== 'pending' && existing.status !== 'approved') return false;
      if (!('entityId' in existing.target) || existing.target.entityId !== entityId) return false;
      const theirs = this.covered(existing);
      return (theirs.whole && mine.whole) || [...mine.ids].some((id) => theirs.ids.has(id));
    }).map(({ id }) => id).sort((a, b) => Number(a) - Number(b));
    if (overlap.length) {
      const extra: Partial<RequestSchema['RequestOverlap']> = { requestIds: overlap };
      return this.problem(route, { status: 409, code: 'request_overlap', detail: 'Overlapping request.', extra });
    }
    const units = this.units(candidate);
    if (this.quota.remaining !== null && units > this.quota.remaining) {
      const extra: Partial<RequestSchema['QuotaExceeded']> = {
        limit: this.quota.limit ?? 0, used: this.quota.used, remaining: this.quota.remaining, resetsAt: this.quota.resetsAt
      };
      return this.problem(route, { status: 403, code: 'quota_exceeded', detail: 'Quota exceeded.', extra });
    }
    const created: UserRequest = {
      id: String(this.nextId++), requestedBy: this.userId, target: body.target, slotId: body.slotId, mediaKind: 'tv',
      includeSpecials: candidate.includeSpecials, status: 'pending', quotaUnits: units, createdAt: '2026-12-22T10:00:00Z',
      preset: 'all', searchOnFulfil: body.searchOnFulfil
    };
    this.requests.push(created);
    this.quota = { ...this.quota, used: this.quota.used + units, remaining: this.quota.remaining === null ? null : this.quota.remaining - units,
      resetsAt: '2026-12-29T10:00:00Z' };
    const etag = this.etag(created.id);
    this.receipts.set(key, { body: raw, response: created, etag });
    return route.fulfill({ status: 201, headers: { ETag: etag, Location: `/api/v1/requests/${created.id}` }, json: created });
  }

  /** A provider target becomes a catalog target whose ID is derived from the provider's. */
  private createExternal(route: Route, key: string, raw: string, body: RequestSchema['CreateUserRequest'],
    target: RequestSchema['RequestExternalTarget']) {
    const movie = target.mediaKind === 'movie';
    const valid = movie
      ? this.movieSlots.some(({ id }) => id === body.slotId) && body.preset === undefined && body.includeSpecials === undefined
      : this.tvSlots.some(({ id }) => id === body.slotId) && body.preset === 'all' && typeof body.searchOnFulfil === 'boolean';
    if (!valid) return this.problem(route, { status: 422, code: 'validation_failed', detail: 'Invalid provider request.' });
    const created: UserRequest = {
      id: String(this.nextId++), requestedBy: this.userId, target: movie ? { itemId: `9${target.id}` } : { entityId: `9${target.id}` },
      slotId: body.slotId, mediaKind: target.mediaKind, includeSpecials: body.includeSpecials ?? false, status: 'pending', quotaUnits: 1,
      createdAt: '2026-12-22T10:00:00Z', searchOnFulfil: body.searchOnFulfil ?? true, ...(movie ? {} : { preset: 'all' as const })
    };
    this.requests.push(created);
    const etag = this.etag(created.id);
    this.receipts.set(key, { body: raw, response: created, etag });
    return route.fulfill({ status: 201, headers: { ETag: etag, Location: `/api/v1/requests/${created.id}` }, json: created });
  }

  private async withdraw(route: Route, found: UserRequest) {
    const headers = route.request().headers();
    const key = headers['idempotency-key'];
    const ifMatch = headers['if-match'];
    if (!key) return this.problem(route, { status: 400, code: 'validation_failed', detail: 'Idempotency-Key is required.' });
    if (!ifMatch) return this.problem(route, { status: 428, code: 'precondition_required', detail: 'If-Match is required.' });
    if (this.staleBeforeWithdraw.delete(found.id)) {
      this.bump(found);
    }
    this.withdrawals.push({ key, ifMatch });
    if (ifMatch !== this.etag(found.id)) {
      return this.problem(route, { status: 412, code: 'precondition_failed', detail: 'Stale version.', headers: { ETag: this.etag(found.id) } });
    }
    if (found.status !== 'pending' && found.status !== 'approved') {
      return this.problem(route, { status: 409, code: 'conflict', detail: 'Not withdrawable.' });
    }
    Object.assign(found, { status: 'withdrawn', withdrawnBy: this.userId, withdrawnAt: '2026-12-22T11:00:00Z' } satisfies Partial<UserRequest>);
    delete found.fulfilment;
    this.bump(found);
    this.quota = { ...this.quota, used: this.quota.used - found.quotaUnits,
      remaining: this.quota.remaining === null ? null : this.quota.remaining + found.quotaUnits };
    return route.fulfill({ headers: { ETag: this.etag(found.id) }, json: found });
  }

  /** Simulates the server approving a request and its fulfilment progressing. */
  approve(id: string, fulfilment: RequestSchema['RequestFulfilment'], fulfilledAt?: string) {
    const found = this.requests.find((request) => request.id === id);
    if (!found) throw new Error(`no request ${id}`);
    Object.assign(found, { status: 'approved', decidedBy: 'approver', decidedAt: '2026-12-22T10:30:00Z', fulfilment, fulfilledAt });
    if (!fulfilledAt) delete found.fulfilledAt;
    this.bump(found);
  }
}
