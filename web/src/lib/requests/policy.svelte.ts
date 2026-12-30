import createClient from 'openapi-fetch';
import { APIError, createAPI, reachability, type Schema } from '$lib/api';
import { can, roleLabels, type Role } from '$lib/security/permissions';
import type { components, paths } from '$lib/schema';
import type { RequestSupport } from './requests';

/** The built-in default TV slot whose request rights this panel edits (DOM-041). */
const tvRequestSlotId = 'tv-hd';

// Request quota and slot rights administration (api/openapi.yaml). Nothing
// here runs unless the server advertises the operations, so an older server
// shows no policy controls.
type PolicySchema = components['schemas'];
export type QuotaSetting = PolicySchema['RequestQuotaSetting'];
export type ConfiguredQuota = PolicySchema['ConfiguredRequestQuota']['configured'];
export type SlotRequestRights = PolicySchema['SlotRequestRights'];
export type SlotRightsSetting = PolicySchema['SlotRequestRightsSetting'];
export type SlotRole = PolicySchema['SlotRequestRole'];
export type QuotaSubject = paths['/api/v1/request-quota-defaults/{subject}/{kind}']['parameters']['path']['subject'];

/** The P1 media kinds with request support; others join without UI changes here. */
export type PolicyKind = 'tv' | 'movie';
export const policyKinds: readonly PolicyKind[] = ['tv', 'movie'];
export const policyKindLabels: Record<PolicyKind, string> = { tv: 'TV', movie: 'Movies' };

export const quotaSubjects: readonly QuotaSubject[] = ['global', 'owner', 'admin', 'manager', 'member', 'requester', 'viewer', 'service'];
export const slotRoles: readonly SlotRole[] = ['owner', 'admin', 'manager', 'member', 'requester', 'viewer', 'service'];
/** The longest window the server accepts (RequestQuotaSetting.days). */
export const maxQuotaDays = 106751;

export function subjectLabel(subject: QuotaSubject) {
  return subject === 'global' ? 'Everyone' : roleLabels[subject];
}

function units(kind: PolicyKind, count: number) {
  const noun = kind === 'tv' ? 'season' : 'movie';
  return `${count} ${noun}${count === 1 ? '' : 's'}`;
}

export function describeQuota(kind: PolicyKind, configured: ConfiguredQuota) {
  if (!configured) return 'Inherits the limit for everyone';
  const window = `${configured.days} day${configured.days === 1 ? '' : 's'}`;
  return configured.limit === null ? `No limit, reported over ${window}` : `${units(kind, configured.limit)} per ${window}`;
}

export function describeRoles(roles: readonly SlotRole[]) {
  return roles.length ? roles.map((role) => roleLabels[role]).join(', ') : 'No roles';
}

export type Level = 'none' | 'read' | 'write';
export type PolicyAccess = { defaults: Level; overrides: Level; slotRights: Level };
export const noPolicyAccess: PolicyAccess = { defaults: 'none', overrides: 'none', slotRights: 'none' };

// Built-in roles that grant each permission (internal/app/auth_roles.go, IAM-071).
// Service accounts only hold what their creator ticked; `can` checks that.
const grantingRoles: Record<'user:read' | 'user:update' | 'library:read' | 'library:update', readonly Role[]> = {
  'user:read': ['owner', 'admin'],
  'user:update': ['owner', 'admin'],
  'library:read': ['owner', 'admin', 'manager', 'member', 'viewer', 'service'],
  'library:update': ['owner', 'admin', 'manager', 'service']
};

/**
 * Mirrors CanAccessWholeKindQuota and the slot target check: some assignment
 * granting the permission must cover the kind in every library group and not
 * be limited to the principal's own resources. The server still decides.
 */
function wholeKind(principal: Schema['Principal'], permission: keyof typeof grantingRoles, kind: string) {
  return can(principal, permission) && principal.assignments.some(({ role, kinds, libraryGroupIds, ownership }) =>
    grantingRoles[permission].includes(role) && libraryGroupIds.length === 0 && ownership !== 'own' &&
    (kinds.length === 0 || kinds.includes(kind as Schema['ScopeKind'])));
}

