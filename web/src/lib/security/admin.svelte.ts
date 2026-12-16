import { APIError, createAPI, describe, read, request, type Schema } from '$lib/api';
import { breachedPasswordProblem } from './password-problems';
import { roleLabels, type Role } from './permissions';

export const wrongCurrentPassword = 'The current password is incorrect.';
export const auditPageSize = 25;

/** A 401 that rejects a code or password (`invalid_credentials`) leaves the session intact. */
export function sessionEnded(error: unknown) {
  return error instanceof APIError && error.status === 401 && error.problem?.code !== 'invalid_credentials';
}

/** Reads Retry-After (seconds or an HTTP date) into a sentence. */
export function retryMessage(retryAfter: string | null) {
  let seconds = Number(retryAfter);
  if (retryAfter && !Number.isFinite(seconds)) seconds = (Date.parse(retryAfter) - Date.now()) / 1000;
  if (!retryAfter || !Number.isFinite(seconds) || seconds <= 0) return 'Too many failed attempts. Try again later.';
  const minutes = Math.ceil(seconds / 60);
  return `Too many failed attempts. Try again in ${minutes} minute${minutes === 1 ? '' : 's'}.`;
}

class Throttled extends Error {}

/** One panel's busy flag and messages, with the Security section's session-ended handling. */
abstract class Task {
  busy = $state('');
  error = $state('');
  notice = $state('');

  protected readonly api;

  constructor(base: string, private readonly ended: () => void) {
    this.api = createAPI(base);
  }

  clear() {
    this.busy = '';
    this.error = '';
    this.notice = '';
  }

  protected async run(action: string, task: () => Promise<void>, explain: (error: unknown) => string = describe) {
    if (this.busy) return false;
    this.busy = action;
    this.error = '';
    this.notice = '';
    if ('passwordError' in this) this.passwordError = '';
    try {
      await task();
      return true;
    } catch (error) {
      if (sessionEnded(error)) this.ended();
      else this.error = explain(error);
      return false;
    } finally {
      this.busy = '';
    }
  }
}

/** Changing the signed-in user's own password (`POST /api/v1/auth/password`). */
export class PasswordChange extends Task {
  passwordError = $state('');

  change(currentPassword: string, newPassword: string) {
    return this.run('change', async () => {
      const { error, response } = await this.api.POST('/api/v1/auth/password', { body: { currentPassword, newPassword } });
      if (response.status === 429) throw new Throttled(retryMessage(response.headers.get('Retry-After')));
      if (!response.ok) throw new APIError(response.status, error);
      this.notice = 'Your password is changed. Your other sessions are signed out.';
    }, (error) => {
      const breached = breachedPasswordProblem(error);
      if (breached) {
        this.passwordError = breached;
        return '';
      }
      // 422 means a wrong current password unless the server points at the new one.
      const aboutNew = error instanceof APIError && error.problem?.errors?.some((item) => item.pointer.startsWith('/newPassword'));
      if (error instanceof APIError && error.status === 422 && !aboutNew) return wrongCurrentPassword;
      return describe(error);
    });
  }

  override clear() {
    super.clear();
    this.passwordError = '';
  }
}

/** The user list and the actions an Admin or Owner takes on it. */
export class UserAdmin extends Task {
  items = $state<Schema['User'][]>([]);
  loaded = $state(false);
  /** The row waiting for a disable or enable confirmation. */
  confirming = $state<{ id: string; action: 'disable' | 'enable' }>();
  /** The user whose set-password form is open. */
  passwordFor = $state('');
  /** The user whose role assignments are open. */
  assignmentsFor = $state('');
  /** Shown under a password field when the server returns `password_breached`. */
  passwordError = $state('');

  constructor(base: string, ended: () => void, private readonly changed: (user: Schema['User'] | Schema['UserSummary']) => void) {
    super(base, ended);
  }

  load() {
    return this.run('load', () => this.fetch());
  }

  create(input: Schema['UserInput']) {
    return this.run('create', async () => {
      const user = await read(this.api.POST('/api/v1/users', { body: input }));
      this.notice = `Created ${user.username}.`;
      await this.after(user);
    }, (error) => this.explainPasswordProblem(error));
  }

