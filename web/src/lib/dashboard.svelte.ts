import { APIError, createAPI, describe, followProviderLogout, read, readPages, request, unreachable, type Schema } from './api';
import { connectivity } from './connectivity.svelte';
import { loadSnapshot, saveSnapshot, nativeTransportAvailable } from './snapshot';
import { HealthPanel, healthEventTypes } from './health/health.svelte';
import { Naming, namingEventTypes } from './naming.svelte';

export const fixtureId = 'fixture:lantern-harbor';
const eventTypes = ['resource.changed', 'job', 'search.indexer_completed', 'reset', 'message', 'principal.changed', 'plugin.changed', ...namingEventTypes, ...healthEventTypes];
const pageSize = 100;

/**
 * A principal without library:read or activity:read, such as a Requester,
 * still uses the app (requests, security): a refused movie read is an empty
 * list, not an unavailable server.
 */
function withoutLibrary(error: unknown): never[] {
  if (error instanceof APIError && error.status === 403) return [];
  throw error;
}
const jobLimit = 12;
/** How often the desktop app's offline snapshot is rewritten at most (API-103). */
const snapshotInterval = 60_000;

export class Dashboard {
  session = $state<'loading' | 'sign-in' | 'ready' | 'unavailable'>('loading');
  meta = $state<Schema['Meta']>();
  streamState = $state<'connecting' | 'live' | 'polling'>('connecting');
  items = $state<Schema['Item'][]>([]);
  downloads = $state<Schema['Download'][]>([]);
  waitingMovies = $state<Schema['WantedItem'][]>([]);
  waitingMoviesCursor = $state<string | null>(null);
  waitingMoviesLoading = $state(false);
  waitingMoviesError = $state('');
  releases = $state<Schema['ReleaseResult'][]>([]);
  searchId = $state('');
  searchOutcome = $state<Schema['IndexerCompletedEvent']>();
  movieLookup = $state<Schema['MovieMetadataResults']>();
  movieLookupError = $state('');
  grabbed = $state<string[]>([]);
  jobsRevision = $state(0);
  jobs = $state<Schema['Job'][]>([]);
  jobIds = $state<string[]>([]);
  busy = $state('');
  notice = $state('');
  actionError = $state('');
  loadErrors = $state<string[]>([]);
  refreshing = $state(false);
  adoptionScan = $state<Schema['LibraryAdoptionScan']>();
  adoptionDrafts = $state<Record<string, Schema['LibraryAdoptionConfirmation']>>({});
  settingsPreview = $state<Schema['SettingsPreview']>();
  settingsPreviewSource = $state<Schema['SettingsSource']>('radarr');
  /** Set while the views come from the desktop app's saved snapshot (API-103). */
  snapshotAt = $state<string>();

  readonly naming: Naming;
  readonly health: HealthPanel;
  private readonly api;
  private source?: EventSource;
  /** Counts plugin.changed and reset events; the plug-in panel reloads when it changes. */
  pluginRevision = $state(0);
  private timer?: number;
  private disposed = false;
  private refreshAgain = false;
  private lastRefresh = 0;
  private streamRetryAt = 0;
  private revision = 0;
  private searchEvents = new Map<string, Schema['IndexerCompletedEvent']>();
  private retryKeys = new Map<string, string>();
  private lastSnapshot = 0;
  private readonly stopRestore: () => void;

  constructor(private readonly base: string) {
    this.api = createAPI(base);
    this.stopRestore = connectivity.onRestore(() => this.restored());
    this.naming = new Naming(base, () => this.signInRequired());
    this.health = new HealthPanel(base, () => this.signInRequired());
  }

  async loadMeta() {
    this.meta = await read(this.api.GET('/api/v1/meta'));
  }

  async connect() {
    // A snapshot stays on screen while the live views load.
    if (!this.snapshotAt) this.session = 'loading';
    this.actionError = '';
    try {
      await this.loadMeta();
      if (this.disposed) return;
      if (!this.meta?.setupComplete) {
        this.session = 'sign-in';
        return;
      }
      const items = await this.getItems().catch(withoutLibrary);
      if (this.disposed) return;
      if (this.snapshotAt) this.clearSnapshot();
      this.items = items;
      this.restore();
      this.session = 'ready';
      this.startUpdates();
      void this.refresh();
      void this.health.refresh();
    } catch (error) {
      if (this.disposed) return;
      if (error instanceof APIError && error.status === 401) {
        this.signInRequired();
      } else if (unreachable(error) && (this.snapshotAt || await this.showSnapshot())) {
        // The saved views stay read-only until the server answers.
      } else {
        this.session = 'unavailable';
        this.actionError = describe(error);
      }
    }
  }

