import createClient, { type Middleware } from 'openapi-fetch';
import { connectivity, gatewayFailure, OfflineError, safeMethod } from './connectivity.svelte';
import type { components, paths } from './schema';

export type Schema = components['schemas'];

/**
 * API-103: reports reachability from every response and refuses mutations
 * while the server is unreachable. They are never queued.
 */
export const reachability: Middleware = {
  onRequest({ request }) {
    if (connectivity.offline && !safeMethod(request.method)) throw new OfflineError();
  },
  onResponse({ response }) {
    if (gatewayFailure(response)) connectivity.reportFailure();
    else connectivity.reportReachable();
  },
  onError({ error }) {
    if (!(error instanceof DOMException && error.name === 'AbortError')) connectivity.reportFailure();
  }
};

export function createAPI(base: string) {
  connectivity.configure(base);
  const client = createClient<paths>({
    baseUrl: base,
    credentials: 'same-origin',
    cache: 'no-store'
  });
  client.use(reachability);
  return client;
}

/** A failure that means the server did not answer, not that it refused. */
export function unreachable(error: unknown) {
  return error instanceof TypeError || error instanceof OfflineError ||
    (error instanceof APIError && (error.status === 502 || error.status === 504));
}

export class APIError extends Error {
  constructor(readonly status: number, readonly problem?: Schema['Problem']) {
    super(problem?.detail || problem?.title || `Request failed (HTTP ${status}).`);
  }
}

type Result<T> = { data?: T; error?: Schema['Problem']; response: Response };

export async function request<T>(pending: Promise<Result<T>>): Promise<T | undefined> {
  const { data, error, response } = await pending;
  if (!response.ok) throw new APIError(response.status, error);
  return data;
}

export async function read<T>(pending: Promise<Result<T>>): Promise<T> {
  const data = await request(pending);
  if (data === undefined) throw new Error('The server returned no data.');
  return data;
}

export async function readPages<T>(
  page: (cursor?: string) => Promise<{ items: T[]; nextCursor: string | null }>
): Promise<T[]> {
  const items: T[] = [];
  const seen = new Set<string>();
  let cursor: string | undefined;
  do {
    const next = await page(cursor);
    items.push(...next.items);
    cursor = next.nextCursor ?? undefined;
    if (cursor && seen.has(cursor)) throw new Error('The server repeated a pagination cursor.');
    if (cursor) seen.add(cursor);
  } while (cursor);
  return items;
}

export function describe(error: unknown) {
  return error instanceof Error ? error.message : 'The request could not be completed.';
}

/**
 * Opens the OIDC provider's end-session URL that a logout returned, so the
 * provider session ends too (IAM-038). Returns whether it navigated away.
 */
export function followProviderLogout(result: { endSessionUrl?: string } | undefined): boolean {
  const url = result?.endSessionUrl;
  if (!url || !/^https?:\/\//i.test(url)) return false;
  window.location.assign(url);
  return true;
}
