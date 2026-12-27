import { APIError, createAPI, describe, read, readPages, type Schema } from '$lib/api';
import { conditionKind, movieSlots, type ConditionType, type MovieSlot } from './labels';

type Quality = Schema['Quality'];
type Profile = Schema['QualityProfile'];
type Format = Schema['CustomFormat'];
type Item = Schema['QualityProfileItem'];
type Result<T> = { data?: T; error?: Schema['Problem']; response: Response };

export const unavailableMessage = 'Quality profiles are not available on this server yet.';

/** Editor state for a quality profile. `items` stay worst first, as the API orders them. */
export type ProfileDraft = {
  id?: number;
  etag?: string;
  name: string;
  description: string;
  items: Item[];
  cutoff: string;
  upgradesAllowed: boolean;
  minFormatScore: number | null;
  upgradeUntilScore: number | null;
  upgradeScoreIncrement: number | null;
  language: string;
  /** Score per custom format id; zero means the format does not affect the score. */
  scores: Record<number, number | null>;
};

export type ConditionDraft = {
  key: number;
  name: string;
  type: ConditionType;
  negate: boolean;
  required: boolean;
  /** Patterns one per line for text types, comma-separated values for enumerated types. */
  text: string;
  min: number | null;
  max: number | null;
};

export type FormatDraft = {
  id?: number;
  etag?: string;
  name: string;
  description: string;
  includeInRename: boolean;
  conditions: ConditionDraft[];
};

function unavailable(error: unknown) {
  return error instanceof APIError && (error.status === 404 || error.status === 501 || error.problem?.code === 'not_implemented');
}

function quoted(name: string) {
  return `“${name}”`;
}

function etagOf(response: Response, version: number) {
  return response.headers.get('ETag') ?? `"${version}"`;
}

function integer(value: number | null, fallback: number) {
  return value === null || value === undefined || Number.isNaN(value) ? fallback : Math.trunc(value);
}

let conditionKeys = 0;

function conditionDraft(condition?: Schema['CustomFormatCondition']): ConditionDraft {
  const type = condition?.type ?? 'release_title';
  const kind = conditionKind(type);
  return {
    key: ++conditionKeys,
    name: condition?.name ?? '',
    type,
    negate: condition?.negate ?? false,
    required: condition?.required ?? false,
    text: kind === 'text' ? (condition?.patterns ?? []).join('\n') : (condition?.values ?? []).join(', '),
    min: condition?.min ?? null,
    max: condition?.max ?? null
  };
}

function conditionInput(draft: ConditionDraft): Schema['CustomFormatCondition'] {
  const base = { name: draft.name.trim(), type: draft.type, negate: draft.negate, required: draft.required };
  switch (conditionKind(draft.type)) {
    case 'text':
      return { ...base, patterns: draft.text.split('\n').map((line) => line.trim()).filter(Boolean) };
    case 'values':
      return { ...base, values: draft.text.split(',').map((value) => value.trim()).filter(Boolean) };
    case 'range':
      return {
        ...base,
        ...(draft.min === null || Number.isNaN(draft.min) ? {} : { min: draft.min }),
        ...(draft.max === null || Number.isNaN(draft.max) ? {} : { max: draft.max })
      };
  }
}

/**
 * Client state for the profiles page: quality profiles, custom formats, the
 * slot links and the blocklist. A 404 or 501 from the profile endpoints marks
 * the feature unavailable instead of failing the dashboard.
 */
export class Profiles {
  state = $state<'idle' | 'loading' | 'ready' | 'unavailable'>('idle');
  busy = $state('');
  notice = $state('');
  error = $state('');
  loadErrors = $state<string[]>([]);

  qualities = $state<Quality[]>([]);
  profiles = $state<Profile[]>([]);
  formats = $state<Format[]>([]);
  slots = $state<Schema['SlotProfile'][]>([]);
  /** The profile chosen per slot in the slot form; 0 is "not linked". */
  slotSelection = $state<Record<MovieSlot, number>>({ '480p': 0, '720p': 0, '1080p': 0, '2160p': 0 });
  slotError = $state('');
  /** TV profiles (mediaKind tv) and every TV slot with its default profile (PRF-084). */
  tvProfiles = $state<Profile[]>([]);
  tvSlots = $state<Schema['TVSlotProfile'][]>([]);
  /** The profile chosen per TV slot definition id; 0 is the built-in profile. */
  tvSelection = $state<Record<string, number>>({});
  tvError = $state('');

