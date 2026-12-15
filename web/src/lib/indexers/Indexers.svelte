<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, readPages, request, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();

  const api = createAPI(base);
  const defaults: Schema['IndexerLimits'] = {
    queryLimit: 0, queryWindow: 'day', grabLimit: 0, grabWindow: 'day', minIntervalSeconds: 1
  };

  let rows = $state<Schema['Indexer'][]>([]);
  let selected = $state<Schema['Indexer']>();
  let editing = $state(false);
  let confirming = $state(false);
  let tag = $state('');
  let error = $state('');
  let notice = $state('');
  let busy = $state(false);
  let loaded = $state(false);

  let name = $state('');
  let endpoint = $state('');
  let driver = $state<Schema['IndexerDriver']>('newznab');
  let key = $state('');
  let clearKey = $state(false);
  let priority = $state(25);
  let interactive = $state(true);
  let automatic = $state(true);
  let rss = $state(false);
  let categories = $state('2000');
  let tags = $state('');
  let interval = $state(15);
  let limits = $state<Schema['IndexerLimits']>({ ...defaults });

  onMount(() => { void run(refresh); });

  async function refresh() {
    rows = await readPages((cursor) => read(api.GET('/api/v1/indexers', { params: { query: { cursor } } })));
    loaded = true;
  }

  async function run(work: () => Promise<void>) {
    if (busy) return;
    busy = true;
    error = '';
    notice = '';
    try { await work(); }
    catch (cause) { error = describe(cause); }
    finally { busy = false; }
  }

  async function get(id: string) {
    const result = await api.GET('/api/v1/indexers/{indexerId}', { params: { path: { indexerId: id } } });
    const row = await read(Promise.resolve(result));
    const etag = result.response.headers.get('ETag');
    if (!etag) throw new Error('The server did not return an indexer revision.');
    return { row, etag };
  }

  function open(row?: Schema['Indexer'], etag = '') {
    selected = row;
    tag = etag;
    name = row?.name ?? '';
    endpoint = row?.baseUrl ?? '';
    driver = row?.driver ?? 'newznab';
    priority = row?.priority ?? 25;
    interactive = row?.enableInteractiveSearch ?? true;
    automatic = row?.enableAutoSearch ?? true;
    rss = row?.enableRss ?? false;
    interval = row?.rssIntervalMinutes ?? 15;
    categories = (row?.movieCategories ?? [2000]).join(', ');
    tags = (row?.tags ?? []).join(', ');
    limits = { ...(row?.limits ?? defaults) };
    key = '';
    clearKey = false;
    editing = true;
    confirming = false;
  }

  async function edit(id: string) {
    const { row, etag } = await get(id);
    open(row, etag);
  }

  async function save() {
    const movieCategories = categories.split(',').map((value) => value.trim()).filter(Boolean).map(Number);
    if (movieCategories.some((value) => !Number.isSafeInteger(value) || value < 1)) {
      throw new Error('Enter comma-separated category numbers.');
    }
    const body = {
      name, driver, baseUrl: endpoint, priority, enableInteractiveSearch: interactive, enableAutoSearch: automatic,
      enableRss: rss, rssIntervalMinutes: interval, limits: { ...limits },
      movieCategories: [...new Set(movieCategories)],
      tags: [...new Set(tags.split(',').map((value) => value.trim()).filter(Boolean))],
      ...(clearKey ? { apiKey: null } : key ? { apiKey: key } : {})
    };
    if (selected) {
      await read(api.PATCH('/api/v1/indexers/{indexerId}', {
        body, headers: { 'Content-Type': 'application/merge-patch+json' },
        params: { path: { indexerId: selected.id }, header: { 'If-Match': tag } }
      }));
    } else {
      await read(api.POST('/api/v1/indexers', { body }));
    }
    key = '';
    editing = false;
    await refresh();
    notice = 'Indexer saved.';
  }

  async function testConnection(id: string) {
    const row = await read(api.POST('/api/v1/indexers/{indexerId}/test', { params: { path: { indexerId: id } } }));
    await refresh();
    const modes = Object.keys(row.capabilities?.modes ?? {});
    notice = modes.length ? `Connection successful. Search modes: ${modes.join(', ')}.` : 'Connection successful.';
  }

  async function remove() {
    if (!selected) return;
    await request(api.DELETE('/api/v1/indexers/{indexerId}', {
      params: { path: { indexerId: selected.id }, header: { 'If-Match': tag } }
    }));
    confirming = false;
    selected = undefined;
    await refresh();
    notice = 'Indexer deleted.';
  }
</script>