  /** Shows the desktop app's saved views of an unreachable server (API-103). */
  private async showSnapshot() {
    const snapshot = await loadSnapshot().catch(() => undefined);
    if (!snapshot || this.disposed) return false;
    this.meta = snapshot.meta;
    this.items = snapshot.items;
    this.downloads = snapshot.downloads;
    this.jobs = snapshot.jobs;
    this.snapshotAt = snapshot.savedAt;
    this.session = 'ready';
    connectivity.markOffline();
    return true;
  }

  private clearSnapshot() {
    this.snapshotAt = undefined;
    this.downloads = [];
    this.jobs = [];
  }

  /** The server answers again: reload what was shown during the outage. */
  private restored() {
    if (this.disposed) return;
    if (this.snapshotAt || this.session === 'unavailable') void this.connect();
    else if (this.session === 'ready') void this.refresh();
  }

  private persistSnapshot() {
    if (!nativeTransportAvailable() || !this.meta || Date.now() - this.lastSnapshot < snapshotInterval) return;
    this.lastSnapshot = Date.now();
    const { meta, items, downloads, jobs } = this;
    void saveSnapshot($state.snapshot({ meta, items, downloads, jobs })).catch(() => {
      // The live views work without a saved snapshot.
    });
  }

  async login(username: string, password: string) {
    if (this.busy) return;
    this.busy = 'login';
    this.actionError = '';
    this.notice = '';
    try {
      await request(this.api.POST('/api/v1/auth/login', { body: { username, password } }));
      await this.connect();
    } catch (error) {
      this.actionError = describe(error);
    } finally {
      this.busy = '';
    }
  }

  async logout() {
    if (this.busy || this.session !== 'ready') return;
    this.busy = 'logout';
    this.actionError = '';
    this.notice = '';
    // Close the live stream first so no event arrives for a session being ended.
    this.stopUpdates();
    let ended: { endSessionUrl?: string } | undefined;
    try {
      ended = await request(this.api.POST('/api/v1/auth/logout'));
    } catch (error) {
      // 401: the session had already ended, so the outcome is the same.
      if (!(error instanceof APIError && error.status === 401)) {
        this.actionError = describe(error);
        if (!this.disposed) this.startUpdates();
        return;
      }
    } finally {
      this.busy = '';
    }
    this.forget();
    this.clearSession();
    this.notice = 'You signed out.';
    if (followProviderLogout(ended)) return;
  }

  async findMovies(title: string) {
    const q = title.trim();
    if (!q || this.busy || this.session !== 'ready') return;

    this.busy = 'movie-lookup';
    this.movieLookup = undefined;
    this.movieLookupError = '';
    this.actionError = '';
    this.notice = '';
    try {
      const result = await read(this.api.GET('/api/v1/metadata/movies/search', {
        params: { query: { q } }
      }));
      if (!this.disposed && this.session === 'ready') this.movieLookup = result;
    } catch (error) {
      if (this.disposed || this.session !== 'ready') return;
      if (error instanceof APIError && error.status === 401) {
        this.signInRequired();
      } else {
        this.movieLookupError = describe(error);
      }
    } finally {
      this.busy = '';
    }
  }

  async monitor(metadataId = fixtureId, minimumAvailability?: Schema['MovieMinimumAvailability']) {
    await this.act(`monitor:${metadataId}`, async (header) => {
      const item = await read(this.api.POST('/api/v1/items', {
        params: { header },
        body: { metadataId, minimumAvailability }
      }));
      this.items = [...this.items.filter((current) => current.id !== item.id), item];
      this.notice = `Monitoring ${item.title}.`;
    });
  }

  async setMovieAvailability(itemId: string, minimumAvailability: Schema['MovieMinimumAvailability']) {
    await this.act(`availability:${itemId}`, async () => {
      await request(this.api.PUT('/api/v1/items/{itemId}/availability', {
        params: { path: { itemId } },
        body: { minimumAvailability }
      }));
      this.items = await this.getItems();
      this.notice = 'Minimum availability updated.';
    });
  }

  async clearSearchHold(itemSlotId: number) {
    await this.act(`search-again:${itemSlotId}`, async () => {
      await request(this.api.POST('/api/v1/library/item-slots/{itemSlotId}/search-again', {
        params: { path: { itemSlotId } }
      }));
      this.items = await this.getItems();
      this.notice = 'Automatic search resumed.';
    });
  }

