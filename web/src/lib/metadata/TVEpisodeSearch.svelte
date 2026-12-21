<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { APIError, createAPI, read, readPages, type Schema } from '$lib/api';
  import ReleaseEvaluation from '$lib/profiles/ReleaseEvaluation.svelte';
  import { acquisitionError, tvGrabPath } from './tv-acquisition';

  let { seriesId, episodeId, label, canGrab, unauthenticated, onQueued }: {
    seriesId: string;
    episodeId: string;
    label: string;
    canGrab: boolean;
    unauthenticated: () => void;
    onQueued: (id: string) => void;
  } = $props();

  const api = createAPI(base);
  const requests = new AbortController();
  const retryKeys = new Map<string, string>();
  let heading: HTMLHeadingElement;
  let searchId = $state('');
  let releases = $state<Schema['ReleaseResult'][]>([]);
  let resultState = $state<'queued' | 'succeeded' | 'failed'>();
  let deadline = $state(0);
  let checking = $state(false);
  let busy = $state('');
  let searchError = $state('');
  let grabError = $state('');
  let grabSupported = $state<boolean>();
  let queuedRelease = $state('');
  let rejectedGrab = $state(false);
  const waiting = $derived(Boolean(searchId && !releases.length && !searchError &&
    resultState !== 'succeeded' && resultState !== 'failed'));

  onMount(() => {
    heading.focus();
    void startSearch();
    const timer = window.setInterval(() => {
      if (deadline && Date.now() >= deadline) deadline = 0;
      if (deadline && !searchError && (waiting || resultState === 'queued')) void loadResults();
    }, 2000);
    return () => {
      requests.abort();
      window.clearInterval(timer);
    };
  });

  $effect(() => {
    if (canGrab) void checkGrabSupport();
  });

  async function checkGrabSupport() {
    try {
      const response = await fetch(`${base}/api/v1/openapi.json`, { cache: 'no-store', signal: requests.signal });
      if (response.status === 401) unauthenticated();
      if (!response.ok) {
        grabSupported = false;
        return;
      }
      const spec: { paths?: Record<string, { post?: { operationId?: string; responses?: Record<string, unknown> } }> } =
        await response.json();
      const operation = spec.paths?.[tvGrabPath]?.post;
      grabSupported = operation?.operationId === 'grabTVRelease' && Boolean(operation.responses?.['202']);
    } catch {
      grabSupported = false;
    }
  }

  async function command<T>(action: string, run: (key: string) => Promise<T>) {
    const key = retryKeys.get(action) ??
      Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, '0')).join('');
    try {
      const result = await run(key);
      retryKeys.delete(action);
      return result;
    } catch (cause) {
      if (!(cause instanceof APIError) || cause.status >= 500 || cause.problem?.code === 'idempotency_in_progress') {
        retryKeys.set(action, key);
      } else {
        retryKeys.delete(action);
      }
      throw cause;
    }
  }

  async function startSearch() {
    if (busy || checking) return;
    busy = 'search';
    searchId = '';
    releases = [];
    resultState = undefined;
    searchError = '';
    grabError = '';
    queuedRelease = '';
    rejectedGrab = false;
    for (const action of retryKeys.keys()) {
      if (action !== 'search') retryKeys.delete(action);
    }
    try {
      const accepted = await command('search', (key) =>
        read(api.POST('/api/v1/tv/series/{seriesId}/episodes/{episodeId}/searches', {
          params: { path: { seriesId, episodeId }, header: { 'Idempotency-Key': key } }, signal: requests.signal
        })));
      searchId = accepted.searchId;
      deadline = Date.now() + 60_000;
      await loadResults();
    } catch (cause) {
      if (!requests.signal.aborted) searchError = acquisitionError(cause, unauthenticated,
        'Could not start an episode search. Check that the episode is still wanted and eligible, then try again.');
    } finally {
      busy = '';
    }
  }

  async function loadResults() {
    if (checking || !searchId) return;
    checking = true;
    searchError = '';
    try {
      let state: typeof resultState;
      const items = await readPages(async (cursor) => {
        const page = await read(api.GET('/api/v1/tv/searches/{searchId}/results', {
          params: { path: { searchId }, query: { cursor } }, signal: requests.signal
        }));
        if (!cursor && 'state' in page && (page.state === 'queued' || page.state === 'succeeded' || page.state === 'failed')) {
          state = page.state;
        }
        return page;
      });
      resultState = state;
      releases = items;
    } catch (cause) {
      if (requests.signal.aborted) return;
      releases = [];
      if (cause instanceof APIError && ([401, 403, 404].includes(cause.status) || cause.problem?.code === 'search_expired')) {
        searchId = '';
        queuedRelease = '';
      }
      searchError = acquisitionError(cause, unauthenticated, 'Could not load episode search results. Try again.');
    } finally {
      checking = false;
    }
  }

  async function grab(release: Schema['ReleaseResult']) {
    if (!canGrab || !grabSupported || rejectedGrab || busy || checking || queuedRelease ||
      !searchId || !release.accepted || release.protocol !== 'usenet' ||
      resultState === 'queued' || resultState === 'failed') return;
    busy = release.id;
    grabError = '';
    try {
      const job = await command(release.id, (key) => read(api.POST(tvGrabPath, {
        params: { path: { searchId, resultId: release.id }, header: { 'Idempotency-Key': key } }, signal: requests.signal
      })));
      if (requests.signal.aborted) return;
      queuedRelease = release.id;
      if (job.target.type === 'tv_download') onQueued(job.target.id);
    } catch (cause) {
      if (requests.signal.aborted) return;
      if (cause instanceof APIError && [403, 404, 405].includes(cause.status)) rejectedGrab = true;
      if (cause instanceof APIError && cause.problem?.code === 'search_expired') {
        releases = [];
        searchId = '';
      }
      grabError = acquisitionError(cause, unauthenticated,
        'Could not queue this release. Check episode eligibility and the Usenet download client before trying again.');
    } finally {
      busy = '';
    }
  }