type Operation = Parameters<Extract<RequestSupport, { state: 'ready' }>['operations']['has']>[0];

/** Each section needs its advertised operations and the matching whole-kind grant. */
export function policyAccess(support: RequestSupport | undefined, principal: Schema['Principal'] | undefined, kind: PolicyKind): PolicyAccess {
  if (support?.state !== 'ready' || !principal) return noPolicyAccess;
  const has = (...names: Operation[]) => names.every((name) => support.operations.has(name));
  const level = (read: boolean, write: boolean): Level => read && write ? 'write' : read ? 'read' : 'none';
  return {
    defaults: level(has('getRequestQuotaDefault') && wholeKind(principal, 'user:read', kind),
      has('putRequestQuotaDefault', 'deleteRequestQuotaDefault') && wholeKind(principal, 'user:update', kind)),
    // Choosing a user needs the published user list (user:read) as well.
    overrides: level(has('getUserQuotaOverride') && wholeKind(principal, 'user:read', kind),
      has('putUserQuotaOverride', 'deleteUserQuotaOverride') && wholeKind(principal, 'user:update', kind)),
    // Slot rights are administered for the TV request slot only so far,
    // whichever kind the quota sections show.
    slotRights: level(has('getSlotRequestRights') && wholeKind(principal, 'library:read', 'tv'),
      has('putSlotRequestRights') && wholeKind(principal, 'library:update', 'tv'))
  };
}

export function anyPolicyAccess(support: RequestSupport | undefined, principal: Schema['Principal'] | undefined) {
  return policyKinds.some((kind) => Object.values(policyAccess(support, principal, kind)).some((level) => level !== 'none'));
}

/** Only an Owner may change the Owner role's default or an Owner's override. */
export function isOwnerActor(principal: Schema['Principal'] | undefined) {
  return principal?.user.role === 'owner';
}

export function policyProblem(cause: unknown, fallback: string) {
  if (!(cause instanceof APIError)) return cause instanceof Error ? cause.message : fallback;
  const detail = cause.problem?.detail;
  switch (cause.status) {
    case 403:
      return detail ? `Refused: ${detail}` : 'You do not have permission to change this policy.';
    case 404:
      // Out-of-scope targets read as absent.
      return 'Refused: this user or slot is not available to you. It may have been removed, or your access no longer covers it.';
    case 409:
      return detail ? `Not saved: ${detail}` : 'Not saved: this change conflicts with another role default.';
    case 422:
      return detail ? `Invalid setting: ${detail}` : 'The setting is not valid.';
  }
  return cause.message || fallback;
}

type Section = 'defaults' | 'overrides' | 'slot';
type Result<T> = { data?: T; error?: unknown; response: Response };

/**
 * State for the policy panel. Writes replace a whole setting (PUT) or restore
 * inheritance (DELETE); neither carries a version, so a refused write re-reads
 * the setting and shows what the server holds now.
 */
export class RequestPolicy {
  kind = $state<PolicyKind>('tv');
  support = $state<RequestSupport>();
  principal = $state<Schema['Principal']>();
  defaults = $state<Partial<Record<QuotaSubject, ConfiguredQuota>>>({});
  defaultsLoaded = $state(false);
  users = $state<Schema['User'][]>([]);
  userId = $state('');
  override = $state<ConfiguredQuota | undefined>();
  slot = $state<SlotRequestRights | null | undefined>();
  busy = $state('');
  errors = $state<Record<Section, string>>({ defaults: '', overrides: '', slot: '' });
  notices = $state<Record<Section, string>>({ defaults: '', overrides: '', slot: '' });

  private readonly api;
  private readonly live;
  private readonly requests = new AbortController();

  constructor(base: string, private readonly unauthenticated: () => void, private readonly quotaChanged: () => void) {
    this.api = createClient<paths>({ baseUrl: base, credentials: 'same-origin', cache: 'no-store' });
    this.api.use(reachability);
    this.live = createAPI(base);
  }