<section id="indexers" class="panel" aria-labelledby="indexers-title">
  <header class="panel-head">
    <h2 id="indexers-title">Indexers</h2>
    {#if can(principal, 'indexer:create')}
      <button class="button secondary" type="button" disabled={busy || editing || confirming} onclick={() => open()}>
        Add indexer
      </button>
    {/if}
  </header>

  {#if error}<p class="banner error" role="alert">{error}</p>{/if}
  {#if notice}<p class="banner" role="status">{notice}</p>{/if}

  {#if editing}
    <form class="indexer-form" onsubmit={(event) => { event.preventDefault(); void run(save); }}>
      <label>Name <input bind:value={name} required maxlength="120" /></label>
      <label>Protocol
        <select bind:value={driver}>
          <option value="newznab">Newznab</option>
          <option value="torznab">Torznab</option>
        </select>
      </label>
      <label>Base URL <input type="url" bind:value={endpoint} required /></label>
      <label>API key <input type="password" autocomplete="new-password" bind:value={key} disabled={clearKey} /></label>
      {#if selected?.apiKeySet}
        <label class="check"><input type="checkbox" bind:checked={clearKey} /> Clear stored key</label>
      {/if}
      <label>Priority <input type="number" min="1" max="50" bind:value={priority} required /></label>
      <label>Movie categories <input bind:value={categories} placeholder="2000, 2040" /></label>
      <label>Tags <input bind:value={tags} /></label>
      <label class="check"><input type="checkbox" bind:checked={interactive} /> Interactive search</label>
      <label class="check"><input type="checkbox" bind:checked={automatic} /> Automatic search</label>
      <label class="check"><input type="checkbox" bind:checked={rss} /> RSS</label>
      {#if rss}
        <label>RSS interval (minutes) <input type="number" min="10" max="1440" bind:value={interval} required /></label>
      {/if}
      <details>
        <summary>Request limits</summary>
        <label>Query limit <input type="number" min="0" max="1000000" bind:value={limits.queryLimit} required /></label>
        <label>Query limit window
          <select bind:value={limits.queryWindow}><option value="hour">Hour</option><option value="day">Day</option></select>
        </label>
        <label>Grab limit <input type="number" min="0" max="1000000" bind:value={limits.grabLimit} required /></label>
        <label>Grab limit window
          <select bind:value={limits.grabWindow}><option value="hour">Hour</option><option value="day">Day</option></select>
        </label>
        <label>Minimum interval (seconds)
          <input type="number" min="0" max="60" bind:value={limits.minIntervalSeconds} required />
        </label>
        <p class="subtle">A limit of zero allows unlimited requests.</p>
      </details>
      <div class="actions">
        <button class="button primary" disabled={busy}>Save indexer</button>
        <button class="button secondary" type="button" disabled={busy} onclick={() => { editing = false; key = ''; }}>Cancel</button>
      </div>
    </form>
  {:else if confirming && selected}
    <p>Delete {selected.name}?</p>
    <div class="actions">
      <button class="button primary" type="button" disabled={busy} onclick={() => run(remove)}>Delete indexer</button>
      <button class="button secondary" type="button" disabled={busy} onclick={() => { confirming = false; }}>Cancel</button>
    </div>
  {/if}

  {#if rows.length}
    <ul class="records">
      {#each rows as row (row.id)}
        <li class="record">
          <strong>{row.name}</strong>
          <p class="subtle">{row.driver === 'newznab' ? 'Newznab' : 'Torznab'} · Priority {row.priority}</p>
          {#if row.capabilities}
            <p class="subtle">Categories advertised: {row.capabilities.categories.map((category) => category.name).join(', ') || 'None'}</p>
          {/if}
          <div class="actions">
            {#if can(principal, 'indexer:update')}
              <button class="button secondary" type="button" disabled={busy || confirming} onclick={() => run(() => edit(row.id))}>Edit</button>
            {/if}
            {#if can(principal, 'indexer:execute')}
              <button class="button secondary" type="button" disabled={busy || editing || confirming} onclick={() => run(() => testConnection(row.id))}>Test connection</button>
            {/if}
            {#if can(principal, 'indexer:delete')}
              <button class="button secondary" type="button" disabled={busy || editing || confirming}
                onclick={() => run(async () => {
                  const result = await get(row.id);
                  selected = result.row;
                  tag = result.etag;
                  confirming = true;
                })}>Delete</button>
            {/if}
          </div>
        </li>
      {/each}
    </ul>
  {:else if loaded}
    <p class="empty">No managed indexers.</p>
  {:else if busy}
    <p role="status">Loading indexers…</p>
  {:else if error}
    <button class="button secondary" type="button" onclick={() => run(refresh)}>Retry</button>
  {/if}
</section>

<style>
  .indexer-form, label { display: grid; gap: 0.4rem; }
  .indexer-form { gap: 0.8rem; margin-bottom: 1rem; }
  label.check { display: flex; align-items: center; }
  input:not([type='checkbox']), select { width: 100%; }
  .actions { display: flex; flex-wrap: wrap; gap: 0.5rem; }
  details label { margin-block: 0.5rem; }
</style>
