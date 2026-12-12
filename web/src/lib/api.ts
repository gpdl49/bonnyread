import createClient from 'openapi-fetch';
import type { components, paths } from './schema';

export type Schema = components['schemas'];

export function createAPI(base: string) {
  return createClient<paths>({
    baseUrl: base,
    credentials: 'same-origin',
    cache: 'no-store'
  });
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