  setRole(user: Schema['User'], role: Role) {
    return this.run(`role:${user.id}`, async () => {
      const updated = await read(this.api.PUT('/api/v1/users/{userId}/role', {
        params: { path: { userId: user.id } }, body: { role }
      }));
      this.notice = `${updated.username} is now ${roleLabels[updated.role]}.`;
      await this.after(updated);
    });
  }

  setDisabled(user: Schema['User'], disabled: boolean) {
    return this.run(`${disabled ? 'disable' : 'enable'}:${user.id}`, async () => {
      const path = disabled ? '/api/v1/users/{userId}/disable' : '/api/v1/users/{userId}/enable';
      const updated = await read(this.api.POST(path, { params: { path: { userId: user.id } } }));
      this.confirming = undefined;
      this.notice = disabled ? `Disabled ${updated.username}. Their sessions and API keys stopped working.` :
        `Enabled ${updated.username}.`;
      await this.after(updated);
    });
  }

  setPassword(user: Schema['User'], password: string) {
    return this.run(`password:${user.id}`, async () => {
      await request(this.api.PUT('/api/v1/users/{userId}/password', {
        params: { path: { userId: user.id } }, body: { password }
      }));
      this.passwordFor = '';
      this.notice = `Set a new password for ${user.username}. Their sessions are signed out.`;
      await this.after(user);
    }, (error) => this.explainPasswordProblem(error));
  }

  /** Assignment changes keep the user's sessions and API keys; they carry the new rights from the next request. */
  addAssignment(user: Schema['User'], input: Schema['RoleAssignmentInput']) {
    return this.run(`assign:${user.id}`, async () => {
      await read(this.api.POST('/api/v1/users/{userId}/role-assignments', {
        params: { path: { userId: user.id } }, body: input
      }));
      this.notice = `Added a ${roleLabels[input.role]} assignment for ${user.username}. ${keptSignedIn(user)}`;
      await this.after(user);
    });
  }

  removeAssignment(user: Schema['User'], assignment: Schema['RoleAssignment']) {
    return this.run(`unassign:${assignment.id}`, async () => {
      await request(this.api.DELETE('/api/v1/users/{userId}/role-assignments/{assignmentId}', {
        params: { path: { userId: user.id, assignmentId: assignment.id } }
      }));
      this.notice = `Removed a ${roleLabels[assignment.role]} assignment from ${user.username}. ${keptSignedIn(user)}`;
      await this.after(user);
    });
  }

  override clear() {
    super.clear();
    this.items = [];
    this.loaded = false;
    this.confirming = undefined;
    this.passwordFor = '';
    this.assignmentsFor = '';
    this.passwordError = '';
  }

  private async fetch() {
    this.items = (await read(this.api.GET('/api/v1/users'))).items;
    this.loaded = true;
  }

  private async after(user: Schema['User'] | Schema['UserSummary']) {
    this.changed(user);
    await this.fetch();
  }

  private explainPasswordProblem(error: unknown) {
    const breached = breachedPasswordProblem(error);
    if (breached) {
      this.passwordError = breached;
      return '';
    }
    return describe(error);
  }
}

function keptSignedIn(user: Schema['User']) {
  return `${user.username}'s sessions and API keys keep working with the new rights.`;
}

const ifMatch = (group: Schema['LibraryGroup']) => ({ 'If-Match': `"${group.version}"` });

/** Library groups (named sets of root folders that scope role assignments) and the root folders to choose from. */
export class LibraryGroupAdmin extends Task {
  items = $state<Schema['LibraryGroup'][]>([]);
  roots = $state<Pick<Schema['RootFolderResource'], 'id' | 'path'>[]>([]);
  loaded = $state(false);
  /** The group whose edit form is open. */
  editing = $state('');
  /** The group waiting for a delete confirmation. */
  confirming = $state('');

  load() {
    return this.run('load', () => this.fetch());
  }

  create(input: Schema['LibraryGroupInput']) {
    return this.run('create', async () => {
      const group = await read(this.api.POST('/api/v1/library-groups', { body: input }));
      this.notice = `Created library group ${group.name}.`;
      await this.fetch();
    });
  }