  blocklist = $state<Schema['BlocklistEntry'][]>([]);
  blocklistState = $state<'hidden' | 'ready' | 'unavailable'>('hidden');

  profileDraft = $state<ProfileDraft>();
  profileError = $state('');
  formatDraft = $state<FormatDraft>();
  formatError = $state('');

  /**
   * Custom-format test state (PRF-090, PRF-095): `draft` for the editor's
   * unsaved conditions, `format:<id>` for a stored format's own tests.
   */
  formatTest = $state<{ key: string; result?: Schema['ProfileFormatTest']; error?: string }>();
  testTitles = $state('');
  testDomain = $state<Schema['ProfileTestDomain']>('movie');

  /** `profile:<id>` or `format:<id>` awaiting a delete confirmation. */
  confirming = $state('');
  deleteError = $state<{ key: string; message: string }>();

  private readonly api;

  constructor(
    base: string,
    private readonly unauthenticated: () => void,
    private readonly allowed: (permission: string) => boolean
  ) {
    this.api = createAPI(base);
  }

  formatName(id: number) {
    return this.formats.find((format) => format.id === id)?.name ?? `Format ${id}`;
  }

  /** Allowed items of a profile or draft, best first. */
  allowedItems(items: Item[]) {
    return items.filter((item) => item.allowed).reverse();
  }

  async load() {
    this.state = 'loading';
    await this.refresh();
  }

  async refresh() {
    if (this.state === 'idle' || this.state === 'unavailable') return;
    const showBlocklist = this.allowed('activity:read');
    const [qualities, profiles, formats, slots, blocklist, tvProfiles, tvSlots] = await Promise.allSettled([
      read(this.api.GET('/api/v1/qualities')),
      read(this.api.GET('/api/v1/quality-profiles')),
      read(this.api.GET('/api/v1/custom-formats')),
      read(this.api.GET('/api/v1/slot-profiles')),
      showBlocklist
        ? readPages((cursor) => read(this.api.GET('/api/v1/blocklist', { params: { query: { cursor } } })))
        : Promise.resolve(undefined),
      read(this.api.GET('/api/v1/quality-profiles', { params: { query: { mediaKind: 'tv' } } })),
      read(this.api.GET('/api/v1/tv-slot-profiles'))
    ]);
    const results = [qualities, profiles, formats, slots, blocklist, tvProfiles, tvSlots];
    if (results.some((result) => result.status === 'rejected' && result.reason instanceof APIError && result.reason.status === 401)) {
      this.unauthenticated();
      return;
    }
    if ([qualities, profiles].some((result) => result.status === 'rejected' && unavailable(result.reason))) {
      this.state = 'unavailable';
      return;
    }
    const errors: string[] = [];
    if (qualities.status === 'fulfilled') this.qualities = qualities.value.items;
    else errors.push(`Qualities · ${describe(qualities.reason)}`);
    if (profiles.status === 'fulfilled') this.profiles = profiles.value.items;
    else errors.push(`Quality profiles · ${describe(profiles.reason)}`);
    if (formats.status === 'fulfilled') this.formats = formats.value.items;
    else errors.push(`Custom formats · ${describe(formats.reason)}`);
    if (slots.status === 'fulfilled') {
      const dirty = this.slotsDirty;
      this.slots = slots.value.items;
      if (!dirty || this.state === 'loading') this.resetSlots();
    } else {
      errors.push(`Slot links · ${describe(slots.reason)}`);
    }
    if (tvProfiles.status === 'fulfilled') this.tvProfiles = tvProfiles.value.items;
    else errors.push(`TV quality profiles · ${describe(tvProfiles.reason)}`);
    if (tvSlots.status === 'fulfilled') {
      const dirty = this.tvDirty;
      this.tvSlots = tvSlots.value.items;
      if (!dirty || this.state === 'loading') this.resetTVSlots();
    } else {
      errors.push(`TV slot links · ${describe(tvSlots.reason)}`);
    }
    if (!showBlocklist) {
      this.blocklistState = 'hidden';
    } else if (blocklist.status === 'fulfilled') {
      this.blocklist = blocklist.value ?? [];
      this.blocklistState = 'ready';
    } else if (unavailable(blocklist.reason)) {
      this.blocklistState = 'unavailable';
    } else {
      errors.push(`Blocklist · ${describe(blocklist.reason)}`);
    }
    this.loadErrors = errors;
    this.state = 'ready';
  }

