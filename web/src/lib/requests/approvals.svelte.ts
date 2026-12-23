import { APIError, type Schema } from '$lib/api';
import {
  IdempotencyKeys,
  createRequestAPI,
  declineReasonLimit,
  noRequestAccess,
  requestProblem,
  type RequestAccess,
  type RequestSchema,
  type UserRequest
} from './requests';

type Result<T> = { data?: T; error?: unknown; response: Response };

export type ReviewAction = 'approve' | 'decline' | 'retry';

const done: Record<ReviewAction, string> = {
  approve: 'Request approved.',
  decline: 'Request declined.',
  retry: 'Fulfilment queued again.'
};

const failed: Record<ReviewAction, string> = {
  approve: 'Could not approve the request.',
  decline: 'Could not decline the request.',
  retry: 'Could not retry the fulfilment.'
};

/**
 * The requests an approver can act on: other principals' pending requests and
 * approved requests whose fulfilment stopped. The server scopes the list by
 * kind and library group; this only narrows it to the actionable ones and keeps
 * a request it acted on in view so the result stays visible. Every write sends
 * the request's ETag in If-Match and an Idempotency-Key kept until the server
 * answers for good.
 */
export class ApprovalQueue {
  items = $state<UserRequest[]>([]);
  nextCursor = $state<string | null>(null);
  loaded = $state(false);
  busy = $state('');
  error = $state('');
  notice = $state('');
  access = $state<RequestAccess>(noRequestAccess);

  private readonly api;
  private readonly etags = new Map<string, string>();
  private readonly keys = new IdempotencyKeys();
  private readonly requests = new AbortController();

  constructor(base: string, private readonly unauthenticated: () => void, private readonly changed: () => void = () => {}) {
    this.api = createRequestAPI(base);
  }

  get enabled() {
    return this.access.review || this.access.retry;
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
    this.error = requestProblem(cause, fallback).message;
  }

  private actionable(items: UserRequest[]) {
    return items.filter((item) => (this.access.review && item.status === 'pending') ||
      (this.access.retry && item.status === 'approved' && item.fulfilment?.state === 'stopped'));
  }

  private remember(item: UserRequest, etag?: string) {
    if (etag) this.etags.set(item.id, etag);
    this.items = this.items.map((prior) => prior.id === item.id ? item : prior);
  }

  private forget(id: string) {
    this.items = this.items.filter((item) => item.id !== id);
    this.etags.delete(id);
  }

  async list(cursor?: string) {
    if (!this.enabled || this.busy) return;
    this.busy = 'list';
    this.error = '';
    if (!cursor) this.notice = '';
    try {
      const { data, error, response }: Result<RequestSchema['RequestPage']> = await this.api.GET('/api/v1/requests', {
        params: { query: { cursor } }, signal: this.requests.signal
      });
      if (!response.ok) throw new APIError(response.status, error as Schema['Problem'] | undefined);
      if (!data) throw new Error('The server returned no data.');
      const page = this.actionable(data.items);
      if (cursor) {
        const known = new Set(this.items.map(({ id }) => id));
        this.items = [...this.items, ...page.filter(({ id }) => !known.has(id))];
      } else {
        this.items = page;
        this.etags.clear();
      }
      this.nextCursor = data.nextCursor;
      this.loaded = true;
    } catch (cause) {
      this.fail(cause, 'Could not load the requests to review.');
    } finally {
      this.busy = '';
    }
  }

  /** Reads one request and its ETag. A 404 means it is gone or now outside this principal's scope. */
  private async read(id: string) {
    const { data, error, response } = await this.api.GET('/api/v1/requests/{id}', {
      params: { path: { id }, header: {} }, signal: this.requests.signal
    });
    if (!response.ok) throw new APIError(response.status, error as Schema['Problem'] | undefined);
    if (!data) throw new Error('The server returned no data.');
    const etag = response.headers.get('ETag') ?? undefined;
    this.remember(data, etag);
    return etag;
  }

  private post(action: ReviewAction, id: string, key: string, ifMatch: string, reason: string) {
    const params = { path: { id }, header: { 'Idempotency-Key': key, 'If-Match': ifMatch } };
    const signal = this.requests.signal;
    switch (action) {
      case 'approve':
        return this.api.POST('/api/v1/requests/{id}/approve', { params, body: {}, signal });
      case 'decline':
        return this.api.POST('/api/v1/requests/{id}/decline', { params, body: reason ? { declineReason: reason } : {}, signal });
      case 'retry':
        return this.api.POST('/api/v1/requests/{id}/retry', { params, signal });
    }
  }

  /** Approves, declines or retries one request; returns whether the server accepted it. */
  async act(action: ReviewAction, id: string, declineReason = '') {
    const allowed = action === 'retry' ? this.access.retry : this.access.review;
    if (!allowed || this.busy) return false;
    const reason = declineReason.trim();
    if (action === 'decline' && reason.length > declineReasonLimit) {
      this.error = `A decline reason can be at most ${declineReasonLimit} characters.`;
      return false;
    }
    this.busy = `${action}:${id}`;
    this.error = '';
    this.notice = '';
    try {
      let etag = this.etags.get(id);
      if (!etag) etag = await this.read(id);
      if (!etag) throw new Error('The server did not return the request version.');
      const ifMatch = etag;
      const { data, response } = await this.keys.run(`${action}:${id}`, { ifMatch, reason }, async (key) => {
        const { data, error, response } = await this.post(action, id, key, ifMatch, reason);
        if (!response.ok) throw new APIError(response.status, error as Schema['Problem'] | undefined);
        if (!data) throw new Error('The server returned no data.');
        return { data, response };
      });
      this.remember(data, response.headers.get('ETag') ?? undefined);
      this.notice = action === 'approve' && data.status === 'approved' && !data.fulfilledAt ?
        'Request approved; it will be fulfilled when the library is ready.' : done[action];
      this.changed();
      return true;
    } catch (cause) {
      this.fail(cause, failed[action]);
      if (cause instanceof APIError && cause.status === 404) {
        this.forget(id);
      } else if (cause instanceof APIError && [409, 412, 428].includes(cause.status) && cause.problem?.code !== 'idempotency_in_progress') {
        // Show what the request is now; a stale ETag is never reused.
        this.etags.delete(id);
        try {
          await this.read(id);
        } catch (reread) {
          if (reread instanceof APIError && reread.status === 404) this.forget(id);
        }
      }
      return false;
    } finally {
      this.busy = '';
    }
  }
}
