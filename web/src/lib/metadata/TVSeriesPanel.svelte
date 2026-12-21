<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { APIError, createAPI, describe, read, type Schema } from '$lib/api';
  import { canAccessTV } from '$lib/security/permissions';

  let { principal, unauthenticated, loadPrincipal }: {
    principal: Schema['Principal'] | undefined;
    unauthenticated: () => void;
    loadPrincipal: () => Promise<unknown>;
  } = $props();

  type Candidate = Schema['TVMetadataCandidate'];
  const api = createAPI(base);
  const requests = new AbortController();
  let accessChecked = $state(false);
  let loaded = $state(false);
  let series = $state<Schema['TVSeries'][]>([]);
  let nextCursor = $state<string | null>(null);
  let title = $state('');
  let tvdbId = $state('');
  let matches = $state<Candidate[]>();
  let selection = $state<{ metadataId: string; message: string; candidates: Candidate[] }>();
  let resolvedIds = $state<Record<string, string>>({});
  let busy = $state<'' | 'list' | 'search' | 'add'>('');
  let catalogError = $state('');
  let actionError = $state('');
  let notice = $state('');

  const canRead = $derived(canAccessTV(principal, 'library:read'));
  const canAdd = $derived(canAccessTV(principal, 'library:create'));

  function failure(cause: unknown) {
    if (requests.signal.aborted) return '';
    if (cause instanceof APIError && cause.status === 401) {
      unauthenticated();
      return '';
    }
    return describe(cause);
  }

  onMount(() => {
    void loadPrincipal().then(async () => {
      if (requests.signal.aborted) return;
      accessChecked = true;
      if (canRead) await list();
    }, (cause: unknown) => { catalogError = failure(cause); });
    return () => requests.abort();
  });

  async function list(cursor?: string) {
    if (busy || !canRead) return;
    busy = 'list';
    catalogError = '';
    try {
      const page = await read(api.GET('/api/v1/tv/series', {
        params: { query: { cursor } }, signal: requests.signal
      }));
      if (cursor) {
        const known = new Set(series.map((item) => item.id));
        series = [...series, ...page.items.filter((item) => !known.has(item.id))];
      } else {
        series = page.items;
      }
      nextCursor = page.nextCursor;
      loaded = true;
    } catch (cause) {
      catalogError = failure(cause);
    } finally {
      busy = '';
    }
  }

  async function search(event: SubmitEvent) {
    event.preventDefault();
    const q = title.trim();
    if (!q || busy || !canRead) return;
    busy = 'search';
    actionError = '';
    notice = '';
    selection = undefined;
    matches = undefined;
    try {
      matches = (await read(api.GET('/api/v1/metadata/tv/search', {
        params: { query: { q } }, signal: requests.signal
      }))).results;
    } catch (cause) {
      actionError = failure(cause);
    } finally {
      busy = '';
    }
  }

  async function add(metadataId: string) {
    if (busy || !canAdd) return;
    busy = 'add';
    actionError = '';
    notice = '';
    if (metadataId.startsWith('tmdb:')) selection = undefined;
    try {
      const item = await read(api.POST('/api/v1/tv/series', { body: { metadataId }, signal: requests.signal }));
      const existing = series.some(({ id }) => id === item.id);
      series = existing ? series.map((prior) => prior.id === item.id ? item : prior) : [item, ...series];
      resolvedIds[metadataId] = item.metadataId;
      if (selection) resolvedIds[selection.metadataId] = item.metadataId;
      selection = undefined;
      tvdbId = '';
      notice = existing ? `${item.title} is already in the TV library.` : `Added ${item.title} to the TV library.`;
    } catch (cause) {
      if (!requests.signal.aborted && cause instanceof APIError && cause.problem?.code === 'metadata_selection_required') {
        selection = { metadataId, message: cause.message, candidates: cause.problem.candidates ?? [] };
      } else {
        actionError = failure(cause);
      }
    } finally {
      busy = '';
    }
  }

  function inCatalog(metadataId: string) {
    return series.some((item) => item.metadataId === (resolvedIds[metadataId] ?? metadataId));
  }
</script>

