import createClient from 'openapi-fetch';
import { APIError, reachability, type Schema } from '$lib/api';
import { can, type Role } from '$lib/security/permissions';
import type { components as discoveryComponents, paths as discoveryPaths } from './discovery-schema';
import type { components as quotaComponents, paths as quotaPaths } from './quota-schema';
import type { components as requestComponents, paths as requestPaths } from './requests-schema';

// Types come from the request contracts (api/openapi/p1-requests.yaml,
// p1-request-quotas.yaml, p1-request-discovery.yaml and
// p1-request-policy.yaml), which api/openapi.yaml publishes. Nothing here is
// reachable unless the server advertises the operation in its live OpenAPI
// document, so a server without them shows no request controls.
export type RequestSchema = requestComponents['schemas'];
export type UserRequest = RequestSchema['UserRequest'];
export type KindQuota = quotaComponents['schemas']['KindQuota'];
export type RequestQuotas = quotaComponents['schemas']['RequestQuotas'];
export type DiscoverySchema = discoveryComponents['schemas'];
export type TVDiscoveryResult = DiscoverySchema['TVDiscoveryResult'];
export type TVRequestTarget = DiscoverySchema['TVRequestTarget'];
export type MovieDiscoveryResult = DiscoverySchema['DiscoveryResult'];
export type ExternalTarget = RequestSchema['RequestExternalTarget'];
export type RequestKind = ExternalTarget['mediaKind'];

/** The request operations this client uses, as the contracts define them. */
const operations = {
  createUserRequest: { path: '/api/v1/requests', method: 'post', status: '201' },
  listUserRequests: { path: '/api/v1/requests', method: 'get', status: '200' },
  getUserRequest: { path: '/api/v1/requests/{id}', method: 'get', status: '200' },
  withdrawUserRequest: { path: '/api/v1/requests/{id}/withdraw', method: 'post', status: '200' },
  approveUserRequest: { path: '/api/v1/requests/{id}/approve', method: 'post', status: '200' },
  declineUserRequest: { path: '/api/v1/requests/{id}/decline', method: 'post', status: '200' },
  retryUserRequest: { path: '/api/v1/requests/{id}/retry', method: 'post', status: '200' },
  getMyRequestQuota: { path: '/api/v1/users/me/quota', method: 'get', status: '200' },
  searchRequestableTV: { path: '/api/v1/discover/tv/search', method: 'get', status: '200' },
  getTVRequestTarget: { path: '/api/v1/discover/tv/{tmdbId}/request-target', method: 'get', status: '200' },
  listMovieDiscovery: { path: '/api/v1/discover/lists/movie/{list}', method: 'get', status: '200' },
  // Policy administration (p1-request-policy.yaml).
  getRequestQuotaDefault: { path: '/api/v1/request-quota-defaults/{subject}/{kind}', method: 'get', status: '200' },
  putRequestQuotaDefault: { path: '/api/v1/request-quota-defaults/{subject}/{kind}', method: 'put', status: '200' },
  deleteRequestQuotaDefault: { path: '/api/v1/request-quota-defaults/{subject}/{kind}', method: 'delete', status: '204' },
  getUserQuotaOverride: { path: '/api/v1/users/{id}/quota-overrides/{kind}', method: 'get', status: '200' },
  putUserQuotaOverride: { path: '/api/v1/users/{id}/quota-overrides/{kind}', method: 'put', status: '200' },
  deleteUserQuotaOverride: { path: '/api/v1/users/{id}/quota-overrides/{kind}', method: 'delete', status: '204' },
  getSlotRequestRights: { path: '/api/v1/slot-definitions/{id}/request-rights', method: 'get', status: '200' },
  putSlotRequestRights: { path: '/api/v1/slot-definitions/{id}/request-rights', method: 'put', status: '200' }
} as const;

export type RequestOperation = keyof typeof operations;

type Advertised = { paths?: Record<string, Record<string, { operationId?: string; responses?: Record<string, unknown> }> | undefined> };

export type RequestSupport =
  | { state: 'ready'; operations: ReadonlySet<RequestOperation> }
  | { state: 'unauthenticated' }
  | { state: 'unavailable' };

