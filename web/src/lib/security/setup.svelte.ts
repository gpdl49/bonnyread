import { APIError, createAPI, describe, read, request, type Schema } from '$lib/api';
import { breachedPasswordProblem } from './password-problems';

/** Reads and removes the setup secret from a `/setup#t=<secret>` URL (API-100). */
export function takeSetupSecret(location: Location, history: History): string {
  const params = new URLSearchParams(location.hash.slice(1));
  const secret = params.get('t') ?? '';
  // The secret must not stay in the address bar or in history.
  if (location.hash) history.replaceState(history.state, '', location.pathname + location.search);
  return secret;
}

/** Headless first-Owner setup: claim the URL secret, then create the Owner. */
export class OwnerSetup {
  step = $state<'claiming' | 'form' | 'done' | 'failed'>('claiming');
  busy = $state(false);
  error = $state('');
  passwordError = $state('');
  totpRequired = $state(false);
  private readonly api;

  constructor(base: string) {
    this.api = createAPI(base);
  }

  async claim(secret: string) {
    if (!secret) {
      this.fail('This setup link is incomplete. Run `bonnyread setup-url` on the server for a new one.');
      return;
    }
    try {
      await request(this.api.POST('/api/v1/setup/claim', { body: { secret } }));
      this.step = 'form';
    } catch (error) {
      if (error instanceof APIError && error.status === 404) this.fail('The Owner account already exists. Sign in instead.');
      else if (error instanceof APIError && error.status === 401) this.fail('This setup link was already used or has expired. Run `bonnyread setup-url` on the server for a new one.');
      else this.fail(describe(error));
    }
  }

  async complete(username: string, password: string) {
    if (this.busy) return false;
    this.busy = true;
    this.error = '';
    this.passwordError = '';
    try {
      const body: Schema['SetupCompleted'] = await read(this.api.POST('/api/v1/setup/complete', { body: { username, password } }));
      this.totpRequired = body.totpEnrolmentRequired;
      this.step = 'done';
      return true;
    } catch (error) {
      const breached = breachedPasswordProblem(error);
      if (breached) this.passwordError = breached;
      else if (error instanceof APIError && error.status === 422) this.passwordError = describe(error);
      else if (error instanceof APIError && (error.status === 401 || error.status === 404)) {
        this.fail(error.status === 404 ? 'The Owner account already exists. Sign in instead.' :
          'The setup session expired. Run `bonnyread setup-url` on the server for a new link.');
      } else this.error = describe(error);
      return false;
    } finally {
      this.busy = false;
    }
  }

  private fail(message: string) {
    this.error = message;
    this.step = 'failed';
  }
}
