/// <reference types="svelte" />
/**
 * Server reachability (API-103). A network failure, or a gateway reporting
 * that the server behind it is down, starts an immediate probe of
 * `GET /api/v1/meta`. Only if that fails too is the server unreachable (a
 * single lost response, which the idempotent retry handles, is not): the page
 * shows a banner, keeps the last fetched views read-only and refuses
 * mutations instead of queueing them. The probe retries with exponential
 * backoff capped at 30 s, and any answer from the server ends the outage.
 */

const firstDelay = 1_000;
const maxDelay = 30_000;

export class OfflineError extends Error {
  constructor() {
    super('The server is unreachable, so changes are off until it is back.');
    this.name = 'OfflineError';
  }
}

/** Methods that never change server state; the only ones sent offline. */
export function safeMethod(method: string) {
  return method === 'GET' || method === 'HEAD';
}

/**
 * A proxy's 502 or 504, or a 503 that is not one of the server's own problem
 * documents, means the server itself did not answer.
 */
export function gatewayFailure(response: Response) {
  if (response.status === 502 || response.status === 504) return true;
  return response.status === 503 &&
    !(response.headers.get('content-type') ?? '').includes('application/problem+json');
}

export class Connectivity {
  offline = $state(false);
  /** When the next automatic retry starts (epoch ms). */
  retryAt = $state(0);
  /** Updated every second while offline, for the countdown. */
  now = $state(Date.now());
  probing = $state(false);

  private base = '';
  private attempt = 0;
  private timer?: ReturnType<typeof setTimeout>;
  private ticker?: ReturnType<typeof setInterval>;
  private readonly restored = new Set<() => void>();

  configure(base: string) {
    this.base = base;
  }

  /** Runs `listener` each time the server answers again after an outage. */
  onRestore(listener: () => void) {
    this.restored.add(listener);
    return () => this.restored.delete(listener);
  }

  /** A request got no answer: check the server before declaring an outage. */
  reportFailure() {
    if (this.offline || this.probing) return;
    void this.probe();
  }

  /** The server is known to be unreachable, as when a snapshot is shown. */
  markOffline() {
    if (this.offline) return;
    this.goOffline();
    this.schedule();
  }

  reportReachable() {
    if (!this.offline) return;
    this.offline = false;
    this.probing = false;
    clearTimeout(this.timer);
    clearInterval(this.ticker);
    for (const listener of [...this.restored]) listener();
  }

  retryNow() {
    if (!this.offline || this.probing) return;
    clearTimeout(this.timer);
    void this.probe();
  }

  /** Seconds until the next automatic retry. */
  get secondsLeft() {
    return Math.max(0, Math.ceil((this.retryAt - this.now) / 1_000));
  }

  private goOffline() {
    this.offline = true;
    this.attempt = 0;
    this.now = Date.now();
    this.ticker = setInterval(() => { this.now = Date.now(); }, 1_000);
  }

  private schedule() {
    clearTimeout(this.timer);
    const delay = Math.min(firstDelay * 2 ** this.attempt, maxDelay);
    this.attempt++;
    this.retryAt = Date.now() + delay;
    this.timer = setTimeout(() => void this.probe(), delay);
  }

  private async probe() {
    this.probing = true;
    try {
      const response = await fetch(`${this.base}/api/v1/meta`, { cache: 'no-store', credentials: 'same-origin' });
      if (!gatewayFailure(response)) {
        this.reportReachable();
        return;
      }
    } catch {
      // No answer.
    } finally {
      this.probing = false;
    }
    if (!this.offline) this.goOffline();
    this.schedule();
  }
}

export const connectivity = new Connectivity();