/**
 * Reads the server's live OpenAPI document, as TVEpisodeSearch does for grabs,
 * and keeps the operations it advertises with the expected ID and success
 * response. Any failure counts as unavailable, so the UI stays hidden.
 */
export async function discoverRequestSupport(base: string, signal?: AbortSignal): Promise<RequestSupport> {
  try {
    const response = await fetch(`${base}/api/v1/openapi.json`, { cache: 'no-store', credentials: 'same-origin', signal });
    if (response.status === 401) return { state: 'unauthenticated' };
    if (!response.ok) return { state: 'unavailable' };
    const spec: Advertised = await response.json();
    const found = new Set<RequestOperation>();
    for (const [name, expected] of Object.entries(operations) as [RequestOperation, (typeof operations)[RequestOperation]][]) {
      const operation = spec.paths?.[expected.path]?.[expected.method];
      if (operation?.operationId === name && operation.responses?.[expected.status]) found.add(name);
    }
    return { state: 'ready', operations: found };
  } catch {
    return { state: 'unavailable' };
  }
}

export type RequestAccess = {
  /** Submit a TV request. Needs create, plus get so the new request's ETag can be refreshed. */
  create: boolean;
  /** List the principal's own requests. */
  list: boolean;
  /** Withdraw a pending or approved request with If-Match. */
  withdraw: boolean;
  /** Refresh one request's status with If-None-Match. */
  refresh: boolean;
  quota: boolean;
  /** Find TV series in TMDb and resolve them to catalog request targets, without library:read. */
  discover: boolean;
  /** Browse TMDb movie lists and request a movie from them. */
  discoverMovies: boolean;
  /** Review other principals' TV requests: list them, and approve or decline pending ones with If-Match. */
  review: boolean;
  /** Queue the stopped fulfilment of an approved request again with If-Match. */
  retry: boolean;
};

export const noRequestAccess: RequestAccess = {
  create: false, list: false, withdraw: false, refresh: false, quota: false, discover: false, discoverMovies: false, review: false, retry: false
};

/** Built-in roles that grant discover:read (internal/app/auth_roles.go). */
const discoverRoles: readonly Role[] = ['owner', 'admin', 'manager', 'member', 'requester', 'viewer'];

/**
 * Discovery is scoped by media kind alone (IAM-062): some assignment of a
 * discovering role must cover the kind, whatever its library groups. The handoff
 * also needs request:create; the server checks it per kind as well.
 */
function canDiscover(principal: Schema['Principal'], kind: RequestKind) {
  return can(principal, 'discover:read') && can(principal, 'request:create') &&
    principal.assignments.some(({ role, kinds }) => discoverRoles.includes(role) && (kinds.length === 0 || kinds.includes(kind)));
}

/** Built-in roles that grant request:approve (internal/app/auth_roles.go, IAM-071). */
const approverRoles: readonly Role[] = ['owner', 'admin', 'manager'];

/**
 * Some assignment of an approving role must cover TV. Library groups still
 * narrow which requests the server lists and lets this principal decide; a
 * request outside them reads as absent (404).
 */
function canApproveTV(principal: Schema['Principal']) {
  return can(principal, 'request:approve') && can(principal, 'request:read') &&
    principal.assignments.some(({ role, kinds }) => approverRoles.includes(role) && (kinds.length === 0 || kinds.includes('tv')));
}

/** Each control needs both the advertised operation and the principal's grant; the server still decides. */
export function requestAccess(support: RequestSupport | undefined, principal: Schema['Principal'] | undefined): RequestAccess {
  if (support?.state !== 'ready' || !principal) return noRequestAccess;
  const has = (operation: RequestOperation) => support.operations.has(operation);
  const read = can(principal, 'request:read');
  return {
    create: has('createUserRequest') && can(principal, 'request:create'),
    list: has('listUserRequests') && read,
    refresh: has('getUserRequest') && read,
    withdraw: has('withdrawUserRequest') && has('getUserRequest') && read && can(principal, 'request:update'),
    quota: has('getMyRequestQuota'),
    // A discovered series is only useful if it can be requested from here.
    discover: has('searchRequestableTV') && has('getTVRequestTarget') && has('createUserRequest') && canDiscover(principal, 'tv'),
    discoverMovies: has('listMovieDiscovery') && has('createUserRequest') && canDiscover(principal, 'movie'),
    review: has('listUserRequests') && has('getUserRequest') && has('approveUserRequest') && has('declineUserRequest') && canApproveTV(principal),
    retry: has('listUserRequests') && has('getUserRequest') && has('retryUserRequest') && canApproveTV(principal)
  };
}

