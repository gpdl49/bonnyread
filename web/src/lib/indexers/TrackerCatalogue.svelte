<script lang="ts">
  import { base } from '$app/paths';
  import { onMount, tick } from 'svelte';
  import { createAPI, describe, read, type Schema } from '$lib/api';

  let { added, closed, canRefresh }: {
    added: () => Promise<void>;
    closed: () => void;
    canRefresh: boolean;
  } = $props();

  const api = createAPI(base);
  const limit = 20;
  let searchInput: HTMLInputElement;
  let query = $state('');
  let submitted = $state('');
  let offset = $state(0);
  let page = $state<Schema['IndexerCataloguePage']>();
  let selected = $state<Schema['IndexerCatalogueEntry']>();
  let values = $state<Record<string, string>>({});
  let busy = $state(false);
  let error = $state('');
  let notice = $state('');

  onMount(() => {
    searchInput.focus();
    void run(() => search(0));
  });

  async function run(work: () => Promise<void>) {
    if (busy) return;
    busy = true;
    error = '';
    notice = '';
    try { await work(); }
    catch (cause) { error = describe(cause); }
    finally { busy = false; }
  }

  async function search(position: number) {
    selected = undefined;
    values = {};
    page = await read(api.GET('/api/v1/indexer-catalogue', {
      params: { query: { q: submitted.trim() || undefined, type: 'public', offset: position, limit } }
    }));
    offset = position;
  }

  async function add(entry: Schema['IndexerCatalogueEntry'], settings?: Record<string, string>) {
    if (!entry.supported || !entry.baseUrl) return;
    await read(api.POST('/api/v1/indexers', {
      body: {
        name: entry.name, baseUrl: entry.baseUrl, driver: 'cardigann', definitionId: entry.id,
        movieCategories: entry.categories.includes(2000) ? [2000] : [],
        tvCategories: entry.categories.includes(5000) ? [5000] : [],
        settings
      }
    }));
    selected = undefined;
    values = {};
    notice = `${entry.name} added.`;
    await added();
  }

  async function choose(entry: Schema['IndexerCatalogueEntry']) {
    if (entry.requiredSettings.length === 0 && !entry.extraSearchOrigin) {
      await run(() => add(entry));
      return;
    }
    selected = entry;
    values = {};
    await tick();
    document.getElementById(entry.requiredSettings.length ? 'tracker-setting-0' : 'tracker-confirm-add')?.focus();
  }

  async function refreshFeed() {
    await read(api.POST('/api/v1/settings/indexer-definitions/{feed}/refresh', {
      params: { path: { feed: 'prowlarr-indexers' } }
    }));
    notice = 'Definition feed refresh queued.';
  }
</script>

<section class="tracker-catalogue" aria-labelledby="tracker-catalogue-title">
  <header class="panel-head">
    <h3 id="tracker-catalogue-title">Public tracker catalogue</h3>
    <button type="button" class="button secondary" disabled={busy} onclick={closed}>Close catalogue</button>
  </header>
  <form class="catalogue-search" onsubmit={(event) => {
    event.preventDefault();
    submitted = query;
    void run(() => search(0));
  }}>
    <label>Search by tracker name
      <input type="search" bind:this={searchInput} bind:value={query} maxlength="120" />
    </label>
    <button type="submit" class="button secondary" disabled={busy}>Search trackers</button>
  </form>
  {#if error}<p class="banner error" role="alert">{error}</p>{/if}
  {#if notice}<p class="banner" role="status">{notice}</p>{/if}
  {#if !page && busy}
    <p role="status">Loading public trackers…</p>
  {:else if page && !page.feedAvailable}
    <p>{page.feedEnabled ? 'The Prowlarr definition feed has not been downloaded yet.' : 'The Prowlarr definition feed is disabled.'}</p>
    {#if page.feedEnabled && canRefresh}
      <div class="catalogue-actions">
        <button type="button" class="button secondary" disabled={busy}
          onclick={() => void run(refreshFeed)}>Refresh definition feed</button>
        <button type="button" class="button secondary" disabled={busy}
          onclick={() => void run(() => search(0))}>Check for definitions</button>
      </div>
    {/if}
  {:else if page}
    {#if selected}
      {@const entry = selected}
      <form class="indexer-form" aria-label={`Settings for ${entry.name}`} onsubmit={(event) => {
        event.preventDefault();
        void run(() => add(entry, values));
      }}>
        {#if entry.extraSearchOrigin}<p>Searches also contact {entry.extraSearchOrigin}.</p>{/if}
        {#each entry.requiredSettings as setting, index (setting.name)}
          <label for={`tracker-setting-${index}`}>{setting.label}
            <input id={`tracker-setting-${index}`} type={setting.secret ? 'password' : 'text'}
              bind:value={values[setting.name]} required autocomplete="off" maxlength="4096" />
          </label>
        {/each}
        <div class="catalogue-actions">
          <button id="tracker-confirm-add" type="submit" class="button" disabled={busy}>Add {entry.name}</button>
          <button type="button" class="button secondary" disabled={busy} onclick={() => {
            selected = undefined;
            values = {};
            searchInput.focus();
          }}>Cancel settings</button>
        </div>
      </form>
    {/if}
    {#if page.items.length === 0}
      <p role="status">No public trackers match your search.</p>
    {:else}
      <ul class="records" aria-label="Public trackers">
        {#each page.items as entry (entry.id)}
          <li class="record">
            <div>
              <strong>{entry.name}</strong>
              {#if entry.language}<p class="subtle">{entry.language}</p>{/if}
              {#if entry.extraSearchOrigin}<p>Extra search origin: {entry.extraSearchOrigin}</p>{/if}
              {#if !entry.supported}<p>Unsupported: {entry.unsupportedReason}.</p>{/if}
            </div>
            {#if entry.supported}
              <button type="button" class="button secondary" disabled={busy || !!selected}
                onclick={() => void choose(entry)}>
                {entry.requiredSettings.length || entry.extraSearchOrigin ? 'Configure' : 'Add'} {entry.name}
              </button>
            {/if}
          </li>
        {/each}
      </ul>
      <div class="catalogue-actions">
        <span role="status">{offset + 1}–{offset + page.items.length} of {page.totalCount}</span>
        <button type="button" class="button secondary" disabled={busy || offset === 0}
          onclick={() => void run(() => search(offset - limit))}>Previous page</button>
        <button type="button" class="button secondary" disabled={busy || offset + limit >= page.totalCount}
          onclick={() => void run(() => search(offset + limit))}>Next page</button>
      </div>
    {/if}
  {/if}
</section>

<style>
  .tracker-catalogue { display: grid; gap: 1rem; }
  .catalogue-search, .catalogue-actions { display: flex; flex-wrap: wrap; align-items: end; gap: .75rem; }
  .catalogue-search label { flex: 1 1 15rem; min-width: 0; }
  .catalogue-search label, .indexer-form, .indexer-form label { display: grid; gap: .4rem; }
  .tracker-catalogue .record { flex-wrap: wrap; gap: .5rem 1rem; overflow-wrap: anywhere; }
  .tracker-catalogue .button { max-width: 100%; white-space: normal; }
</style>
