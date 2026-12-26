import { APIError, read } from '$lib/api';
import { IdempotencyKeys } from '$lib/requests/requests';
import {
  createIssueAPI,
  issueProblem,
  noIssueAccess,
  type Issue,
  type IssueAccess,
  type IssueComment,
  type IssueSchema,
  type IssueStatus
} from './issues';

export type StatusFilter = IssueStatus | 'all';

/** The issues this principal can see, one opened issue with its comments, and reporting. */
export class IssueBook {
  filter = $state<StatusFilter>('open');
  items = $state<Issue[]>([]);
  nextCursor = $state<string | null>(null);
  loaded = $state(false);
  listing = $state(false);
  listError = $state('');
  opened = $state<Issue>();
  comments = $state<IssueComment[]>();
  busy = $state<'' | 'open' | 'comment' | 'status'>('');
  detailError = $state('');
  detailNotice = $state('');
  reporting = $state(false);
  reportError = $state('');
  reportNotice = $state('');
  access = $state<IssueAccess>(noIssueAccess);

  private readonly api;
  private readonly keys = new IdempotencyKeys();
  private readonly requests = new AbortController();
  /** Only the latest list load and the latest opened issue may write their results. */
  private listTurn = 0;
  private openTurn = 0;

  constructor(base: string, private readonly unauthenticated: () => void) {
    this.api = createIssueAPI(base);
  }

  dispose() {
    this.requests.abort();
  }

  /** The message to show, or nothing when the page is closing or the session ended. */
  private failure(cause: unknown, fallback: string) {
    if (this.requests.signal.aborted) return '';
    if (cause instanceof APIError && cause.status === 401) {
      this.unauthenticated();
      return '';
    }
    return issueProblem(cause, fallback);
  }

  /** Replaces a known issue with its newer form, in the list and the detail. */
  private update(issue: Issue) {
    this.items = this.items.map((prior) => prior.id === issue.id ? issue : prior);
    if (this.opened?.id === issue.id) this.opened = issue;
  }

  private forget(id: string) {
    this.items = this.items.filter((item) => item.id !== id);
  }

  async list(cursor?: string) {
    if (!this.access.list || (cursor && this.listing)) return;
    const turn = ++this.listTurn;
    this.listing = true;
    this.listError = '';
    if (!cursor) {
      this.items = [];
      this.nextCursor = null;
      this.loaded = false;
    }
    try {
      const status = this.filter === 'all' ? undefined : this.filter;
      const page = await read(this.api.GET('/api/v1/issues', {
        params: { query: { status, cursor } }, signal: this.requests.signal
      }));
      if (turn !== this.listTurn) return;
      const known = new Set(this.items.map(({ id }) => id));
      this.items = [...this.items, ...page.items.filter(({ id }) => !known.has(id))];
      this.nextCursor = page.nextCursor;
      this.loaded = true;
    } catch (cause) {
      if (turn === this.listTurn) this.listError = this.failure(cause, 'Could not load issues.');
    } finally {
      if (turn === this.listTurn) this.listing = false;
    }
  }

  private async readIssue(id: string) {
    const [issue, comments] = await Promise.all([
      read(this.api.GET('/api/v1/issues/{id}', { params: { path: { id } }, signal: this.requests.signal })),
      read(this.api.GET('/api/v1/issues/{id}/comments', { params: { path: { id } }, signal: this.requests.signal }))
    ]);
    return { issue, comments: comments.items };
  }

  async open(issue: Issue) {
    if (!this.access.read) return;
    const turn = ++this.openTurn;
    this.opened = issue;
    this.comments = undefined;
    this.busy = 'open';
    this.detailError = '';
    this.detailNotice = '';
    try {
      const next = await this.readIssue(issue.id);
      if (turn !== this.openTurn) return;
      this.update(next.issue);
      this.comments = next.comments;
    } catch (cause) {
      if (turn !== this.openTurn) return;
      this.detailError = this.failure(cause, 'Could not load the issue.');
      if (cause instanceof APIError && cause.status === 404) this.forget(issue.id);
    } finally {
      if (turn === this.openTurn) this.busy = '';
    }
  }

  close() {
    this.openTurn++;
    this.opened = undefined;
    this.comments = undefined;
    this.busy = '';
  }

  async comment(message: string) {
    const issue = this.opened;
    if (!this.access.comment || !issue || this.busy) return false;
    const turn = this.openTurn;
    this.busy = 'comment';
    this.detailError = '';
    this.detailNotice = '';
    const body: IssueSchema['CreateIssueComment'] = { message };
    try {
      const comment = await this.keys.run(`comment:${issue.id}`, body, (key) => read(
        this.api.POST('/api/v1/issues/{id}/comments', {
          params: { path: { id: issue.id }, header: { 'Idempotency-Key': key } }, body, signal: this.requests.signal
        })));
      const current = this.items.find(({ id }) => id === issue.id) ?? issue;
      this.update({ ...current, commentCount: current.commentCount + 1 });
      if (turn !== this.openTurn) return true;
      this.comments = [...(this.comments ?? []).filter(({ id }) => id !== comment.id), comment];
      this.detailNotice = 'Comment added.';
      return true;
    } catch (cause) {
      if (turn === this.openTurn) this.detailError = this.failure(cause, 'Could not add the comment.');
      return false;
    } finally {
      if (turn === this.openTurn) this.busy = '';
    }
  }

  async setStatus(resolve: boolean) {
    const issue = this.opened;
    if (!(resolve ? this.access.resolve : this.access.reopen) || !issue || this.busy) return;
    const turn = this.openTurn;
    this.busy = 'status';
    this.detailError = '';
    this.detailNotice = '';
    const path = resolve ? '/api/v1/issues/{id}/resolve' : '/api/v1/issues/{id}/reopen';
    try {
      const next = await this.keys.run(`status:${issue.id}`, resolve, (key) => read(this.api.POST(path, {
        params: { path: { id: issue.id }, header: { 'Idempotency-Key': key } }, signal: this.requests.signal
      })));
      this.update(next);
      if (turn === this.openTurn) this.detailNotice = resolve ? 'Issue resolved.' : 'Issue reopened.';
    } catch (cause) {
      if (turn !== this.openTurn) return;
      this.detailError = this.failure(cause, resolve ? 'Could not resolve the issue.' : 'Could not reopen the issue.');
      // Someone else changed it first: show its current state beside the error.
      if (cause instanceof APIError && cause.status === 409) {
        try {
          const current = await this.readIssue(issue.id);
          if (turn !== this.openTurn) return;
          this.update(current.issue);
          this.comments = current.comments;
        } catch {
          // The error above already explains the failure.
        }
      }
    } finally {
      if (turn === this.openTurn) this.busy = '';
    }
  }

  async report(body: IssueSchema['CreateIssue']) {
    if (!this.access.report || this.reporting) return false;
    this.reporting = true;
    this.reportError = '';
    this.reportNotice = '';
    try {
      const issue = await this.keys.run('report', body, (key) => read(this.api.POST('/api/v1/issues', {
        params: { header: { 'Idempotency-Key': key } }, body, signal: this.requests.signal
      })));
      if (this.filter !== 'resolved') this.items = [issue, ...this.items.filter(({ id }) => id !== issue.id)];
      this.reportNotice = `Problem reported for ${issue.titleName}.`;
      return true;
    } catch (cause) {
      this.reportError = this.failure(cause, 'Could not report the problem.');
      return false;
    } finally {
      this.reporting = false;
    }
  }
}