  async search(itemId: string) {
    await this.act(`search:${itemId}`, async (header) => {
      const { searchId } = await read(this.api.POST('/api/v1/searches', {
        params: { header },
        body: { itemId }
      }));
      this.searchId = searchId;
      this.releases = [];
      this.grabbed = [];
      this.searchOutcome = this.searchEvents.get(searchId);
      this.remember();
      this.items = this.items.map((item) => item.id === itemId ? { ...item, searchHold: false } : item);
      this.notice = 'Search queued.';
    });
  }

  async grab(release: Schema['ReleaseResult']) {
    const searchId = this.searchId;
    if (!searchId || !release.accepted || this.grabbed.includes(release.id)) return;

    await this.act(`grab:${searchId}:${release.id}`, async (header) => {
      const job = await read(this.api.POST('/api/v1/searches/{searchId}/results/{resultId}/grab', {
        params: { header, path: { searchId, resultId: release.id } }
      }));
      this.grabbed = [...this.grabbed, release.id];
      this.track(job);
      this.notice = 'Grab queued.';
    });
  }

  async retryMovieImport(download: Schema['Download']) {
    await this.act(`retry-movie-import:${download.id}:${download.version}`, async (header) => {
      const job = await read(this.api.POST('/api/v1/downloads/{downloadId}/retry-import', {
        params: { header, path: { downloadId: download.id } },
        body: { version: download.version }
      }));
      this.track(job);
      this.notice = 'Import retry queued.';
    });
  }

  async failDownload(download: Schema['Download'], options: { blocklist: boolean; search: boolean }) {
    await this.act(`fail:${download.id}:${download.version}:${options.blocklist}:${options.search}`, async (header) => {
      await read(this.api.POST('/api/v1/downloads/{downloadId}/fail', {
        params: { header, path: { downloadId: download.id } },
        body: { version: download.version, ...options }
      }));
      this.notice = `Failed ${download.releaseTitle}.`;
    });
  }

  async removeDownload(download: Schema['Download'], options: { deleteData: boolean }) {
    await this.act(`remove:${download.id}:${download.version}:${options.deleteData}`, async (header) => {
      await read(this.api.POST('/api/v1/downloads/{downloadId}/remove', {
        params: { header, path: { downloadId: download.id } },
        body: { version: download.version, ...options }
      }));
      this.notice = `Removed ${download.releaseTitle}.`;
    });
  }

  async ignoreDownload(download: Schema['Download']) {
    await this.act(`ignore:${download.id}:${download.version}`, async (header) => {
      await read(this.api.POST('/api/v1/downloads/{downloadId}/ignore', {
        params: { header, path: { downloadId: download.id } },
        body: { version: download.version }
      }));
      this.notice = `Ignored ${download.releaseTitle}.`;
    });
  }

  async reindex() {
    await this.act('reindex', async (header) => {
      const job = await read(this.api.POST('/api/v1/library/reindex', { params: { header } }));
      this.track(job);
      this.notice = 'Reindex queued.';
    });
  }

  async findJob(jobId: string) {
    if (!jobId) return;
    await this.act('job-lookup', async () => {
      this.track(await this.getJob(jobId));
    });
  }

  async scanAdoption() {
    if (this.busy || this.session !== 'ready') return;
    this.busy = 'adoption-scan';
    this.actionError = '';
    this.notice = '';
    try {
      const scan = await read(this.api.POST('/api/v1/library/adoption/scan'));
      this.adoptionScan = scan;
      this.adoptionDrafts = Object.fromEntries(scan.candidates.map((candidate) => [
        candidate.id,
        {
          candidateId: candidate.id,
          title: candidate.title,
          year: candidate.year,
          slot: candidate.slot,
          metadataId: candidate.metadataId
        }
      ]));
      const issueNote = scan.issues.length ? ` ${scan.issues.length} scan issue(s) need review.` : '';
      this.notice = `Found ${scan.candidates.length} adoption candidate(s).${issueNote}`;
    } catch (error) {
      if (error instanceof APIError && error.status === 401) {
        this.signInRequired();
      } else {
        this.actionError = describe(error);
      }
    } finally {
      this.busy = '';
    }
  }

  adoptionReady(candidate: Schema['LibraryAdoptionCandidate']) {
    const draft = this.adoptionDrafts[candidate.id];
    if (!draft?.title.trim() || !draft.slot.trim()) return false;
    if (draft.year < 1880 || draft.year > 2100) return false;
    if (candidate.match === 'ambiguous') {
      return Boolean(draft.metadataId?.trim());
    }
    return true;
  }

