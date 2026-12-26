import { APIError, createAPI, describe, read, type Schema } from '$lib/api';
import { movieSlots, type MovieSlot } from '$lib/profiles/labels';

type DelayProfile = Schema['DelayProfile'];
type Result<T> = { data?: T; error?: Schema['Problem']; response: Response };

/** Editor state for a delay profile. Delays are whole seconds, as the API stores them. */
export type DelayDraft = {
  id?: number;
  etag?: string;
  name: string;
  preferredProtocol: 'usenet' | 'torrent';
  onlyProtocol: boolean;
  usenetDelaySeconds: number | null;
  torrentDelaySeconds: number | null;
  bypassIfHighestQuality: boolean;
  bypassIfAboveScore: boolean;
  bypassMinScore: number | null;
};

function quoted(name: string) {
  return `“${name}”`;
}

function whole(value: number | null) {
  return value === null || value === undefined || Number.isNaN(value) ? 0 : Math.max(0, Math.trunc(value));
}

/** A delay as a short duration, for example "1 h 30 min" or "45 s". */
export function duration(seconds: number) {
  if (!seconds) return 'None';
  const parts: string[] = [];
  const units: [number, string][] = [[86_400, 'd'], [3600, 'h'], [60, 'min'], [1, 's']];
  let rest = seconds;
  for (const [size, unit] of units) {
    if (rest >= size) {
      parts.push(`${Math.floor(rest / size)} ${unit}`);
      rest %= size;
    }
  }
  return parts.join(' ');
}

/**
 * Client state for delay profiles and the delay each movie slot uses
 * (EVL-073, PRF-073). A 404 or 501 marks the feature unavailable.
 */
export class Delays {
  state = $state<'idle' | 'ready' | 'unavailable'>('idle');
  busy = $state('');
  notice = $state('');
  error = $state('');
  profiles = $state<DelayProfile[]>([]);
  slots = $state<Schema['DelaySlot'][]>([]);
  /** The delay profile chosen per slot in the slot form; 0 is "no delay". */
  slotSelection = $state<Record<MovieSlot, number>>({ '480p': 0, '720p': 0, '1080p': 0, '2160p': 0 });
  draft = $state<DelayDraft>();
  draftError = $state('');
  confirming = $state(0);

  private readonly api;

  constructor(base: string, private readonly unauthenticated: () => void) {
    this.api = createAPI(base);
  }

  async load() {
    const [profiles, slots] = await Promise.allSettled([
      read(this.api.GET('/api/v1/delay-profiles')),
      read(this.api.GET('/api/v1/delay-slots'))
    ]);
    for (const result of [profiles, slots]) {
      if (result.status === 'rejected' && result.reason instanceof APIError) {
        if (result.reason.status === 401) return this.unauthenticated();
        if (result.reason.status === 404 || result.reason.status === 501) {
          this.state = 'unavailable';
          return;
        }
      }
    }
    if (profiles.status === 'fulfilled') this.profiles = profiles.value.items;
    else this.error = `Delay profiles · ${describe(profiles.reason)}`;
    if (slots.status === 'fulfilled') {
      const dirty = this.state === 'ready' && this.slotsDirty;
      this.slots = slots.value.items;
      if (!dirty) this.resetSlots();
    } else {
      this.error = `Slot delays · ${describe(slots.reason)}`;
    }
    this.state = 'ready';
  }

  linked(slot: MovieSlot) {
    return this.slots.find((link) => link.slot === slot)?.delayProfileId ?? 0;
  }

  get slotsDirty() {
    return movieSlots.some((slot) => this.slotSelection[slot] !== this.linked(slot));
  }

  resetSlots() {
    const selection = { ...this.slotSelection };
    for (const slot of movieSlots) selection[slot] = this.linked(slot);
    this.slotSelection = selection;
  }

  startCreate() {
    this.draftError = '';
    this.draft = {
      name: '', preferredProtocol: 'usenet', onlyProtocol: false, usenetDelaySeconds: 0, torrentDelaySeconds: 0,
      bypassIfHighestQuality: false, bypassIfAboveScore: false, bypassMinScore: 0
    };
  }