  update(group: Schema['LibraryGroup'], input: Schema['LibraryGroupInput']) {
    return this.run(`update:${group.id}`, async () => {
      const updated = await read(this.api.PUT('/api/v1/library-groups/{groupId}', {
        params: { path: { groupId: group.id }, header: ifMatch(group) }, body: input
      }));
      this.editing = '';
      this.notice = `Saved library group ${updated.name}.`;
      await this.fetch();
    });
  }

  remove(group: Schema['LibraryGroup']) {
    return this.run(`delete:${group.id}`, async () => {
      try {
        await request(this.api.DELETE('/api/v1/library-groups/{groupId}', {
          params: { path: { groupId: group.id }, header: ifMatch(group) }
        }));
      } finally {
        this.confirming = '';
      }
      if (this.editing === group.id) this.editing = '';
      this.notice = `Deleted library group ${group.name}.`;
      await this.fetch();
    });
  }

  name(id: string) {
    return this.items.find((group) => group.id === id)?.name;
  }

  override clear() {
    super.clear();
    this.items = [];
    this.roots = [];
    this.loaded = false;
    this.editing = '';
    this.confirming = '';
  }

  private async fetch() {
    const [groups, roots] = await Promise.all([
      read(this.api.GET('/api/v1/library-groups')),
      read(this.api.GET('/api/v1/root-folders'))
    ]);
    this.items = groups.items;
    this.roots = roots.roots;
    this.loaded = true;
  }
}

export type AuditFilters = {
  action: string;
  actor: string;
  target: string;
  /** `datetime-local` values in the browser's time zone. */
  from: string;
  to: string;
  outcome: '' | Schema['AuditOutcome'];
};

export const blankAuditFilters: AuditFilters = { action: '', actor: '', target: '', from: '', to: '', outcome: '' };

function auditQuery(filters: AuditFilters, cursor?: string) {
  const action = filters.action.trim();
  return {
    limit: auditPageSize,
    ...(cursor ? { cursor } : {}),
    ...(action ? { action } : {}),
    ...(filters.actor ? { actor: filters.actor } : {}),
    ...(filters.target ? { target: filters.target } : {}),
    ...(filters.outcome ? { outcome: filters.outcome } : {}),
    ...(filters.from ? { after: new Date(filters.from).toISOString() } : {}),
    ...(filters.to ? { before: new Date(filters.to).toISOString() } : {})
  };
}

/** The read-only audit log, one page at a time. A cursor belongs to the filters it was issued for. */
export class AuditLog extends Task {
  items = $state<Schema['AuditEvent'][]>([]);
  nextCursor = $state<string | null>(null);
  page = $state(1);
  loaded = $state(false);
  draft = $state<AuditFilters>({ ...blankAuditFilters });

  private applied: AuditFilters = { ...blankAuditFilters };
  private reloadPending = false;

  /** Applies the edited filters and returns to the first page. */
  apply() {
    const filters = $state.snapshot(this.draft);
    if (filters.from && filters.to && new Date(filters.from) > new Date(filters.to)) {
      this.error = 'The start of the time range is after its end.';
      this.notice = '';
      return Promise.resolve(false);
    }
    this.applied = filters;
    return this.go(1);
  }

  first() {
    return this.go(1);
  }

  next() {
    return this.nextCursor ? this.go(this.page + 1, this.nextCursor) : Promise.resolve(false);
  }

  /** Shows new events after a change made here, unless the reader has paged away. */
  reloadFirstPage() {
    if (this.page !== 1 || !(this.loaded || this.busy)) return;
    if (this.busy) this.reloadPending = true;
    else void this.go(1);
  }

  override clear() {
    super.clear();
    this.items = [];
    this.nextCursor = null;
    this.page = 1;
    this.loaded = false;
    this.draft = { ...blankAuditFilters };
    this.applied = { ...blankAuditFilters };
    this.reloadPending = false;
  }

  private async go(page: number, cursor?: string): Promise<boolean> {
    const done = await this.run('load', async () => {
      const result = await read(this.api.GET('/api/v1/audit-events', { params: { query: auditQuery(this.applied, cursor) } }));
      this.items = result.items;
      this.nextCursor = result.nextCursor;
      this.page = page;
      this.loaded = true;
    });
    // A change made while this page was loading: load the first page again.
    if (!this.busy && this.reloadPending) {
      this.reloadPending = false;
      if (this.page === 1) return this.go(1);
    }
    return done;
  }
}