  // Quality profiles.

  startCreateProfile(source?: Profile) {
    this.formatDraft = undefined;
    this.profileError = '';
    const scores: Record<number, number | null> = {};
    for (const format of this.formats) scores[format.id] = 0;
    for (const entry of source?.formatScores ?? []) scores[entry.formatId] = entry.score;
    this.profileDraft = {
      name: source ? `${source.name} copy` : '',
      description: source?.description ?? '',
      items: source ? this.mergeItems(source.items) : this.qualities.map((quality) => ({
        name: quality.id, qualities: [quality.id], allowed: false
      })),
      cutoff: source?.cutoff ?? '',
      upgradesAllowed: source?.upgradesAllowed ?? true,
      minFormatScore: source?.minFormatScore ?? 0,
      upgradeUntilScore: source?.upgradeUntilScore ?? 0,
      upgradeScoreIncrement: source?.upgradeScoreIncrement ?? 1,
      language: source?.language ?? '',
      scores
    };
  }

  async startEditProfile(profile: Profile) {
    await this.run(`edit-profile:${profile.id}`, async () => {
      const { data, response } = await this.call(this.api.GET('/api/v1/quality-profiles/{profileId}', {
        params: { path: { profileId: profile.id } }
      }));
      this.startCreateProfile(data);
      this.profileDraft = { ...this.profileDraft!, id: data.id, etag: etagOf(response, data.version), name: data.name };
    });
  }

  cancelProfile() {
    this.profileDraft = undefined;
    this.profileError = '';
  }

  /** Allow or disallow an item; the cutoff moves to an allowed item when its own is disallowed. */
  toggleItem(name: string, allowed: boolean) {
    const draft = this.profileDraft;
    if (!draft) return;
    draft.items = draft.items.map((item) => item.name === name ? { ...item, allowed } : item);
    const best = this.allowedItems(draft.items);
    if (!best.some((item) => item.name === draft.cutoff)) draft.cutoff = best[0]?.name ?? '';
  }

  /** Move an item one place towards the best (`better`) or worst end of the order. */
  moveItem(name: string, direction: 'better' | 'worse') {
    const draft = this.profileDraft;
    if (!draft) return;
    const index = draft.items.findIndex((item) => item.name === name);
    const target = direction === 'better' ? index + 1 : index - 1;
    if (index < 0 || target < 0 || target >= draft.items.length) return;
    const items = [...draft.items];
    [items[index], items[target]] = [items[target]!, items[index]!];
    draft.items = items;
  }

  async saveProfile() {
    const draft = this.profileDraft;
    if (!draft || this.busy) return;
    this.profileError = '';
    const name = draft.name.trim();
    if (!name) {
      this.profileError = 'Enter a profile name.';
      return;
    }
    if (!draft.items.some((item) => item.allowed)) {
      this.profileError = 'Allow at least one quality.';
      return;
    }
    const increment = integer(draft.upgradeScoreIncrement, 1);
    if (increment < 1) {
      this.profileError = 'The upgrade score increment must be at least 1.';
      return;
    }
    const language = draft.language.trim();
    const body: Schema['QualityProfileInput'] = {
      name,
      ...(draft.description.trim() ? { description: draft.description.trim() } : {}),
      items: draft.items.map((item) => ({ name: item.name, qualities: [...item.qualities], allowed: item.allowed })),
      cutoff: draft.cutoff,
      upgradesAllowed: draft.upgradesAllowed,
      minFormatScore: integer(draft.minFormatScore, 0),
      upgradeUntilScore: integer(draft.upgradeUntilScore, 0),
      upgradeScoreIncrement: increment,
      ...(language ? { language } : {}),
      formatScores: Object.entries(draft.scores)
        .map(([formatId, score]) => ({ formatId: Number(formatId), score: integer(score, 0) }))
        .filter((entry) => entry.score !== 0 && this.formats.some((format) => format.id === entry.formatId))
    };
    await this.save('profile', async () => {
      if (draft.id === undefined) {
        const { data } = await this.call(this.api.POST('/api/v1/quality-profiles', { body }));
        this.notice = `Created ${quoted(data.name)}.`;
      } else {
        const { data } = await this.call(this.api.PUT('/api/v1/quality-profiles/{profileId}', {
          params: { path: { profileId: draft.id }, header: { 'If-Match': draft.etag ?? '' } },
          body
        }));
        this.notice = `Saved ${quoted(data.name)}.`;
      }
      this.profileDraft = undefined;
    }, (message) => { this.profileError = message; });
  }