{#snippet candidates(results: Candidate[], label: string)}
  <ul class="records" aria-label={label}>
    {#each results as match (match.metadataId)}
      <li class="record release">
        <div>
          <strong>{match.title}</strong>
          {#if match.year}<p class="detail">{match.year}</p>{/if}
          {#if match.metadataId.startsWith('tvdb:')}<code>{match.metadataId}</code>{/if}
        </div>
        {#if inCatalog(match.metadataId)}
          <span class="pill" data-tone="good">In library</span>
        {:else if canAdd}
          <button type="button" class="button secondary" disabled={busy !== ''}
            aria-label={`Add ${match.title}${match.year ? ` (${match.year})` : ''}`}
            onclick={() => add(match.metadataId)}>Add series</button>
        {/if}
      </li>
    {/each}
  </ul>
{/snippet}

{#if !accessChecked || !canRead}
  {#if catalogError}<p class="banner error" role="alert">{catalogError}</p>
  {:else if accessChecked}<p class="banner error" role="alert">You do not have access to the TV library.</p>
  {:else}<p class="banner" role="status">Loading TV library…</p>{/if}
{:else}
  <div class="dashboard-grid">
    <section class="panel" aria-labelledby="tv-add-title">
      <header class="panel-head"><h2 id="tv-add-title">{canAdd ? 'Add TV series' : 'Find TV series'}</h2></header>
      <form class="lookup" onsubmit={search}>
        <label for="tv-title-query">Series title</label>
        <div class="field-row">
          <input id="tv-title-query" type="search" maxlength="200" required bind:value={title} />
          <button class="button primary" disabled={busy !== '' || !title.trim()}>Search TMDb</button>
        </div>
      </form>
      {#if busy === 'search'}<p class="empty" role="status">Searching TMDb…</p>{/if}
      {#if busy === 'add'}<p class="empty" role="status">Adding series…</p>{/if}
      {#if actionError}<p class="empty" role="alert">{actionError}</p>{/if}
      {#if notice}<p class="empty" role="status">{notice}</p>{/if}
      {#if selection}
        <p class="empty" role="alert">{selection.message}</p>
        {#if selection.candidates.length}{@render candidates(selection.candidates, 'TVDB matches')}{/if}
      {/if}
      {#if matches?.length}
        {@render candidates(matches, 'TMDb matches')}
      {:else if matches}
        <p class="empty" role="status">No TV series found.</p>
      {/if}
      {#if canAdd}
        <form class="lookup manual" onsubmit={(event) => {
          event.preventDefault();
          void add(`tvdb:${tvdbId}`);
        }}>
          <label for="tvdb-series-id">TVDB ID</label>
          <div class="field-row">
            <input id="tvdb-series-id" inputmode="numeric" pattern="[1-9][0-9]*" maxlength="19" required bind:value={tvdbId} />
            <button class="button secondary" disabled={busy !== '' || !/^[1-9][0-9]*$/.test(tvdbId)}>Add by TVDB ID</button>
          </div>
        </form>
      {/if}
    </section>

    <section class="panel" aria-labelledby="tv-series-title">
      <header class="panel-head">
        <h2 id="tv-series-title">TV series</h2>
        <button type="button" class="button secondary" disabled={busy !== ''} onclick={() => list()}>Reload TV series</button>
      </header>
      {#if catalogError}<p class="empty" role="alert">{catalogError}</p>{/if}
      {#if series.length}
        <ul class="records" aria-label="Catalogued TV series">
          {#each series as item (item.id)}
            <li class="record">
              <strong>{item.title}</strong>
              <p class="detail">{#if item.year}{item.year} · {/if}<code>{item.metadataId}</code></p>
            </li>
          {/each}
        </ul>
        {#if nextCursor}
          <div class="empty">
            <button type="button" class="button secondary" disabled={busy !== ''}
              onclick={() => nextCursor && list(nextCursor)}>Load more TV series</button>
          </div>
        {/if}
      {:else if loaded}
        <p class="empty">No TV series have been added.</p>
      {:else if !catalogError}
        <p class="empty" role="status">Loading TV series…</p>
      {/if}
    </section>
  </div>
{/if}

<style>
  .manual { border-top: 1px solid var(--line); padding-top: 14px; }
</style>
