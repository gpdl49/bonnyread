import { APIError, createAPI, describe, followProviderLogout, read, request, type Schema } from '$lib/api';
import { AuditLog, LibraryGroupAdmin, PasswordChange, sessionEnded, UserAdmin } from './admin.svelte';
import { can } from './permissions';

export type Proof = { code: string } | { recoveryCode: string };
export type KeyDraft = {
  name: string;
  preset: '' | Schema['ApiKeyPreset'];
  permissions: string;
  serviceAccount: boolean;
  neverExpires: boolean;
  expiresOn: string;
};

export const invalidCode = 'The code is invalid.';
const sessionEndedMessage = 'Your session ended. Sign in again.';
// A sign-in challenge stops working after five failures or five minutes (LoginTotp).
const challengeFailures = 5;
const challengeLifetime = 5 * 60_000;

/** Moves focus to an element when it is rendered, for step changes (`{@attach focusOnMount}`). */
export function focusOnMount(node: HTMLElement) {
  node.focus();
}

function rejectedCode(error: unknown) {
  return error instanceof APIError &&
    (error.problem?.code === 'invalid_credentials' || error.problem?.code === 'validation_failed');
}

export function proofOf(value: string, recovery: boolean): Proof {
  return recovery ? { recoveryCode: value.trim() } : { code: value.trim() };
}

export function keyInput(draft: KeyDraft): Schema['ApiKeyInput'] {
  const permissions = [...new Set(draft.permissions.split(/[\s,]+/).filter(Boolean))];
  const neverExpires = draft.serviceAccount && draft.neverExpires;
  return {
    name: draft.name.trim(),
    ...(draft.preset ? { preset: draft.preset } : { permissions }),
    serviceAccount: draft.serviceAccount,
    neverExpires,
    ...(!neverExpires && draft.expiresOn ? { expiresAt: new Date(`${draft.expiresOn}T23:59:59`).toISOString() } : {})
  };
}

/** The password step and the optional second step (TOTP or recovery code, or mandatory enrolment). */
export class SignIn {
  step = $state<'password' | 'totp' | 'enrol'>('password');
  busy = $state(false);
  error = $state('');
  notice = $state('');

  private readonly api;
  private challenge = '';
  private failures = 0;
  private startedAt = 0;

  /** `connect` loads the dashboard, or the password step when there is no full session. */
  constructor(base: string, private readonly connect: () => Promise<void>) {
    this.api = createAPI(base);
  }

  /** Finds a session that may only enrol TOTP (IAM-024), for example after a reload. */
  async resume() {
    try {
      const principal = await read(this.api.GET('/api/v1/auth/me'));
      if (principal.totp.enrolmentRequired) {
        this.step = 'enrol';
        return true;
      }
    } catch {
      // No session or no server: connecting to the dashboard reports it.
    }
    return false;
  }

  async login(username: string, password: string) {
    if (this.busy) return;
    this.busy = true;
    this.error = '';
    this.notice = '';
    try {
      const next = await request(this.api.POST('/api/v1/auth/login', { body: { username, password } }));
      if (next?.step === 'totp' && next.challenge) {
        this.challenge = next.challenge;
        this.failures = 0;
        this.startedAt = Date.now();
        this.step = 'totp';
      } else if (next?.step === 'enrol-totp') {
        this.step = 'enrol';
      } else if (next) {
        throw new Error('The server asked for an unknown sign-in step.');
      } else {
        await this.connect();
      }
    } catch (error) {
      this.error = describe(error);
    } finally {
      this.busy = false;
    }
  }

  /**
   * Signs in with a media server (F3): a Plex token from the PIN flow, or a
   * Jellyfin/Emby username and password. Answers like password sign-in.
   */
  async mediaServer(serverId: string, body: Schema['MediaServerSignIn'] | (() => Promise<Schema['MediaServerSignIn']>)) {
    if (this.busy) return;
    this.busy = true;
    this.error = '';
    this.notice = '';
    try {
      const payload = typeof body === 'function' ? await body() : body;
      const next = await request(this.api.POST('/api/v1/auth/media-server/{serverId}', { params: { path: { serverId } }, body: payload }));
      if (next?.step === 'enrol-totp') this.step = 'enrol';
      else if (next) throw new Error('The server asked for an unknown sign-in step.');
      else await this.connect();
    } catch (error) {
      this.error = describe(error);
    } finally {
      this.busy = false;
    }
  }

  async verify(proof: Proof) {
    if (this.busy || this.step !== 'totp') return;
    this.busy = true;
    this.error = '';
    try {
      await request(this.api.POST('/api/v1/auth/login/totp', { body: { challenge: this.challenge, ...proof } }));
      this.reset();
      await this.connect();
    } catch (error) {
      if (error instanceof APIError && error.status === 401) {
        this.failures++;
        if (this.failures >= challengeFailures || Date.now() - this.startedAt >= challengeLifetime) {
          this.reset();
          this.error = 'This sign-in attempt expired. Sign in again.';
        } else {
          this.error = invalidCode;
        }
      } else {
        this.error = describe(error);
      }
    } finally {
      this.busy = false;
    }
  }

  /** Signs out a session that is waiting for TOTP enrolment. */
  async logout() {
    if (this.busy) return;
    this.busy = true;
    this.error = '';
    let ended: { endSessionUrl?: string } | undefined;
    try {
      ended = await request(this.api.POST('/api/v1/auth/logout'));
    } catch (error) {
      // 401: the session had already ended, so the outcome is the same.
      if (!(error instanceof APIError && error.status === 401)) {
        this.error = describe(error);
        return;
      }
    } finally {
      this.busy = false;
    }
    this.reset();
    this.notice = 'You signed out.';
    if (followProviderLogout(ended)) return;
    await this.connect();
  }