/** Skip discovery for principals that could use none of the request operations. */
export function mayRequest(principal: Schema['Principal'] | undefined) {
  return can(principal, 'request:create') || can(principal, 'request:read') || can(principal, 'request:approve');
}

export function createRequestAPI(base: string) {
  const client = createClient<requestPaths & quotaPaths & discoveryPaths>({ baseUrl: base, credentials: 'same-origin', cache: 'no-store' });
  client.use(reachability);
  return client;
}

/** The built-in TV slot that the first implementation marks as the default for requests (DOM-041). */
export const tvRequestSlotId = 'tv-hd';

/** The built-in movie slot, the default for movie requests (DOM-041). */
export const movieRequestSlotId = 'movie-1080p';

function newKey() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, '0')).join('');
}

/**
 * Keeps an Idempotency-Key for an action until it succeeds or the server
 * rejects it for good, so a retry after a network error, a 5xx or
 * idempotency_in_progress replays the same submission (API-041).
 */
export class IdempotencyKeys {
  private readonly keys = new Map<string, { key: string; body: string }>();

  async run<T>(action: string, body: unknown, task: (key: string) => Promise<T>): Promise<T> {
    const fingerprint = JSON.stringify(body ?? null);
    const prior = this.keys.get(action);
    const key = prior && prior.body === fingerprint ? prior.key : newKey();
    try {
      const result = await task(key);
      this.keys.delete(action);
      return result;
    } catch (cause) {
      if (!(cause instanceof APIError) || cause.status >= 500 || cause.problem?.code === 'idempotency_in_progress') {
        this.keys.set(action, { key, body: fingerprint });
      } else {
        this.keys.delete(action);
      }
      throw cause;
    }
  }
}

export function targetEntity(request: UserRequest) {
  return 'entityId' in request.target ? request.target.entityId : undefined;
}

export function targetSeasons(request: UserRequest): readonly string[] {
  return 'entityId' in request.target ? request.target.childEntityIds ?? [] : [];
}

export const activeStatuses: ReadonlySet<UserRequest['status']> = new Set(['pending', 'approved']);

export const statusLabels: Record<UserRequest['status'], string> = {
  pending: 'Pending approval',
  approved: 'Approved',
  declined: 'Declined',
  withdrawn: 'Withdrawn'
};

export const statusTones: Record<UserRequest['status'], 'good' | 'warn' | undefined> = {
  pending: 'warn',
  approved: 'good',
  declined: undefined,
  withdrawn: undefined
};

type FulfilmentState = RequestSchema['RequestFulfilmentState'];
type FulfilmentReason = RequestSchema['RequestFulfilmentReason'];

export const fulfilmentLabels: Record<FulfilmentState, string> = {
  fulfilled: 'Fulfilled',
  waiting: 'Waiting to be fulfilled',
  blocked: 'Fulfilment blocked',
  stopped: 'Fulfilment stopped'
};

export const fulfilmentTones: Record<FulfilmentState, 'good' | 'warn'> = {
  fulfilled: 'good',
  waiting: 'warn',
  blocked: 'warn',
  stopped: 'warn'
};

export const fulfilmentReasons: Record<FulfilmentReason, string> = {
  queued: 'Queued; not checked yet.',
  metadata_incomplete: 'Waiting for complete series metadata.',
  storage_unavailable: 'Waiting for the library folder to become available.',
  temporary_error: 'A temporary error occurred; it will be checked again.',
  catalog_removed: 'The series or season was removed from the catalog.',
  unsupported_series: 'This series cannot be fulfilled automatically.',
  monitoring_conflict: 'The series already has conflicting monitoring.',
  placement_paused: 'Placement of this series is paused.',
  placement_changed: 'The series moved out of the approved library folder.',
  placement_invalid: 'The series placement is invalid.',
  unsupported_request: 'This request cannot be fulfilled automatically.',
  job_discarded: 'The fulfilment job was discarded. An approver can retry it.',
  job_missing: 'The fulfilment job no longer exists. An approver can retry it.'
};

