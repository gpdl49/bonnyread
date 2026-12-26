import { readFile } from 'node:fs/promises';
import { join } from 'node:path';
import type { Page, Route } from '@playwright/test';
import type { Schema } from '../../src/lib/api';
import type { Issue, IssueComment, IssueSchema } from '../../src/lib/issues/issues';
import { repo } from './stack';

// A contract-shaped stand-in for the issue API (api/openapi/first-live.yaml), for
// browser tests that need library titles without building a library. It
// advertises every issue operation and routes their paths. Responses are typed
// with the generated issue types.

const advertised = {
  '/api/v1/issues': {
    get: { operationId: 'listIssues', responses: { 200: {} } },
    post: { operationId: 'createIssue', responses: { 201: {} } }
  },
  '/api/v1/issues/{id}': { get: { operationId: 'getIssue', responses: { 200: {} } } },
  '/api/v1/issues/{id}/comments': {
    get: { operationId: 'listIssueComments', responses: { 200: {} } },
    post: { operationId: 'createIssueComment', responses: { 201: {} } }
  },
  '/api/v1/issues/{id}/resolve': { post: { operationId: 'resolveIssue', responses: { 200: {} } } },
  '/api/v1/issues/{id}/reopen': { post: { operationId: 'reopenIssue', responses: { 200: {} } } }
} as const;

/** Fails if an operation this fake advertises is not in the issue contract at that path. */
export async function assertAdvertisedMatchesContract() {
  const contract = await readFile(join(repo, 'api/openapi/first-live.yaml'), 'utf8');
  for (const [path, methods] of Object.entries(advertised)) {
    const start = contract.indexOf(`\n  ${path}:\n`);
    if (start < 0) throw new Error(`${path} is not in the issue contract`);
    const next = contract.slice(start + 1).search(/\n {2}\/api\/|\n[a-z]/);
    const block = contract.slice(start, next < 0 ? undefined : start + 1 + next);
    for (const [method, { operationId }] of Object.entries(methods)) {
      if (!new RegExp(`\\n {4}${method}:[\\s\\S]*?operationId: ${operationId}\\b`).test(block)) {
        throw new Error(`${method.toUpperCase()} ${path} is not ${operationId} in the issue contract`);
      }
    }
  }
}

export class FakeIssues {
  readonly issues: Issue[] = [];
  /** Every write that reached the fake, as `METHOD path`, with its Idempotency-Key. */
  readonly writes: { call: string; key?: string }[] = [];
  private readonly comments = new Map<string, IssueComment[]>();
  private nextId = 900;

  constructor(public userId = '') {}

  async install(page: Page) {
    await page.route('**/api/v1/openapi.json', async (route) => {
      const response = await route.fetch();
      const spec = await response.json();
      await route.fulfill({ response, json: { ...spec, paths: { ...spec.paths, ...advertised } } });
    });
    await page.route((url) => /\/api\/v1\/issues(\/|$)/.test(url.pathname), (route) => this.handle(route));
  }

  /**
   * Fakes the TV catalog as one library series, Harbor Signal (series 40,
   * Title 41, season 410 with episode 4101), so its page shows the report form.
   */
  async installSeries(page: Page) {
    const series: Schema['TVSeries'] = { id: '40', metadataId: 'tvdb:4040', title: 'Harbor Signal', titleId: '41' };
    const details: Schema['TVSeriesDetails'] = {
      series, monitoringConfigured: false, seriesType: { selected: 'standard', suggested: 'standard' },
      seasons: [{ id: '410', title: 'Season 1', number: 1, episodes: [{ id: '4101', title: 'First Light', number: 1, monitored: false, wanted: false }] }]
    };
    await page.route((url) => /\/api\/v1\/tv\/series$/.test(url.pathname), (route) =>
      route.request().method() === 'GET' ? route.fulfill({ json: { items: [series], nextCursor: null } satisfies Schema['TVSeriesList'] }) : route.continue());
    await page.route((url) => /\/api\/v1\/tv\/series\/40$/.test(url.pathname), (route) => route.fulfill({ json: details }));
  }