  async confirmAdoption(candidate: Schema['LibraryAdoptionCandidate']) {
    const draft = this.adoptionDrafts[candidate.id];
    if (!draft || !this.adoptionReady(candidate)) return;
    const body: Schema['LibraryAdoptionConfirmation'] = {
      candidateId: draft.candidateId,
      title: draft.title.trim(),
      year: draft.year,
      slot: draft.slot.trim(),
      ...(draft.metadataId?.trim() ? { metadataId: draft.metadataId.trim() } : {})
    };
    await this.act(`adoption-confirm:${candidate.id}`, async () => {
      const item = await read(this.api.POST('/api/v1/library/adoption/confirm', { body }));
      this.items = [...this.items.filter((entry) => entry.id !== item.id), item];
      this.adoptionScan = {
        candidates: this.adoptionScan?.candidates.filter((entry) => entry.id !== candidate.id) ?? [],
        issues: this.adoptionScan?.issues ?? []
      };
      const { [candidate.id]: _, ...rest } = this.adoptionDrafts;
      this.adoptionDrafts = rest;
      this.notice = `Adopted ${item.title} in place.`;
    });
  }

  async loadSettingsPreview(source: Schema['SettingsSource'] = this.settingsPreviewSource) {
    if (this.busy || this.session !== 'ready') return;
    this.busy = `settings:${source}`;
    this.settingsPreviewSource = source;
    this.actionError = '';
    this.notice = '';
    try {
      this.settingsPreview = await read(this.api.GET('/api/v1/settings/preview/{source}', {
        params: { path: { source } }
      }));
      this.notice = `${source === 'radarr' ? 'Radarr' : 'Sonarr'} settings preview loaded.`;
    } catch (error) {
      this.settingsPreview = undefined;
      if (error instanceof APIError && error.status === 401) {
        this.signInRequired();
      } else {
        this.actionError = describe(error);
      }
    } finally {
      this.busy = '';
    }
  }

  async refresh() {
    if (this.session !== 'ready' || this.disposed || this.snapshotAt) return;
    if (this.refreshing) {
      this.refreshAgain = true;
      return;
    }
    this.refreshing = true;
    try {
      do {
        this.refreshAgain = false;
        await this.loadDashboard();
      } while (this.refreshAgain && this.session === 'ready' && !this.disposed);
    } finally {
      this.lastRefresh = Date.now();
      this.refreshing = false;
    }
  }

  dispose() {
    this.disposed = true;
    this.stopRestore();
    this.stopUpdates();
  }