</script>

<section aria-labelledby="tv-release-title" class="episode-search">
  <header class="panel-head">
    <h3 id="tv-release-title" tabindex="-1" bind:this={heading}>Releases for {label}</h3>
    <button type="button" class="button secondary" disabled={Boolean(busy) || checking} onclick={startSearch}>Search again</button>
  </header>
  {#if searchError}<p class="empty" role="alert">{searchError}</p>{/if}
  {#if grabError}<p class="empty" role="alert">{grabError}</p>{/if}
  {#if queuedRelease}<p class="empty" role="status">Grab queued for {label}.</p>{/if}
  {#if releases.length && resultState === 'queued'}<p class="empty" role="status">Episode search is still running.</p>{/if}
  {#if resultState === 'failed'}
    <p class="empty" role="alert">The episode search failed. Start a new search to try again.</p>
  {:else if releases.length}
    {#if canGrab && grabSupported === false && releases.some((release) => release.accepted)}
      <p class="empty">TV release grabs are unavailable on this server.</p>
    {/if}
    <ul class="records" aria-label="Episode release results">
      {#each releases as release (release.id)}
        <li class="record release">
          <div>
            <div class="record-top">
              <span class="pill" data-tone={release.accepted ? 'good' : 'neutral'}>{release.accepted ? 'Accepted' : 'Rejected'}</span>
              {#if release.evaluation?.rank}<span class="pill rank" data-tone="good">Rank #{release.evaluation.rank}</span>{/if}
              <span class="subtle">{release.protocol === 'usenet' ? 'Usenet' : 'Torrent'}</span>
            </div>
            <strong>{release.title}</strong>
            {#if release.evaluation}
              <ReleaseEvaluation evaluation={release.evaluation} {releases} media="episode" />
              {#if release.evaluation.findings.length}
                <ul class="reasons" aria-label="Evaluation findings">
                  {#each release.evaluation.findings as finding}
                    <li><code>{finding.code}</code> · {finding.outcome}</li>
                  {/each}
                </ul>
              {/if}
            {:else if release.reasons?.length}
              <ul class="reasons" aria-label="Evaluation reasons">
                {#each release.reasons as reason}<li><code>{reason}</code></li>{/each}
              </ul>
            {/if}
          </div>
          {#if canGrab && grabSupported && !rejectedGrab && release.accepted && release.protocol === 'usenet' && resultState !== 'queued'}
            <button type="button" class="button secondary" disabled={Boolean(busy || queuedRelease) || checking}
              aria-label={queuedRelease === release.id ? `Grab queued for ${release.title}` : `Grab release ${release.title}`}
              onclick={() => grab(release)}>{queuedRelease === release.id ? 'Grab queued' : 'Grab release'}</button>
          {/if}
        </li>
      {/each}
    </ul>
  {:else if busy === 'search' || (waiting && deadline)}
    <p class="empty" role="status">Waiting for episode search results…</p>
  {:else if resultState === 'succeeded'}
    <p class="empty" role="status">No releases found for this episode.</p>
  {:else if waiting}
    <p class="empty" role="status">No results available yet. Search completion could not be confirmed.</p>
  {/if}
  {#if searchId && (searchError || (!deadline && (waiting || resultState === 'queued')))}
    <div class="empty">
      <button type="button" class="button secondary" disabled={checking || Boolean(busy)} onclick={loadResults}>Check results</button>
    </div>
  {/if}
</section>

<style>
  .episode-search { border-top: 1px solid var(--line); }
  h3 { font-size: 1rem; }
</style>