  get access() {
    return policyAccess(this.support, this.principal, this.kind);
  }

  get enabled() {
    return anyPolicyAccess(this.support, this.principal);
  }

  get user() {
    return this.users.find(({ id }) => id === this.userId);
  }

  dispose() {
    this.requests.abort();
  }

  private begin(section: Section, busy: string) {
    this.busy = busy;
    this.errors[section] = '';
    this.notices[section] = '';
  }

  private fail(section: Section, cause: unknown, fallback: string) {
    if (this.requests.signal.aborted) return;
    if (cause instanceof APIError && cause.status === 401) return this.unauthenticated();
    this.errors[section] = policyProblem(cause, fallback);
  }

  private async send<T>(pending: Promise<Result<T>>) {
    const { data, error, response } = await pending;
    if (!response.ok) throw new APIError(response.status, error as Schema['Problem'] | undefined);
    return data;
  }

  /** Loads every section the principal may read for the current kind. */
  async load() {
    await Promise.all([this.loadDefaults(), this.loadUsers(), this.loadSlot()]);
  }

  async selectKind(kind: PolicyKind) {
    if (this.busy || kind === this.kind) return;
    this.kind = kind;
    this.defaults = {};
    this.defaultsLoaded = false;
    this.override = undefined;
    for (const section of ['defaults', 'overrides'] as const) {
      this.errors[section] = '';
      this.notices[section] = '';
    }
    await Promise.all([this.loadDefaults(), this.loadOverride()]);
  }

  private readDefault(subject: QuotaSubject, kind: PolicyKind) {
    return this.send(this.api.GET('/api/v1/request-quota-defaults/{subject}/{kind}', {
      params: { path: { subject, kind } }, signal: this.requests.signal
    }));
  }

  async loadDefaults() {
    if (this.access.defaults === 'none') return;
    const kind = this.kind;
    this.errors.defaults = '';
    try {
      const rows = await Promise.all(quotaSubjects.map(async (subject) => [subject, (await this.readDefault(subject, kind))?.configured ?? null] as const));
      if (kind !== this.kind) return;
      this.defaults = Object.fromEntries(rows);
      this.defaultsLoaded = true;
    } catch (cause) {
      this.fail('defaults', cause, 'Could not load the quota defaults.');
    }
  }

  private async rereadDefault(subject: QuotaSubject, kind: PolicyKind) {
    try {
      const body = await this.readDefault(subject, kind);
      if (kind === this.kind) this.defaults[subject] = body?.configured ?? null;
    } catch {
      // The refusal is already shown.
    }
  }

  /** Replaces a default, or restores inheritance when setting is null. */
  async saveDefault(subject: QuotaSubject, setting: QuotaSetting | null) {
    if (this.access.defaults !== 'write' || this.busy) return false;
    const kind = this.kind;
    const path = { subject, kind };
    this.begin('defaults', `default:${subject}`);
    try {
      if (setting) {
        const body = await this.send(this.api.PUT('/api/v1/request-quota-defaults/{subject}/{kind}', {
          params: { path }, body: setting, signal: this.requests.signal
        }));
        this.defaults[subject] = body?.configured ?? null;
        this.notices.defaults = subject === 'global'
          ? `Saved the ${policyKindLabels[kind]} quota for everyone.`
          : `Saved the ${subjectLabel(subject)} ${policyKindLabels[kind]} quota.`;
      } else {
        await this.send(this.api.DELETE('/api/v1/request-quota-defaults/{subject}/{kind}', { params: { path }, signal: this.requests.signal }));
        this.defaults[subject] = null;
        this.notices.defaults = subject === 'global'
          ? `Cleared the ${policyKindLabels[kind]} quota for everyone.`
          : `${subjectLabel(subject)} now inherits its ${policyKindLabels[kind]} quota.`;
      }
      this.quotaChanged();
      return true;
    } catch (cause) {
      this.fail('defaults', cause, 'Could not save the quota default.');
      if (cause instanceof APIError && cause.status !== 401) await this.rereadDefault(subject, kind);
      return false;
    } finally {
      this.busy = '';
    }
  }

