import createClient from 'openapi-fetch';
import { APIError, reachability, type Schema } from '$lib/api';
import { can } from '$lib/security/permissions';
import type { components, paths } from '$lib/schema';

// Types come from the API contract (api/openapi/first-live.yaml, published as
// api/openapi.yaml). As with requests, nothing here is reachable unless
// the server advertises the operation in its live OpenAPI document.
export type IssueSchema = components['schemas'];
export type Issue = IssueSchema['Issue'];
export type IssueComment = IssueSchema['IssueComment'];
export type IssueKind = IssueSchema['IssueKind'];
export type IssueStatus = IssueSchema['IssueStatus'];
/** A season of a series and its episodes, by catalog ID, as the report form offers them. */
export type IssueSeason = { id: string; label: string; episodes: { id: string; label: string }[] };

const operations = {
  createIssue: { path: '/api/v1/issues', method: 'post', status: '201' },
  listIssues: { path: '/api/v1/issues', method: 'get', status: '200' },
  getIssue: { path: '/api/v1/issues/{id}', method: 'get', status: '200' },
  listIssueComments: { path: '/api/v1/issues/{id}/comments', method: 'get', status: '200' },
  createIssueComment: { path: '/api/v1/issues/{id}/comments', method: 'post', status: '201' },
  resolveIssue: { path: '/api/v1/issues/{id}/resolve', method: 'post', status: '200' },
  reopenIssue: { path: '/api/v1/issues/{id}/reopen', method: 'post', status: '200' }
} as const;

export type IssueOperation = keyof typeof operations;

type Advertised = { paths?: Record<string, Record<string, { operationId?: string; responses?: Record<string, unknown> }> | undefined> };

export type IssueSupport =
  | { state: 'ready'; operations: ReadonlySet<IssueOperation> }
  | { state: 'unauthenticated' }
  | { state: 'unavailable' };

/** Keeps the advertised issue operations. Any failure counts as unavailable, so the UI stays hidden. */
export async function discoverIssueSupport(base: string, signal?: AbortSignal): Promise<IssueSupport> {
  try {
    const response = await fetch(`${base}/api/v1/openapi.json`, { cache: 'no-store', credentials: 'same-origin', signal });
    if (response.status === 401) return { state: 'unauthenticated' };
    if (!response.ok) return { state: 'unavailable' };
    const spec: Advertised = await response.json();
    const found = new Set<IssueOperation>();
    for (const [name, expected] of Object.entries(operations) as [IssueOperation, (typeof operations)[IssueOperation]][]) {
      const operation = spec.paths?.[expected.path]?.[expected.method];
      if (operation?.operationId === name && operation.responses?.[expected.status]) found.add(name);
    }
    return { state: 'ready', operations: found };
  } catch {
    return { state: 'unavailable' };
  }
}

export type IssueAccess = {
  list: boolean;
  /** Read one issue and its comments. */
  read: boolean;
  comment: boolean;
  report: boolean;
  resolve: boolean;
  reopen: boolean;
};

export const noIssueAccess: IssueAccess = {
  list: false, read: false, comment: false, report: false, resolve: false, reopen: false
};

/** Each control needs both the advertised operation and the principal's grant; the server still decides. */
export function issueAccess(support: IssueSupport | undefined, principal: Schema['Principal'] | undefined): IssueAccess {
  if (support?.state !== 'ready' || !principal) return noIssueAccess;
  const has = (operation: IssueOperation) => support.operations.has(operation);
  const read = can(principal, 'issue:read');
  const update = can(principal, 'issue:update');
  return {
    list: has('listIssues') && read,
    read: has('getIssue') && has('listIssueComments') && read,
    comment: has('createIssueComment') && read,
    report: has('createIssue') && can(principal, 'issue:create'),
    resolve: has('resolveIssue') && update,
    reopen: has('reopenIssue') && update
  };
}

export function createIssueAPI(base: string) {
  const client = createClient<paths>({ baseUrl: base, credentials: 'same-origin', cache: 'no-store' });
  client.use(reachability);
  return client;
}

/** The longest report or comment the server stores. */
export const issueMessageLimit = 4000;

export const kindLabels: Record<IssueKind, string> = {
  video: 'Video', audio: 'Audio', subtitles: 'Subtitles', other: 'Other'
};

export const statusLabels: Record<IssueStatus, string> = { open: 'Open', resolved: 'Resolved' };

export const statusTones: Record<IssueStatus, 'good' | 'warn'> = { open: 'warn', resolved: 'good' };

export function placeLabel(issue: Issue) {
  return [
    issue.seasonNumber === undefined ? '' : `Season ${issue.seasonNumber}`,
    issue.episodeNumber === undefined ? '' : `Episode ${issue.episodeNumber}`
  ].filter(Boolean).join(' · ');
}

export function userLabel(id: string, name?: string) {
  return name || (id ? `user ${id}` : 'a deleted user');
}

export function issueProblem(cause: unknown, fallback: string) {
  if (!(cause instanceof APIError)) return cause instanceof Error ? cause.message : fallback;
  if (cause.status === 403) return 'You do not have permission to do that.';
  if (cause.status === 404) return 'The issue or title is not available to you.';
  return cause.message || fallback;
}