  async deleteProfile(profile: Profile) {
    const key = `profile:${profile.id}`;
    this.confirming = '';
    await this.run(`delete:${key}`, async () => {
      const { response } = await this.call(this.api.GET('/api/v1/quality-profiles/{profileId}', {
        params: { path: { profileId: profile.id } }
      }));
      await this.call(this.api.DELETE('/api/v1/quality-profiles/{profileId}', {
        params: { path: { profileId: profile.id }, header: { 'If-Match': etagOf(response, profile.version) } }
      }));
      if (this.profileDraft?.id === profile.id) this.profileDraft = undefined;
      this.notice = `Deleted ${quoted(profile.name)}.`;
    }, (message) => { this.deleteError = { key, message }; });
  }

  // Custom formats.

  startCreateFormat(source?: Format) {
    this.profileDraft = undefined;
    this.formatError = '';
    this.formatDraft = {
      name: source ? `${source.name} copy` : '',
      description: source?.description ?? '',
      includeInRename: source?.includeInRename ?? false,
      conditions: source?.conditions.length ? source.conditions.map((condition) => conditionDraft(condition)) : [conditionDraft()]
    };
  }

  async startEditFormat(format: Format) {
    await this.run(`edit-format:${format.id}`, async () => {
      const { data, response } = await this.call(this.api.GET('/api/v1/custom-formats/{formatId}', {
        params: { path: { formatId: format.id } }
      }));
      this.startCreateFormat(data);
      this.formatDraft = { ...this.formatDraft!, id: data.id, etag: etagOf(response, data.version), name: data.name };
    });
  }

  cancelFormat() {
    this.formatDraft = undefined;
    this.formatError = '';
  }

  addCondition() {
    this.formatDraft?.conditions.push(conditionDraft());
  }

  removeCondition(key: number) {
    const draft = this.formatDraft;
    if (draft) draft.conditions = draft.conditions.filter((condition) => condition.key !== key);
  }

  /** Runs the editor's unsaved conditions against the typed titles. */
  async testFormatDraft() {
    const draft = this.formatDraft;
    if (!draft) return;
    const titles = this.testTitles.split('\n').map((line) => line.trim()).filter(Boolean).slice(0, 200)
      .map((title) => ({ title }));
    if (!titles.length) {
      this.formatTest = { key: 'draft', error: 'Enter at least one release title to test.' };
      return;
    }
    await this.runFormatTest('draft', {
      domain: this.testDomain,
      titles,
      format: {
        name: draft.name.trim() || 'Draft',
        includeInRename: draft.includeInRename,
        conditions: draft.conditions.map(conditionInput)
      }
    });
  }

  /** Runs a stored format's own tests (built-in tests of a linked database). */
  async testFormat(format: Format) {
    await this.runFormatTest(`format:${format.id}`, { domain: this.testDomain, formatId: format.id });
  }

  private async runFormatTest(key: string, body: Schema['ProfileFormatTestRequest']) {
    this.formatTest = { key };
    await this.run(`test:${key}`, async () => {
      const { data } = await this.call(this.api.POST('/api/v1/profiles/test/custom-format', { body }));
      this.formatTest = { key, result: data };
    }, (message) => { this.formatTest = { key, error: message }; });
  }