  async loadUsers() {
    if (!policyKinds.some((kind) => policyAccess(this.support, this.principal, kind).overrides !== 'none')) return;
    try {
      this.users = (await this.send(this.live.GET('/api/v1/users', { signal: this.requests.signal })))?.items ?? [];
    } catch (cause) {
      this.fail('overrides', cause, 'Could not load the users.');
    }
  }

  async selectUser(id: string) {
    this.userId = id;
    this.override = undefined;
    this.errors.overrides = '';
    this.notices.overrides = '';
    await this.loadOverride();
  }

  private readOverride(id: string, kind: PolicyKind) {
    return this.send(this.api.GET('/api/v1/users/{id}/quota-overrides/{kind}', {
      params: { path: { id, kind } }, signal: this.requests.signal
    }));
  }

  async loadOverride() {
    const id = this.userId;
    const kind = this.kind;
    if (!id || this.access.overrides === 'none') return;
    try {
      const body = await this.readOverride(id, kind);
      if (id === this.userId && kind === this.kind) this.override = body?.configured ?? null;
    } catch (cause) {
      this.fail('overrides', cause, 'Could not load the quota override.');
    }
  }

  async saveOverride(setting: QuotaSetting | null) {
    const target = this.user;
    if (this.access.overrides !== 'write' || this.busy || !target) return false;
    const kind = this.kind;
    const path = { id: target.id, kind };
    this.begin('overrides', 'override');
    try {
      if (setting) {
        const body = await this.send(this.api.PUT('/api/v1/users/{id}/quota-overrides/{kind}', {
          params: { path }, body: setting, signal: this.requests.signal
        }));
        this.override = body?.configured ?? null;
        this.notices.overrides = `Saved the ${policyKindLabels[kind]} quota override for ${target.username}.`;
      } else {
        await this.send(this.api.DELETE('/api/v1/users/{id}/quota-overrides/{kind}', { params: { path }, signal: this.requests.signal }));
        this.override = null;
        this.notices.overrides = `${target.username} now inherits their ${policyKindLabels[kind]} quota.`;
      }
      this.quotaChanged();
      return true;
    } catch (cause) {
      this.fail('overrides', cause, 'Could not save the quota override.');
      if (cause instanceof APIError && cause.status !== 401) {
        try {
          const body = await this.readOverride(target.id, kind);
          if (target.id === this.userId && kind === this.kind) this.override = body?.configured ?? null;
        } catch {
          // The refusal is already shown.
        }
      }
      return false;
    } finally {
      this.busy = '';
    }
  }

  private async readSlot() {
    try {
      this.slot = await this.send(this.api.GET('/api/v1/slot-definitions/{id}/request-rights', {
        params: { path: { id: tvRequestSlotId } }, signal: this.requests.signal
      })) ?? null;
    } catch (cause) {
      // The TV request slot exists once a TV library is configured.
      if (cause instanceof APIError && cause.status === 404) this.slot = null;
      else throw cause;
    }
  }

  async loadSlot() {
    if (this.access.slotRights === 'none') return;
    this.errors.slot = '';
    try {
      await this.readSlot();
    } catch (cause) {
      this.fail('slot', cause, 'Could not load the request rights.');
    }
  }

  async saveSlot(setting: SlotRightsSetting) {
    if (this.access.slotRights !== 'write' || this.busy) return false;
    this.begin('slot', 'slot');
    try {
      this.slot = await this.send(this.api.PUT('/api/v1/slot-definitions/{id}/request-rights', {
        params: { path: { id: tvRequestSlotId } }, body: setting, signal: this.requests.signal
      })) ?? null;
      this.notices.slot = 'Saved the TV request rights.';
      return true;
    } catch (cause) {
      this.fail('slot', cause, 'Could not save the request rights.');
      // A 404 re-read would only hide the rights shown; keep them with the refusal.
      if (cause instanceof APIError && cause.status !== 401 && cause.status !== 404) await this.readSlot().catch(() => {});
      return false;
    } finally {
      this.busy = '';
    }
  }
}