/** What a request counts against its quota: seasons for TV, movies otherwise. */
export function unitsLabel(request: UserRequest) {
  const noun = request.mediaKind === 'movie' ? 'movie' : 'season';
  return `${request.quotaUnits} ${noun}${request.quotaUnits === 1 ? '' : 's'}`;
}

export function quotaSummary(quota: KindQuota, noun: 'season' | 'movie' = 'season') {
  if (quota.limit === null) return `${quota.used} ${noun}${quota.used === 1 ? '' : 's'} requested in the last ${quota.days} days · no limit`;
  return `${quota.remaining ?? 0} of ${quota.limit} ${noun}${quota.limit === 1 ? '' : 's'} left in a ${quota.days}-day window`;
}

/** The longest decline reason the server stores (DeclineRequest.declineReason). */
export const declineReasonLimit = 512;

/** A pending request awaits a decision; an approved one whose fulfilment stopped needs a retry. */
export function needsReview(request: UserRequest) {
  return request.status === 'pending' || (request.status === 'approved' && request.fulfilment?.state === 'stopped');
}

/** Turns a request contract problem into the requester's feedback. */
export function requestProblem(cause: unknown, fallback: string, kind: RequestKind = 'tv'): { message: string; overlap?: readonly string[] } {
  if (!(cause instanceof APIError)) return { message: cause instanceof Error ? cause.message : fallback };
  // Request problem codes and fields are not in the first-live Problem schema.
  type Extra = Partial<Pick<RequestSchema['QuotaExceeded'], 'limit' | 'used' | 'remaining' | 'resetsAt'>> &
    Partial<Pick<RequestSchema['RequestOverlap'], 'requestIds'>> &
    { candidates?: readonly { title: string; year?: number }[] };
  const movie = kind === 'movie';
  const problem = cause.problem as (Omit<Schema['Problem'], 'code'> & { code?: string } & Extra) | undefined;
  switch (problem?.code) {
    case 'quota_exceeded': {
      const resets = problem.resetsAt ? ` More become available ${new Date(problem.resetsAt).toLocaleString()}.` :
        ' Waiting will not make this request fit.';
      return { message: `This request exceeds your ${movie ? 'movie' : 'TV'} quota: ${problem.used ?? 0} of ${problem.limit ?? 0} ${movie ? 'movies' : 'seasons'} used, ${problem.remaining ?? 0} left.${resets}` };
    }
    case 'request_overlap':
      return {
        message: movie ? 'You already have a pending or approved request for this movie.' :
          'You already have a pending or approved request for some of these seasons.',
        overlap: problem.requestIds ?? []
      };
    case 'slot_not_requestable':
      return { message: movie ? 'Your role cannot request movies in this quality slot. Ask an administrator.' :
        'Your role cannot request TV series on this server.' };
    case 'request_excluded':
      return { message: 'This title is excluded from requests. Ask an administrator.' };
    case 'already_in_library':
      return { message: 'This movie is already in the library and monitored.' };
    case 'metadata_selection_required': {
      const names = (problem.candidates ?? []).map(({ title, year }) => year ? `${title} (${year})` : title).join(', ');
      return { message: `TMDb matches more than one TheTVDB series${names ? `: ${names}` : ''}. Ask an administrator to add the right one to the TV library, then check it again.` };
    }
    case 'provider_unavailable':
      return { message: 'The metadata provider is unavailable. Try again later.' };
    case 'precondition_failed':
      return { message: 'This request changed since it was loaded. Review its current status and try again.' };
    case 'precondition_required':
      return { message: 'The request version was missing. Reload the request and try again.' };
    case 'idempotency_in_progress':
      return { message: 'The previous attempt is still being processed. Try again in a moment.' };
  }
  if (cause.status === 403) return { message: 'You do not have permission to do that.' };
  if (cause.status === 404) {
    return { message: movie ? 'This movie or the movie request slot is not available to you.' : 'The request or series is no longer available to you.' };
  }
  return { message: cause.message || fallback };
}