  /** Changes an issue's status behind the browser's back. */
  resolveElsewhere(id: string) {
    Object.assign(this.find(id), { status: 'resolved', resolvedBy: 'someone', resolvedAt: '2026-12-26T12:00:00Z' } satisfies Partial<Issue>);
  }

  private find(id: string) {
    const found = this.issues.find((issue) => issue.id === id);
    if (!found) throw new Error(`no issue ${id}`);
    return found;
  }

  private problem(route: Route, status: number, code: string, detail: string) {
    return route.fulfill({
      status, headers: { 'Content-Type': 'application/problem+json' },
      body: JSON.stringify({ type: `https://bonnyread.dev/problems/${code}`, title: code, status, detail, code,
        instance: new URL(route.request().url()).pathname })
    });
  }

  private handle(route: Route) {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname.replace(/^.*(\/api\/v1\/)/, '$1');
    const method = request.method();
    if (method === 'POST') this.writes.push({ call: `${method} ${path}`, key: request.headers()['idempotency-key'] });
    if (path === '/api/v1/issues') {
      if (method === 'GET') {
        const status = url.searchParams.get('status');
        const page: IssueSchema['IssuePage'] = {
          items: this.issues.filter((issue) => !status || issue.status === status).reverse(), nextCursor: null
        };
        return route.fulfill({ json: page });
      }
      return this.create(route, request.postDataJSON());
    }
    const match = path.match(/^\/api\/v1\/issues\/(\d+)(?:\/(comments|resolve|reopen))?$/);
    const found = match && this.issues.find(({ id }) => id === match[1]);
    if (!match || !found) return this.problem(route, 404, 'not_found', 'Not found.');
    const action = match[2];
    if (!action) return route.fulfill({ json: found });
    const thread = this.comments.get(found.id) ?? [];
    this.comments.set(found.id, thread);
    if (action === 'comments') {
      if (method === 'GET') return route.fulfill({ json: { items: thread } satisfies IssueSchema['IssueCommentList'] });
      const body: IssueSchema['CreateIssueComment'] = request.postDataJSON();
      const comment: IssueComment = {
        id: String(this.nextId++), issueId: found.id, authorId: this.userId, authorName: 'owner',
        message: body.message, createdAt: '2026-12-26T11:00:00Z'
      };
      thread.push(comment);
      found.commentCount = thread.length;
      return route.fulfill({ status: 201, json: comment });
    }
    const next = action === 'resolve' ? 'resolved' : 'open';
    if (found.status === next) return this.problem(route, 409, 'conflict', `The issue is already ${next}.`);
    if (next === 'resolved') this.resolveElsewhere(found.id);
    else {
      found.status = 'open';
      delete found.resolvedBy;
      delete found.resolvedAt;
    }
    return route.fulfill({ json: found });
  }

  /** Title 41 is a library series whose season 410 is season 1; no other title exists. */
  private create(route: Route, body: IssueSchema['CreateIssue']) {
    if (body.titleId !== '41') return this.problem(route, 404, 'not_found', 'Not found.');
    const issue: Issue = {
      id: String(this.nextId++), titleId: body.titleId, titleName: 'Harbor Signal', mediaKind: 'tv',
      entityId: body.entityId, seasonNumber: body.entityId === '410' ? 1 : undefined, kind: body.kind, message: body.message,
      status: 'open', reportedBy: this.userId, reporterName: 'owner', createdAt: '2026-12-26T10:00:00Z',
      updatedAt: '2026-12-26T10:00:00Z', commentCount: 0
    };
    this.issues.push(issue);
    return route.fulfill({ status: 201, headers: { Location: `/api/v1/issues/${issue.id}` }, json: issue });
  }
}