  async saveFormat() {
    const draft = this.formatDraft;
    if (!draft || this.busy) return;
    this.formatError = '';
    const name = draft.name.trim();
    if (!name) {
      this.formatError = 'Enter a custom format name.';
      return;
    }
    if (draft.conditions.some((condition) => !condition.name.trim())) {
      this.formatError = 'Name every condition.';
      return;
    }
    const body: Schema['CustomFormatInput'] = {
      name,
      ...(draft.description.trim() ? { description: draft.description.trim() } : {}),
      includeInRename: draft.includeInRename,
      conditions: draft.conditions.map(conditionInput)
    };
    await this.save('format', async () => {
      if (draft.id === undefined) {
        const { data } = await this.call(this.api.POST('/api/v1/custom-formats', { body }));
        this.notice = `Created ${quoted(data.name)}.`;
      } else {
        const { data } = await this.call(this.api.PUT('/api/v1/custom-formats/{formatId}', {
          params: { path: { formatId: draft.id }, header: { 'If-Match': draft.etag ?? '' } },
          body
        }));
        this.notice = `Saved ${quoted(data.name)}.`;
      }
      this.formatDraft = undefined;
    }, (message) => { this.formatError = message; });
  }

  async deleteFormat(format: Format) {
    const key = `format:${format.id}`;
    this.confirming = '';
    await this.run(`delete:${key}`, async () => {
      const { response } = await this.call(this.api.GET('/api/v1/custom-formats/{formatId}', {
        params: { path: { formatId: format.id } }
      }));
      await this.call(this.api.DELETE('/api/v1/custom-formats/{formatId}', {
        params: { path: { formatId: format.id }, header: { 'If-Match': etagOf(response, format.version) } }
      }));
      if (this.formatDraft?.id === format.id) this.formatDraft = undefined;
      this.notice = `Deleted ${quoted(format.name)}.`;
    }, (message) => { this.deleteError = { key, message }; });
  }

  requestDelete(key: string) {
    this.confirming = key;
    this.deleteError = undefined;
  }

  cancelDelete() {
    this.confirming = '';
  }

  // Slot links.

  linkedProfile(slot: MovieSlot) {
    return this.slots.find((link) => link.slot === slot)?.profileId ?? 0;
  }

  get slotsDirty() {
    return movieSlots.some((slot) => this.slotSelection[slot] !== this.linkedProfile(slot));
  }

  resetSlots() {
    const selection = { ...this.slotSelection };
    for (const slot of movieSlots) selection[slot] = this.linkedProfile(slot);
    this.slotSelection = selection;
    this.slotError = '';
  }

  async saveSlots() {
    const changed = movieSlots.filter((slot) => this.slotSelection[slot] && this.slotSelection[slot] !== this.linkedProfile(slot));
    if (!changed.length) return;
    this.slotError = '';
    await this.run('slots', async () => {
      for (const slot of changed) {
        await this.call(this.api.PUT('/api/v1/slot-profiles/{slot}', {
          params: { path: { slot } },
          body: { profileId: this.slotSelection[slot] }
        }));
      }
      this.notice = changed.length === 1
        ? `Slot ${changed[0]} now uses ${quoted(this.profileName(this.slotSelection[changed[0]!]))}.`
        : `Updated the profiles of slots ${changed.join(', ')}.`;
    }, (message) => { this.slotError = message; });
    if (!this.slotError) this.resetSlots();
  }

  // TV slot links.

  tvLinked(slotDefinitionId: string) {
    return this.tvSlots.find((link) => link.slotDefinitionId === slotDefinitionId)?.profileId ?? 0;
  }

  get tvDirty() {
    return this.tvSlots.some((link) => (this.tvSelection[link.slotDefinitionId] ?? 0) !== (link.profileId ?? 0));
  }

  resetTVSlots() {
    const selection: Record<string, number> = {};
    for (const link of this.tvSlots) selection[link.slotDefinitionId] = link.profileId ?? 0;
    this.tvSelection = selection;
    this.tvError = '';
  }