  private async act(
    action: string,
    run: (header: { 'Idempotency-Key': string }) => Promise<void>
  ) {
    if (this.busy || this.session !== 'ready') return;
    this.busy = action;
    this.actionError = '';
    this.notice = '';
    const key = this.retryKeys.get(action) ??
      Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, '0')).join('');
    try {
      await run({ 'Idempotency-Key': key });
      this.retryKeys.delete(action);
    } catch (error) {
      if (!(error instanceof APIError) || error.status >= 500 ||
          error.problem?.code === 'idempotency_in_progress') {
        this.retryKeys.set(action, key);
      } else {
        this.retryKeys.delete(action);
      }
      if (error instanceof APIError && error.status === 401) {
        this.signInRequired();
      } else {
        this.actionError = describe(error);
      }
    } finally {
      this.revision++;
      this.busy = '';
      void this.refresh();
    }
  }

  private getItems() {
    return readPages((cursor) =>
      read(this.api.GET('/api/v1/items', { params: { query: { limit: pageSize, cursor } } }))
    );
  }

  private getDownloads() {
    return readPages((cursor) =>
      read(this.api.GET('/api/v1/activity', { params: { query: { limit: pageSize, cursor } } }))
    );
  }

  private getReleases(searchId: string) {
    return readPages((cursor) =>
      read(this.api.GET('/api/v1/searches/{searchId}/results', {
        params: { path: { searchId }, query: { limit: pageSize, cursor } }
      }))
    );
  }

  private getJob(jobId: string) {
    return read(this.api.GET('/api/v1/jobs/{jobId}', { params: { path: { jobId } } }));
  }

  private getWaitingMovies(cursor?: string) {
    return read(this.api.GET('/api/v1/wanted/missing', {
      params: { query: { mediaKind: 'movie', awaitingAvailability: true, limit: 25, cursor } }
    }));
  }

  async showMoreWaitingMovies() {
    const cursor = this.waitingMoviesCursor;
    if (!cursor || this.waitingMoviesLoading) return;
    const items = this.waitingMovies;
    this.waitingMoviesLoading = true;
    this.waitingMoviesError = '';
    try {
      const page = await this.getWaitingMovies(cursor);
      if (this.disposed || this.session !== 'ready' || this.waitingMovies !== items) return;
      this.waitingMovies = [...items, ...page.items];
      this.waitingMoviesCursor = page.nextCursor;
    } catch (error) {
      if (error instanceof APIError && error.status === 401) this.signInRequired();
      else this.waitingMoviesError = describe(error);
    } finally {
      this.waitingMoviesLoading = false;
    }
  }

  private async loadDashboard() {
    const searchId = this.searchId;
    const jobIds = [...this.jobIds];
    const revision = this.revision;
    const [items, downloads, wanted, results, ...jobs] = await Promise.allSettled([
      this.getItems().catch(withoutLibrary),
      this.getDownloads().catch(withoutLibrary),
      this.getWaitingMovies().catch((error) => ({ items: withoutLibrary(error), nextCursor: null })),
      searchId ? this.getReleases(searchId) : Promise.resolve([]),
      ...jobIds.map((id) => this.getJob(id))
    ]);
    if (this.disposed || this.session !== 'ready' || revision !== this.revision) return;

    const failures = [items, downloads, wanted, results, ...jobs]
      .filter((result) => result.status === 'rejected');
    if (failures.some(({ reason }) => reason instanceof APIError && reason.status === 401)) {
      this.signInRequired();
      return;
    }

    const errors = [];
    if (items.status === 'fulfilled') this.items = items.value;
    else errors.push(`Library · ${describe(items.reason)}`);
    if (wanted.status === 'fulfilled') {
      this.waitingMovies = wanted.value.items;
      this.waitingMoviesCursor = wanted.value.nextCursor;
    } else {
      errors.push(`Wanted · ${describe(wanted.reason)}`);
    }
    if (downloads.status === 'fulfilled') this.downloads = downloads.value;
    else errors.push(`Activity · ${describe(downloads.reason)}`);
    if (searchId === this.searchId) {
      if (results.status === 'fulfilled') {
        this.releases = results.value;
      } else if (results.reason instanceof APIError && results.reason.problem?.code === 'search_expired') {
        this.searchId = '';
        this.searchOutcome = undefined;
        this.releases = [];
        this.grabbed = [];
        this.remember();
        this.notice = 'Search results expired. Start a new search to see current releases.';
      } else {
        errors.push(`Releases · ${describe(results.reason)}`);
      }
    }
    for (const [index, result] of jobs.entries()) {
      const id = jobIds[index];
      if (!id || !this.jobIds.includes(id)) continue;
      if (result.status === 'fulfilled') {
        this.jobs = [...this.jobs.filter((job) => job.id !== id), result.value];
      } else if (result.reason instanceof APIError && result.reason.status === 404) {
        this.jobIds = this.jobIds.filter((jobId) => jobId !== id);
        this.jobs = this.jobs.filter((job) => job.id !== id);
        this.remember();
      } else {
        errors.push(`Job ${id} · ${describe(result.reason)}`);
      }
    }
    // The offline banner explains failures during an outage (API-103).
    this.loadErrors = connectivity.offline ? [] : errors;
    if (!failures.length) this.persistSnapshot();
  }

  private track(job: Schema['Job']) {
    this.jobIds = [job.id, ...this.jobIds.filter((id) => id !== job.id)].slice(0, jobLimit);
    this.jobs = [job, ...this.jobs.filter((entry) => entry.id !== job.id && this.jobIds.includes(entry.id))];
    this.remember();
  }

  private storageKey() {
    return `bonnyread:${this.base}:${this.meta?.serverId}:dashboard`;
  }

  private restore() {
    try {
      const saved = sessionStorage.getItem(this.storageKey());
      if (!saved) return;
      const { searchId, jobIds, grabbed } = JSON.parse(saved);
      if (typeof searchId === 'string') this.searchId = searchId;
      if (Array.isArray(jobIds)) this.jobIds = jobIds.filter((id) => typeof id === 'string').slice(0, jobLimit);
      if (Array.isArray(grabbed)) this.grabbed = grabbed.filter((id) => typeof id === 'string');
    } catch {
      // Reload continuity is optional when storage is unavailable.
    }
  }

  private remember() {
    try {
      const { searchId, jobIds, grabbed } = this;
      sessionStorage.setItem(this.storageKey(), JSON.stringify({ searchId, jobIds, grabbed }));
    } catch {
      // The active dashboard works without browser storage.
    }
  }

  private forget() {
    try {
      sessionStorage.removeItem(this.storageKey());
    } catch {
      // Nothing was stored when storage is unavailable.
    }
  }

  private signInRequired() {
    // Several requests can be refused at once. Only the first ends the session.
    if (this.session === 'sign-in') return;
    const wasReady = this.session === 'ready';
    this.clearSession();
    this.actionError = wasReady ? 'Your session ended. Sign in again.' : '';
  }

  private clearSession() {
    this.stopUpdates();
    this.session = 'sign-in';
    this.snapshotAt = undefined;
    this.items = [];
    this.waitingMovies = [];
    this.waitingMoviesCursor = null;
    this.waitingMoviesError = '';
    this.downloads = [];
    this.jobs = [];
    this.jobIds = [];
    this.searchId = '';
    this.searchOutcome = undefined;
    this.movieLookup = undefined;
    this.movieLookupError = '';
    this.releases = [];
    this.grabbed = [];
    this.searchEvents.clear();
    this.retryKeys.clear();
    this.loadErrors = [];
    this.adoptionScan = undefined;
    this.adoptionDrafts = {};
    this.settingsPreview = undefined;
    this.naming.clear();
    this.notice = '';
    this.actionError = '';
  }

  private startUpdates() {
    this.stopUpdates();
    this.streamState = 'connecting';
    this.openStream();
    this.timer = window.setInterval(() => {
      // The connectivity probe retries during an outage (API-103).
      if (connectivity.offline) return;
      if (this.source && this.source.readyState === EventSource.CLOSED && Date.now() >= this.streamRetryAt) {
        this.openStream();
      }
      const waiting = this.searchId && !this.searchOutcome && !this.releases.length;
      const interval = this.streamState === 'live' && !waiting ? 30_000 : 5_000;
      if (!document.hidden && !this.refreshing && Date.now() - this.lastRefresh >= interval) {
        void this.refresh();
      }
    }, 1000);
    document.addEventListener('visibilitychange', this.onVisibility);
  }

  private openStream() {
    if (typeof EventSource === 'function') {
      this.source?.close();
      // Keep this instance across disconnects so the browser sends Last-Event-ID on reconnect.
      const source = new EventSource(`${this.base}/api/v1/events`);
      this.source = source;
      source.onopen = () => {
        this.streamState = 'live';
        void this.refresh();
      };
      source.onerror = () => {
        this.streamState = 'polling';
        this.streamRetryAt = Date.now() + 15_000;
        void this.refresh();
      };
      for (const name of eventTypes) source.addEventListener(name, this.onEvent);
    } else {
      this.streamState = 'polling';
    }
  }

  private stopUpdates() {
    this.source?.close();
    this.source = undefined;
    window.clearInterval(this.timer);
    document.removeEventListener('visibilitychange', this.onVisibility);
  }

  private onVisibility = () => {
    if (document.hidden) return;
    void this.refresh();
    this.naming.handleEvent();
    this.health.handleEvent();
  };

  private onEvent = (message: MessageEvent<string>) => {
    // Naming changes refresh only the naming page; a reset invalidates both.
    if (namingEventTypes.includes(message.type)) {
      this.naming.handleEvent();
      return;
    }
    if (healthEventTypes.includes(message.type)) {
      this.health.handleEvent();
      return;
    }
    if (message.type === 'plugin.changed') {
      this.pluginRevision++;
      return;
    }
    if (message.type === 'job' || message.type === 'reset' || message.type === 'principal.changed') this.jobsRevision++;
    if (message.type === 'reset') {
      this.pluginRevision++;
      this.naming.handleEvent();
      this.health.handleEvent();
    }
    try {
      const event: Schema['Event'] = JSON.parse(message.data);
      if (event.type === 'search.indexer_completed') {
        const oldest = this.searchEvents.keys().next().value;
        if (this.searchEvents.size >= 32 && oldest !== undefined) this.searchEvents.delete(oldest);
        this.searchEvents.set(event.searchId, event);
        if (event.searchId === this.searchId) this.searchOutcome = event;
      }
    } catch {
      // A malformed or empty reset frame still invalidates the visible data.
    }
    void this.refresh();
  };
}