  /** Enrolment finished: the session is now a full session. */
  async enrolled() {
    this.reset();
    await this.connect();
  }

  async ended() {
    this.reset();
    this.error = sessionEndedMessage;
    await this.connect();
  }

  reset() {
    this.step = 'password';
    this.challenge = '';
    this.failures = 0;
    this.error = '';
    this.notice = '';
  }
}

/**
 * The signed-in user's TOTP state, API keys and password, and, with the
 * permissions for them, user administration, library groups and the audit
 * log. Secrets live only in memory until dismissed.
 */
export class Security {
  principal = $state<Schema['Principal']>();
  keys = $state<Schema['ApiKey'][]>([]);
  enrolment = $state<Schema['TotpEnrolment']>();
  recoveryCodes = $state<string[]>([]);
  /** The secret shown once; `serviceAccount` names a new service account that has no scope yet. */
  created = $state<{ name: string; secret: string; serviceAccount?: string }>();
  confirmingRevoke = $state('');
  busy = $state('');
  error = $state('');
  notice = $state('');

  readonly password: PasswordChange;
  readonly users: UserAdmin;
  readonly audit: AuditLog;
  readonly groups: LibraryGroupAdmin;

  private readonly api;
  private listing = false;

  constructor(base: string, private readonly ended: () => void) {
    this.api = createAPI(base);
    const end = () => {
      this.clear();
      this.ended();
    };
    this.password = new PasswordChange(base, end);
    this.audit = new AuditLog(base, end);
    this.groups = new LibraryGroupAdmin(base, end);
    this.users = new UserAdmin(base, end, (user) => {
      this.audit.reloadFirstPage();
      // A change to your own account can change your permissions.
      if (user.id === this.principal?.user.id) void this.run('load', () => this.refresh());
    });
  }

  /**
   * Loads the principal and, outside the enrolment-only session, the API keys,
   * the users and the audit log the principal may read.
   */
  async load(withKeys = true) {
    this.listing = withKeys;
    if (!(await this.run('load', () => this.refresh())) || !withKeys) return;
    if (can(this.principal, 'user:read')) void this.users.load();
    if (can(this.principal, 'audit:read')) void this.audit.first();
    if (can(this.principal, 'media_management:read')) void this.groups.load();
  }

  startEnrolment() {
    return this.run('enrol', async () => {
      this.recoveryCodes = [];
      this.enrolment = await read(this.api.POST('/api/v1/auth/totp/enrolment'));
    });
  }

  cancelEnrolment() {
    this.enrolment = undefined;
    this.error = '';
  }

  confirmEnrolment(code: string) {
    return this.run('confirm', async () => {
      const { recoveryCodes } = await read(this.api.POST('/api/v1/auth/totp/enrolment/confirm', { body: { code } }));
      this.enrolment = undefined;
      this.recoveryCodes = recoveryCodes;
      this.notice = 'Two-step verification is on.';
      await this.refresh();
    }, true);
  }

  dismissCodes() {
    this.recoveryCodes = [];
  }

  disable(proof: Proof) {
    return this.run('disable', async () => {
      await request(this.api.POST('/api/v1/auth/totp/disable', { body: proof }));
      this.recoveryCodes = [];
      this.notice = 'Two-step verification is off.';
      await this.refresh();
    }, true);
  }

  regenerate(code: string) {
    return this.run('regenerate', async () => {
      const { recoveryCodes } = await read(this.api.POST('/api/v1/auth/totp/recovery-codes', { body: { code } }));
      this.recoveryCodes = recoveryCodes;
      this.notice = 'Recovery codes replaced. Earlier codes no longer work.';
      await this.refresh();
    }, true);
  }

  createKey(draft: KeyDraft) {
    return this.run('create-key', async () => {
      const { apiKey, secret } = await read(this.api.POST('/api/v1/api-keys', { body: keyInput(draft) }));
      this.created = {
        name: apiKey.name, secret, ...(apiKey.owner.kind === 'service' ? { serviceAccount: apiKey.owner.username } : {})
      };
      this.keys = [apiKey, ...this.keys.filter((key) => key.id !== apiKey.id)];
    });
  }

  dismissSecret() {
    this.created = undefined;
  }

  revoke(key: Schema['ApiKey']) {
    return this.run(`revoke:${key.id}`, async () => {
      await request(this.api.DELETE('/api/v1/api-keys/{keyId}', { params: { path: { keyId: key.id } } }));
      this.confirmingRevoke = '';
      this.notice = `Revoked ${key.name}.`;
      await this.refresh();
    });
  }

  clear() {
    this.principal = undefined;
    this.keys = [];
    this.enrolment = undefined;
    this.recoveryCodes = [];
    this.created = undefined;
    this.confirmingRevoke = '';
    this.busy = '';
    this.error = '';
    this.notice = '';
    this.listing = false;
    this.password.clear();
    this.users.clear();
    this.audit.clear();
    this.groups.clear();
  }

  private async refresh() {
    const [principal, keys] = await Promise.all([
      read(this.api.GET('/api/v1/auth/me')),
      this.listing ? read(this.api.GET('/api/v1/api-keys')) : undefined
    ]);
    this.principal = principal;
    if (keys) this.keys = keys.items;
  }

  private async run(action: string, task: () => Promise<void>, codeForm = false) {
    if (this.busy) return false;
    this.busy = action;
    this.error = '';
    this.notice = '';
    try {
      await task();
      return true;
    } catch (error) {
      if (sessionEnded(error)) {
        this.clear();
        this.ended();
      } else {
        this.error = codeForm && rejectedCode(error) ? invalidCode : describe(error);
      }
      return false;
    } finally {
      this.busy = '';
    }
  }
}