  async saveTVSlots() {
    const changed = this.tvSlots.filter((link) => {
      const chosen = this.tvSelection[link.slotDefinitionId] ?? 0;
      return chosen !== 0 && chosen !== (link.profileId ?? 0);
    });
    if (!changed.length) return;
    this.tvError = '';
    await this.run('tv-slots', async () => {
      for (const link of changed) {
        await this.call(this.api.PUT('/api/v1/tv-slot-profiles/{slotDefinitionId}', {
          params: { path: { slotDefinitionId: link.slotDefinitionId } },
          body: { profileId: this.tvSelection[link.slotDefinitionId]! }
        }));
      }
      this.notice = changed.length === 1
        ? `TV slot ${changed[0]!.slot} now uses ${quoted(this.tvProfileName(this.tvSelection[changed[0]!.slotDefinitionId]!))}.`
        : `Updated the profiles of TV slots ${changed.map((link) => link.slot).join(', ')}.`;
    }, (message) => { this.tvError = message; });
    if (!this.tvError) await this.refresh();
  }

  tvProfileName(id: number) {
    return this.tvProfiles.find((profile) => profile.id === id)?.name ?? `Profile ${id}`;
  }

  profileName(id: number) {
    return this.profiles.find((profile) => profile.id === id)?.name ?? `Profile ${id}`;
  }

  // Blocklist.

  async removeBlocklisted(entry: Schema['BlocklistEntry']) {
    await this.run(`unblock:${entry.id}`, async () => {
      await this.call(this.api.DELETE('/api/v1/blocklist/{entryId}', { params: { path: { entryId: entry.id } } }));
      this.notice = `Removed ${quoted(entry.title)} from the blocklist.`;
    });
  }

  /** Sets (a time) or clears (null, permanent) an entry's expiry (DLD-091). */
  async setBlocklistExpiry(entry: Schema['BlocklistEntry'], expiresAt: string | null) {
    await this.run(`expiry:${entry.id}`, async () => {
      await this.call(
        this.api.PATCH('/api/v1/blocklist/{entryId}', { params: { path: { entryId: entry.id } }, body: { expiresAt } }),
      );
      this.notice = expiresAt
        ? `${quoted(entry.title)} stays blocklisted until ${new Date(expiresAt).toLocaleString()}.`
        : `${quoted(entry.title)} is now blocklisted permanently.`;
    });
  }

  /** A save: 409, 412 and 422 problems belong to the editor, other failures to the page. */
  private async save(kind: 'profile' | 'format', work: () => Promise<void>, show: (message: string) => void) {
    await this.run(`save-${kind}`, work, (message, error) => {
      if (error instanceof APIError && error.status === 412) {
        show(`This ${kind === 'profile' ? 'profile' : 'custom format'} was changed in another tab or session after ` +
          'you opened it, so your changes were not saved. Cancel and edit it again to load the latest version.');
      } else {
        show(message);
      }
    });
  }

  /**
   * Runs one action. Client errors (4xx except 401) go to `expected` when given,
   * so editors can show the server's problem detail next to the form.
   */
  private async run(action: string, work: () => Promise<void>, expected?: (message: string, error: unknown) => void) {
    if (this.busy) return;
    this.busy = action;
    this.notice = '';
    this.error = '';
    this.deleteError = undefined;
    try {
      await work();
    } catch (error) {
      if (error instanceof APIError && error.status === 401) this.unauthenticated();
      else if (expected && error instanceof APIError && error.status >= 400 && error.status < 500) expected(describe(error), error);
      else this.error = describe(error);
    } finally {
      this.busy = '';
    }
    await this.refresh();
  }

  private mergeItems(items: Item[]) {
    const present = new Set(items.flatMap((item) => item.qualities));
    const missing = this.qualities.filter((quality) => !present.has(quality.id))
      .map((quality) => ({ name: quality.id, qualities: [quality.id], allowed: false }));
    return [...missing, ...items.map((item) => ({ ...item, qualities: [...item.qualities] }))];
  }

  private async call<T>(pending: Promise<Result<T>>): Promise<{ data: T; response: Response }> {
    const { data, error, response } = await pending;
    if (!response.ok) throw new APIError(response.status, error);
    return { data: data as T, response };
  }
}