  startEdit(profile: DelayProfile) {
    this.draftError = '';
    this.draft = {
      id: profile.id, etag: `"${profile.version}"`, name: profile.name, preferredProtocol: profile.preferredProtocol,
      onlyProtocol: profile.onlyProtocol ?? false,
      usenetDelaySeconds: profile.usenetDelaySeconds, torrentDelaySeconds: profile.torrentDelaySeconds,
      bypassIfHighestQuality: profile.bypassIfHighestQuality, bypassIfAboveScore: profile.bypassIfAboveScore,
      bypassMinScore: profile.bypassMinScore
    };
  }

  cancel() {
    this.draft = undefined;
    this.draftError = '';
  }

  async save() {
    const draft = this.draft;
    if (!draft) return;
    const body: Schema['DelayProfileInput'] = {
      name: draft.name.trim(), preferredProtocol: draft.preferredProtocol, onlyProtocol: draft.onlyProtocol,
      usenetDelaySeconds: whole(draft.usenetDelaySeconds), torrentDelaySeconds: whole(draft.torrentDelaySeconds),
      bypassIfHighestQuality: draft.bypassIfHighestQuality, bypassIfAboveScore: draft.bypassIfAboveScore,
      bypassMinScore: Math.trunc(draft.bypassMinScore ?? 0) || 0
    };
    await this.run('save', async () => {
      if (draft.id === undefined) {
        const { data } = await this.call(this.api.POST('/api/v1/delay-profiles', { body }));
        this.notice = `Created ${quoted(data.name)}.`;
      } else {
        const { data } = await this.call(this.api.PUT('/api/v1/delay-profiles/{delayProfileId}', {
          params: { path: { delayProfileId: draft.id }, header: { 'If-Match': draft.etag ?? '' } }, body
        }));
        this.notice = `Saved ${quoted(data.name)}.`;
      }
      this.draft = undefined;
    }, (message, error) => {
      this.draftError = error instanceof APIError && error.status === 412
        ? 'This delay profile was changed elsewhere after you opened it. Cancel and edit it again.'
        : message;
    });
  }

  async remove(profile: DelayProfile) {
    await this.run(`delete:${profile.id}`, async () => {
      await this.call(this.api.DELETE('/api/v1/delay-profiles/{delayProfileId}', {
        params: { path: { delayProfileId: profile.id }, header: { 'If-Match': `"${profile.version}"` } }
      }));
      this.confirming = 0;
      this.notice = `Deleted ${quoted(profile.name)}.`;
    });
  }

  async saveSlots() {
    const changed = movieSlots.filter((slot) => this.slotSelection[slot] !== this.linked(slot));
    if (!changed.length) return;
    await this.run('slots', async () => {
      for (const slot of changed) {
        const id = this.slotSelection[slot];
        await this.call(this.api.PUT('/api/v1/delay-slots/{slot}', {
          params: { path: { slot } }, body: { delayProfileId: id || null }
        }));
      }
      const name = (id: number) => this.profiles.find((profile) => profile.id === id)?.name ?? `Delay profile ${id}`;
      const first = changed[0]!;
      this.notice = changed.length === 1
        ? (this.slotSelection[first] ? `Slot ${first} now delays with ${quoted(name(this.slotSelection[first]))}.` : `Slot ${first} grabs without delay.`)
        : `Updated the delays of slots ${changed.join(', ')}.`;
    });
    this.resetSlots();
  }

  private async run(action: string, work: () => Promise<void>, expected?: (message: string, error: unknown) => void) {
    if (this.busy) return;
    this.busy = action;
    this.notice = '';
    this.error = '';
    try {
      await work();
    } catch (error) {
      if (error instanceof APIError && error.status === 401) this.unauthenticated();
      else if (expected && error instanceof APIError && error.status >= 400 && error.status < 500) expected(describe(error), error);
      else this.error = describe(error);
    } finally {
      this.busy = '';
    }
    await this.load();
  }

  private async call<T>(pending: Promise<Result<T>>): Promise<{ data: T; response: Response }> {
    const { data, error, response } = await pending;
    if (!response.ok) throw new APIError(response.status, error);
    return { data: data as T, response };
  }
}
