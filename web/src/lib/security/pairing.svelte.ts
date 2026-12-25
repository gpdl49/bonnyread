import { createAPI, describe, read, type Schema } from '$lib/api';

/** A read-only cap for paired devices (IAM-051 example: "read-only"). */
export const readOnlyCap = ['library:read', 'discover:read', 'activity:read', 'request:read', 'issue:read'];

/** Remote device pairing (API-099): one live code at a time in this panel. */
export class DevicePairing {
  pairing = $state<Schema['PairingSecret']>();
  busy = $state(false);
  error = $state('');
  private readonly api;

  constructor(base: string) {
    this.api = createAPI(base);
  }

  async create(cap?: string[]) {
    if (this.busy) return;
    this.busy = true;
    this.error = '';
    this.pairing = undefined;
    try {
      this.pairing = await read(this.api.POST('/api/v1/pairing/secrets', { body: cap ? { cap } : {} }));
    } catch (error) {
      this.error = describe(error);
    } finally {
      this.busy = false;
    }
  }

  clear() {
    this.pairing = undefined;
    this.error = '';
  }
}

/** Only caps the caller holds can be granted; drop the rest before asking. */
export function capWithin(cap: string[], holds: (permission: string) => boolean) {
  return cap.filter(holds);
}
