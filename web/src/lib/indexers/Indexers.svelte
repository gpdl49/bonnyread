<script lang="ts">
  import { base } from '$app/paths';
  import { onMount, tick } from 'svelte';
  import TrackerCatalogue from './TrackerCatalogue.svelte';
  import SearchParameters from './SearchParameters.svelte';
  import TorrentSettings from './TorrentSettings.svelte';
  import { APIError, createAPI, describe, read, readPages, request, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();

  const api = createAPI(base);
  const defaults: Schema['IndexerLimits'] = {
    queryLimit: 0, queryWindow: 'day', grabLimit: 0, grabWindow: 'day', minIntervalSeconds: 1
  };

  let rows = $state<Schema['Indexer'][]>([]);
  let selected = $state<Schema['Indexer']>();
  let editing = $state(false);
  let browsing = $state(false);
  let browseButton = $state<HTMLButtonElement>();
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
  let tvCategories = $state('');
  let tvDisabled = $state(false);
  let tvError = $state('');
  let tvInput = $state<HTMLInputElement>();
  let searchParameters = $state<Schema['IndexerSearchParameters']>({});
  let torrentPolicy = $state<NonNullable<Schema['IndexerTorrentPolicy']>>({});
  let downloadClientHint = $state('');
  let tags = $state('');
  let interval = $state(15);
  let limits = $state<Schema['IndexerLimits']>({ ...defaults });
  let definitionId = $state('');
  let searchOriginPreview = $state<{ id: string; origin: string }>();
  let settings = $state<{ name: string; value: string }[]>([]);
  let replaceSettings = $state(false);
  // Native tracker drivers and the credentials typed for one (03-acquisition §2.3).
  let nativeDrivers = $state<Schema['NativeIndexerDriver'][]>([]);
  let nativeValues = $state<Record<string, string>>({});
  const nativeDriver = $derived(nativeDrivers.find((candidate) => candidate.id === definitionId));
  // Generic RSS feed settings (03-acquisition §2.5, ACQ-021).
  let feedUrl = $state('');
  let feedCookie = $state('');
  let feedProtocol = $state<'torrent' | 'usenet'>('torrent');
  // IRC announce facet (03-acquisition §14).
  let ircDefinitionId = $state('');
  let enableIrc = $state(false);
  let ircSettings = $state<{ name: string; value: string }[]>([]);
  let replaceIrcSettings = $state(false);
  const znab = $derived(driver === 'newznab' || driver === 'torznab');
  const torrent = $derived(driver === 'rss' ? feedProtocol === 'torrent' : driver !== 'newznab');

  // The Cardigann login captcha being answered (ACQ-122).
  let captchaFor = $state<Schema['Indexer']>();
  let captcha = $state<Schema['IndexerCaptcha']>();
  let answer = $state('');

  const driverNames: Record<Schema['IndexerDriver'], string> = {
    newznab: 'Newznab', torznab: 'Torznab', cardigann: 'Cardigann', native: 'Native', rss: 'RSS feed'
  };

  onMount(() => { void run(refresh); });

  async function refresh() {
    rows = await readPages((cursor) => read(api.GET('/api/v1/indexers', { params: { query: { cursor } } })));
    nativeDrivers = await read(api.GET('/api/v1/indexer-drivers'));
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
    browsing = false;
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
    const tv = row?.tvCategories ?? [5000];
    tvDisabled = tv.length === 0;
    tvCategories = tv.length === 1 && tv[0] === 5000 ? '' : tv.join(', ');
    tvError = '';
    searchParameters = { ...row?.searchParameters };
    torrentPolicy = { ...row?.torrentPolicy };
    downloadClientHint = row?.downloadClientHint ?? '';
    tags = (row?.tags ?? []).join(', ');
    limits = { ...(row?.limits ?? defaults) };
    key = '';
    clearKey = false;
    definitionId = row?.definitionId ?? '';
    searchOriginPreview = undefined;
    settings = [];
    nativeValues = {};
    feedUrl = '';
    feedCookie = '';
    feedProtocol = row?.protocol === 'usenet' ? 'usenet' : 'torrent';
    replaceSettings = !row;
    ircDefinitionId = row?.ircDefinitionId ?? '';
    enableIrc = row?.enableIrc ?? false;
    ircSettings = [];
    replaceIrcSettings = !row;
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
    const tvValues = tvDisabled ? [] : (tvCategories.trim() || '5000').split(',').map((value) => value.trim());
    const tv = tvValues.map(Number);
    if (tv.length > 100 || tvValues.some((value) => !/^\d+$/.test(value))
      || tv.some((value) => !Number.isSafeInteger(value) || value < 1) || new Set(tv).size !== tv.length) {
      tvError = 'Enter up to 100 distinct positive category numbers, separated by commas.';
      await tick();
      tvInput?.focus();
      return;
    }
    const cardigann = driver === 'cardigann';
    if (cardigann && !selected) {
      const id = definitionId;
      const catalogue = await read(api.GET('/api/v1/indexer-catalogue', { params: { query: { id, limit: 1 } } }));
      if (driver !== 'cardigann' || definitionId !== id) return;
      const origin = catalogue.items[0]?.extraSearchOrigin;
      if (origin && (searchOriginPreview?.id !== id || searchOriginPreview.origin !== origin)) {
        searchOriginPreview = { id, origin };
        return;
      }
    }
    const feed = driver === 'rss';
    const definition = cardigann || driver === 'native';
    const values = driver === 'native'
      ? Object.fromEntries(Object.entries(nativeValues).filter(([, value]) => value !== ''))
      : feed
        ? { url: feedUrl.trim(), protocol: feedProtocol, ...(feedCookie.trim() ? { cookie: feedCookie.trim() } : {}) }
        : Object.fromEntries(settings.filter((entry) => entry.name.trim()).map((entry) => [entry.name.trim(), entry.value]));
    const fields: Schema['IndexerCreate'] = {
      name, driver, baseUrl: endpoint, priority, enableInteractiveSearch: interactive, enableAutoSearch: automatic,
      enableRss: rss, rssIntervalMinutes: interval, limits: { ...limits },
      movieCategories: [...new Set(movieCategories)],
      tags: [...new Set(tags.split(',').map((value) => value.trim()).filter(Boolean))],
      ...(definition ? { definitionId } : {}),
      ircDefinitionId: ircDefinitionId.trim(), enableIrc: enableIrc && ircDefinitionId.trim() !== '',
      // The API returns the effective default and accepts only arrays on update.
      ...(changed(tv, selected?.tvCategories ?? [5000]) ? { tvCategories: tv } : {}),
    };
    const patch: Schema['IndexerUpdate'] = {
      // The server replaces each object when it is present.
      ...(znab && changed(searchParameters, selected?.searchParameters ?? {}) ? { searchParameters } : {}),
      ...(torrent && changed(torrentPolicy, selected?.torrentPolicy ?? {})
        ? { torrentPolicy: Object.values(torrentPolicy).some((value) => value !== undefined) ? torrentPolicy : null } : {}),
      ...(torrent && downloadClientHint !== (selected?.downloadClientHint ?? '')
        ? { downloadClientHint: downloadClientHint || null } : {}),
      ...(znab ? clearKey ? { apiKey: null } : key ? { apiKey: key } : {} : {}),
      ...((definition || feed) && replaceSettings ? { settings: values } : {}),
      ...(replaceIrcSettings ? {
        ircSettings: Object.fromEntries(ircSettings.filter((entry) => entry.name.trim()).map((entry) => [entry.name.trim(), entry.value]))
      } : {})
    };
    if (selected) {
      const before: Schema['Indexer'] = { ...selected, ircDefinitionId: selected.ircDefinitionId ?? '', enableIrc: selected.enableIrc ?? false };
      const edits = Object.fromEntries(Object.entries(fields).filter(([key, value]) => changed(value, before[key as keyof typeof before])));
      const body = { ...edits, ...patch };
      if (Object.keys(body).length === 0) {
        editing = false;
        return;
      }
      await read(api.PATCH('/api/v1/indexers/{indexerId}', {
        body, headers: { 'Content-Type': 'application/merge-patch+json' },
        params: { path: { indexerId: selected.id }, header: { 'If-Match': tag } }
      }));
    } else {
      await read(api.POST('/api/v1/indexers', { body: { ...fields, ...patch } }));
    }
    key = '';
    settings = [];
    nativeValues = {};
    feedUrl = '';
    feedCookie = '';
    ircSettings = [];
    editing = false;
    await refresh();
    notice = 'Indexer saved.';
  }

  function changed(value: unknown, original: unknown) {
    return JSON.stringify(value) !== JSON.stringify(original);
  }

  async function testConnection(id: string) {
    let row: Schema['Indexer'];
    try {
      row = await read(api.POST('/api/v1/indexers/{indexerId}/test', { params: { path: { indexerId: id } } }));
    } catch (cause) {
      if (cause instanceof APIError && cause.problem?.code === 'captcha_required') {
        await showCaptcha(rows.find((candidate) => candidate.id === id));
        return;
      }
      throw cause;
    }
    await refresh();
    const modes = Object.keys(row.capabilities?.modes ?? {});
    notice = modes.length ? `Connection successful. Search modes: ${modes.join(', ')}.` : 'Connection successful.';
  }

  async function showCaptcha(row?: Schema['Indexer']) {
    if (!row) return;
    captcha = await read(api.GET('/api/v1/indexers/{indexerId}/captcha', { params: { path: { indexerId: row.id } } }));
    captchaFor = row;
    answer = '';
    notice = `${row.name} asks for a captcha. Answer it to finish logging in.`;
  }

  async function solveCaptcha() {
    if (!captchaFor) return;
    const row = captchaFor;
    try {
      await read(api.POST('/api/v1/indexers/{indexerId}/captcha', {
        params: { path: { indexerId: row.id } }, body: { answer }
      }));
    } catch (cause) {
      if (cause instanceof APIError && cause.problem?.code === 'captcha_rejected') {
        answer = '';
        try {
          captcha = await read(api.GET('/api/v1/indexers/{indexerId}/captcha', { params: { path: { indexerId: row.id } } }));
        } catch {
          captcha = undefined;
          captchaFor = undefined;
        }
      }
      throw cause;
    }
    captcha = undefined;
    captchaFor = undefined;
    answer = '';
    await refresh();
    notice = `${row.name} is logged in.`;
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
      <div class="button-row">
        <button class="button secondary" type="button" bind:this={browseButton} disabled={busy || editing || confirming || browsing}
          onclick={() => { browsing = true; }}>Browse public trackers</button>
        <button class="button secondary" type="button" disabled={busy || editing || confirming || browsing} onclick={() => open()}>
          Add indexer
        </button>
      </div>
    {/if}
  </header>

  {#if error}<p class="banner error" role="alert">{error}</p>{/if}
  {#if notice}<p class="banner" role="status">{notice}</p>{/if}

  {#if browsing && can(principal, 'indexer:create')}
    <TrackerCatalogue added={refresh} canRefresh={can(principal, 'settings:manage')}
      closed={async () => { browsing = false; await tick(); browseButton?.focus(); }} />
  {/if}

  {#if editing}
    <form class="indexer-form" onsubmit={(event) => { event.preventDefault(); void run(save); }}>
      <label>Name <input bind:value={name} required maxlength="120" /></label>
      <label>Protocol
        <select bind:value={driver}>
          <option value="newznab">Newznab</option>
          <option value="torznab">Torznab</option>
          <option value="cardigann">Cardigann</option>
          <option value="native">Native tracker</option>
          <option value="rss">RSS feed</option>
        </select>
      </label>
      {#if driver === 'native'}
        <label>Tracker
          <select bind:value={definitionId} required onchange={() => {
            nativeValues = {};
            const chosen = nativeDrivers.find((candidate) => candidate.id === definitionId);
            if (chosen && !endpoint) endpoint = chosen.baseUrl;
          }}>
            <option value="" disabled>Choose a tracker</option>
            {#each nativeDrivers as option (option.id)}
              <option value={option.id}>{option.name}</option>
            {/each}
          </select>
        </label>
      {/if}
      <label>Base URL <input type="url" bind:value={endpoint} required /></label>
      {#if driver === 'native'}
        {#if nativeDriver}
          <p class="subtle">Fixture-tested only: this driver has not been checked against a live account.</p>
        {/if}
        {#if selected?.settingsSet?.length}
          <p class="subtle">Stored settings: {selected.settingsSet.join(', ')}. Values are never shown.</p>
        {/if}
        {#if selected}
          <label class="check"><input type="checkbox" bind:checked={replaceSettings} /> Replace stored settings</label>
        {/if}
        {#if replaceSettings && nativeDriver}
          <fieldset class="settings">
            <legend>{nativeDriver.name} settings</legend>
            {#each nativeDriver.settings as setting (setting.name)}
              <label>{setting.label}
                <input type={setting.secret ? 'password' : 'text'} autocomplete="new-password" required={setting.required}
                  value={nativeValues[setting.name] ?? ''}
                  oninput={(event) => { nativeValues = { ...nativeValues, [setting.name]: event.currentTarget.value }; }} />
              </label>
              {#if setting.help}<p class="subtle">{setting.help}</p>{/if}
            {/each}
          </fieldset>
        {/if}
      {:else if driver === 'rss'}
        <p class="subtle">RSS feeds only list recent releases; search never queries them.</p>
        {#if selected?.settingsSet?.length}
          <p class="subtle">Stored settings: {selected.settingsSet.join(', ')}. Values are never shown.</p>
        {/if}
        {#if selected}
          <label class="check"><input type="checkbox" bind:checked={replaceSettings} /> Replace stored settings</label>
        {/if}
        {#if replaceSettings}
          <fieldset class="settings">
            <legend>Feed settings</legend>
            <label>Feed URL <input type="password" autocomplete="new-password" bind:value={feedUrl} required placeholder="On the base URL's site; may hold a passkey" /></label>
            <label>Cookie <input type="password" autocomplete="new-password" bind:value={feedCookie} placeholder="Optional, for example uid=…; pass=…" /></label>
            <label>Feed protocol
              <select bind:value={feedProtocol}>
                <option value="torrent">Torrent</option>
                <option value="usenet">Usenet</option>
              </select>
            </label>
          </fieldset>
        {/if}
      {:else if driver === 'cardigann'}
        <label>Definition <input bind:value={definitionId} oninput={() => { searchOriginPreview = undefined; }} required pattern="[a-z0-9][a-z0-9._\-]*" placeholder="Definition file name without .yml" /></label>
        {#if !selected && searchOriginPreview?.id === definitionId}
          <p role="status">Searches also contact {searchOriginPreview.origin}.</p>
        {/if}
        {#if selected?.settingsSet?.length}
          <p class="subtle">Stored settings: {selected.settingsSet.join(', ')}. Values are never shown.</p>
        {/if}
        {#if selected}
          <label class="check"><input type="checkbox" bind:checked={replaceSettings} /> Replace stored settings</label>
        {/if}
        {#if replaceSettings}
          <fieldset class="settings">
            <legend>Definition settings</legend>
            {#each settings as entry, index (index)}
              <div class="setting">
                <label>Setting name <input bind:value={entry.name} required /></label>
                <label>Setting value <input type="password" autocomplete="new-password" bind:value={entry.value} /></label>
                <button class="button secondary" type="button" onclick={() => { settings = settings.filter((_, other) => other !== index); }}>Remove setting</button>
              </div>
            {/each}
            <button class="button secondary" type="button" onclick={() => { settings = [...settings, { name: '', value: '' }]; }}>Add setting</button>
          </fieldset>
        {/if}
      {:else}
        <label>API key <input type="password" autocomplete="new-password" bind:value={key} disabled={clearKey} /></label>
        {#if selected?.apiKeySet}
          <label class="check"><input type="checkbox" bind:checked={clearKey} /> Clear stored key</label>
        {/if}
      {/if}
      <label>Priority <input type="number" min="1" max="50" bind:value={priority} required /></label>
      <label>Movie categories <input bind:value={categories} placeholder="2000, 2040" /></label>
      <div class="tv-categories">
        <label>TV categories
          <input bind:this={tvInput} bind:value={tvCategories} disabled={tvDisabled} placeholder="5000"
            aria-describedby={tvError ? 'tv-category-help tv-category-error' : 'tv-category-help'}
            aria-invalid={tvError ? true : undefined} oninput={() => { tvError = ''; }} />
        </label>
        <p id="tv-category-help" class="subtle">Leave blank to use category 5000 and its subcategories.</p>
        <label class="check">
          <input type="checkbox" bind:checked={tvDisabled} onchange={() => { tvError = ''; }} /> Disable targeted TV searches
        </label>
        {#if tvError}<p id="tv-category-error" class="banner error" role="alert">{tvError}</p>{/if}
      </div>
      <label>Tags <input bind:value={tags} /></label>
      <label class="check"><input type="checkbox" bind:checked={interactive} /> Interactive search</label>
      <label class="check"><input type="checkbox" bind:checked={automatic} /> Automatic search</label>
      <label class="check"><input type="checkbox" bind:checked={rss} /> RSS</label>
      {#if rss}
        <label>RSS interval (minutes) <input type="number" min="10" max="1440" bind:value={interval} required /></label>
      {/if}
      {#key selected?.id}
        {#if znab}
          <SearchParameters reported={selected?.driver === driver ? selected?.capabilities?.modes : undefined} bind:overrides={searchParameters} />
        {/if}
        {#if torrent}
          <TorrentSettings {principal} bind:policy={torrentPolicy} bind:clientHint={downloadClientHint} />
        {/if}
      {/key}
      <details open={!!ircDefinitionId}>
        <summary>IRC announces</summary>
        <label>IRC definition <input bind:value={ircDefinitionId} maxlength="128" pattern="[A-Za-z0-9_.\-]*" placeholder="autobrr identifier, for example torrentleech" /></label>
        <label class="check"><input type="checkbox" bind:checked={enableIrc} disabled={!ircDefinitionId.trim()} /> Take announces from IRC</label>
        {#if selected?.ircSettingsSet?.length}
          <p class="subtle">Stored IRC settings: {selected.ircSettingsSet.join(', ')}. Values are never shown.</p>
        {/if}
        {#if selected}
          <label class="check"><input type="checkbox" bind:checked={replaceIrcSettings} /> Replace stored IRC settings</label>
        {/if}
        {#if replaceIrcSettings}
          <fieldset class="settings">
            <legend>IRC definition settings</legend>
            {#each ircSettings as entry, index (index)}
              <div class="setting">
                <label>IRC setting name <input bind:value={entry.name} required /></label>
                <label>IRC setting value <input type="password" autocomplete="new-password" bind:value={entry.value} /></label>
                <button class="button secondary" type="button" onclick={() => { ircSettings = ircSettings.filter((_, other) => other !== index); }}>Remove IRC setting</button>
              </div>
            {/each}
            <button class="button secondary" type="button" onclick={() => { ircSettings = [...ircSettings, { name: '', value: '' }]; }}>Add IRC setting</button>
          </fieldset>
        {/if}
        <p class="subtle">Channels are bound to this indexer under IRC networks. While IRC is healthy, RSS polls four times less often.</p>
      </details>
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
        <button class="button primary" disabled={busy}>
          {driver === 'cardigann' && !selected && searchOriginPreview?.id === definitionId ? 'Confirm and save indexer' : 'Save indexer'}
        </button>
        <button class="button secondary" type="button" disabled={busy} onclick={() => { editing = false; key = ''; }}>Cancel</button>
      </div>
    </form>
  {:else if captchaFor && captcha}
    <form class="indexer-form" aria-label="Captcha" onsubmit={(event) => { event.preventDefault(); void run(solveCaptcha); }}>
      <img class="captcha" src={`data:${captcha.contentType};base64,${captcha.image}`} alt={`Captcha for ${captchaFor.name}`} />
      <label>Captcha answer <input bind:value={answer} required maxlength="256" autocomplete="off" /></label>
      <div class="actions">
        <button class="button primary" disabled={busy}>Submit answer</button>
        <button class="button secondary" type="button" disabled={busy} onclick={() => { captcha = undefined; captchaFor = undefined; }}>Cancel</button>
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
          <p class="subtle">{driverNames[row.driver ?? 'newznab']}{row.definitionId ? ` (${row.definitionId})` : ''} · Priority {row.priority}</p>
          {#if row.ircDefinitionId}
            <p class="subtle">IRC: {row.ircDefinitionId}{row.enableIrc ? '' : ' (off)'}{row.ircFacet ? ` · ${row.ircFacet.state}` : ''}</p>
          {/if}
          {#if row.capabilities}
            <p class="subtle">Categories advertised: {row.capabilities.categories.map((category) => category.name).join(', ') || 'None'}</p>
          {/if}
          <div class="actions">
            {#if can(principal, 'indexer:update')}
              <button class="button secondary" type="button" disabled={busy || confirming} onclick={() => run(() => edit(row.id))}>Edit</button>
            {/if}
            {#if can(principal, 'indexer:execute')}
              <button class="button secondary" type="button" disabled={busy || editing || confirming} onclick={() => run(() => testConnection(row.id))}>Test connection</button>
              {#if row.driver === 'cardigann'}
                <button class="button secondary" type="button" disabled={busy || editing || confirming} onclick={() => run(() => showCaptcha(row))}>Answer captcha</button>
              {/if}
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
  .button-row { display: flex; flex-wrap: wrap; gap: .5rem; }
  .indexer-form, label { display: grid; gap: 0.4rem; }
  .indexer-form { gap: 0.8rem; margin-bottom: 1rem; }
  label.check { display: flex; align-items: center; }
  .tv-categories { display: grid; gap: 0.4rem; }
  .tv-categories p { margin: 0; }
  input:not([type='checkbox']), select { width: 100%; }
  .actions { display: flex; flex-wrap: wrap; gap: 0.5rem; }
  details label { margin-block: 0.5rem; }
  fieldset.settings { display: grid; gap: 0.6rem; }
  .setting { display: grid; gap: 0.4rem; }
  img.captcha { max-width: 100%; image-rendering: pixelated; justify-self: start; }
</style>
