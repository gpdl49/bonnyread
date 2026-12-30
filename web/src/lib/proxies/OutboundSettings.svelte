<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, readPages, request, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  type Proxy = Schema['OutboundProxy'];
  type Solver = Schema['OutboundSolver'];
  type RequestKind = Schema['OutboundRequestKind'];
  const requestKinds: { value: RequestKind; label: string }[] = [
    { value: 'trackers', label: 'Trackers' },
    { value: 'download_clients', label: 'Download clients (NZBFast)' },
    { value: 'metadata', label: 'Metadata' },
    { value: 'sign_in', label: 'Sign-in' },
    { value: 'notifications', label: 'Notifications' },
    { value: 'feeds', label: 'Feeds' }
  ];
  type Indexer = Schema['Indexer'];
  type Target = Schema['NotificationTarget'];

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  const headers = (version: number) => ({ 'If-Match': `"${version}"` });
  const patch = { 'Content-Type': 'application/merge-patch+json' };

  let proxies = $state<Proxy[]>([]);
  let solvers = $state<Solver[]>([]);
  let indexers = $state<Indexer[]>([]);
  let targets = $state<Target[]>([]);
  let edit = $state<{ type: 'proxy'; row?: Proxy } | { type: 'solver'; row?: Solver }>();
  let assignment = $state<'indexer' | 'notification'>();
  let selected = $state('');
  let proxyId = $state('');
  let solverId = $state('');

  let name = $state('');
  let url = $state('');
  let proxyKind = $state<Proxy['kind']>('http');
  let solverKind = $state<Solver['kind']>('flaresolverr');
  let username = $state('');
  let password = $state('');
  let clearCredentials = $state(false);
  let isDefault = $state(false);
  let defaultKinds = $state<RequestKind[]>([]);
  let maxSessions = $state(2);
  let timeoutSeconds = $state(30);
  let confirming = $state(false);
  let loaded = $state(false);
  let busy = $state(false);
  let error = $state('');
  let status = $state('');

  const manage = $derived(can(principal, 'settings:manage'));
  const assignIndexer = $derived(can(principal, 'indexer:read') && can(principal, 'indexer:update'));
  const assignTarget = $derived(can(principal, 'notification:read') && can(principal, 'notification:update'));

  onMount(() => { void run(refresh); });

  async function run(work: () => Promise<void>) {
    if (busy) return;
    busy = true;
    error = '';
    status = '';
    try { await work(); }
    catch (cause) { error = describe(cause); }
    finally { busy = false; }
  }

  async function refresh() {
    [proxies, solvers] = await Promise.all([
      read(api.GET('/api/v1/settings/proxies')),
      read(api.GET('/api/v1/settings/solvers'))
    ]);
    loaded = true;
  }

  function openEditor(value: NonNullable<typeof edit>) {
    edit = value;
    assignment = undefined;
    confirming = false;
    name = value.row?.name ?? '';
    url = value.row?.url ?? '';
    username = '';
    password = '';
    clearCredentials = false;
    if (value.type === 'proxy') {
      proxyKind = value.row?.kind ?? 'http';
      isDefault = value.row?.isDefault ?? false;
      defaultKinds = value.row ? [...value.row.defaultKinds] : ['trackers'];
    } else {
      solverKind = value.row?.kind ?? 'flaresolverr';
      maxSessions = value.row?.maxSessions ?? 2;
      timeoutSeconds = value.row?.timeoutSeconds ?? 30;
    }
  }

  function closeEditor() {
    edit = undefined;
    username = '';
    password = '';
  }

  async function save() {
    if (!edit) return;
    const { row } = edit;
    if (edit.type === 'proxy') {
      const body = {
        name, kind: proxyKind, url, isDefault,
        ...(isDefault ? { defaultKinds } : {}),
        ...(clearCredentials ? { username: null, password: null } : {
          ...(username ? { username } : {}), ...(password ? { password } : {})
        })
      };
      if (row) {
        await read(api.PATCH('/api/v1/settings/proxies/{id}', {
          params: { path: { id: row.id }, header: headers(row.version) }, headers: patch, body
        }));
      } else {
        await read(api.POST('/api/v1/settings/proxies', { body }));
      }
    } else {
      const body = { name, kind: solverKind, url, maxSessions, timeoutSeconds };
      if (row) {
        await read(api.PATCH('/api/v1/settings/solvers/{id}', {
          params: { path: { id: row.id }, header: headers(row.version) }, headers: patch, body
        }));
      } else {
        await read(api.POST('/api/v1/settings/solvers', { body }));
      }
    }
    closeEditor();
    await refresh();
    status = 'Outbound settings saved.';
  }

  async function remove() {
    if (!edit?.row) return;
    const params = { path: { id: edit.row.id }, header: headers(edit.row.version) };
    if (edit.type === 'proxy') await request(api.DELETE('/api/v1/settings/proxies/{id}', { params }));
    else await request(api.DELETE('/api/v1/settings/solvers/{id}', { params }));
    closeEditor();
    await refresh();
    status = 'Outbound connection deleted.';
  }

  async function openAssignment(type: NonNullable<typeof assignment>) {
    closeEditor();
    assignment = undefined;
    if (type === 'indexer') {
      indexers = await readPages((cursor) => read(api.GET('/api/v1/indexers', { params: { query: { cursor } } })));
    } else {
      targets = (await readPages((cursor) => read(api.GET('/api/v1/notification-targets', {
        params: { query: { cursor } }
      })))).filter((target) => target.driver !== 'script');
    }
    assignment = type;
    selected = '';
    selectionTag = '';
  }

  let selectionTag = $state('');

  async function loadAssignment(id: string) {
    selected = id;
    selectionTag = '';
    proxyId = '';
    solverId = '';
    if (!id) return;
    if (assignment === 'indexer') {
      const row = await read(api.GET('/api/v1/settings/proxies/indexers/{id}', { params: { path: { id } } }));
      proxyId = row.proxyId ?? '';
      solverId = row.solverId ?? '';
      selectionTag = headers(row.version)['If-Match'];
    } else {
      const row = await read(api.GET('/api/v1/settings/proxies/notification-targets/{id}', { params: { path: { id } } }));
      proxyId = row.proxyId ?? '';
      selectionTag = headers(row.version)['If-Match'];
    }
  }

  async function saveAssignment() {
    if (!selected || !selectionTag) return;
    const header = { 'If-Match': selectionTag };
    if (assignment === 'indexer') {
      await read(api.PATCH('/api/v1/settings/proxies/indexers/{id}', {
        params: { path: { id: selected }, header }, headers: patch,
        body: { proxyId: proxyId || null, solverId: solverId || null }
      }));
    } else {
      await read(api.PATCH('/api/v1/settings/proxies/notification-targets/{id}', {
        params: { path: { id: selected }, header }, headers: patch,
        body: { proxyId: proxyId || null }
      }));
    }
    assignment = undefined;
    status = 'Outbound assignment saved.';
  }
</script>

<section class="panel" aria-labelledby="outbound-settings-title">
  <div class="panel-head">
    <h2 id="outbound-settings-title">Proxies and solvers</h2>
    <div class="actions">
      {#if manage}
        <button class="button secondary" onclick={() => openEditor({ type: 'proxy' })} disabled={busy}>Add proxy</button>
        <button class="button secondary" onclick={() => openEditor({ type: 'solver' })} disabled={busy}>Add solver</button>
      {/if}
      {#if assignIndexer}
        <button class="button secondary" onclick={() => run(() => openAssignment('indexer'))} disabled={busy}>Assign to indexer</button>
      {/if}
      {#if assignTarget}
        <button class="button secondary" onclick={() => run(() => openAssignment('notification'))} disabled={busy}>Assign to notification</button>
      {/if}
    </div>
  </div>
  {#if error}<p class="banner error" role="alert">{error}</p>{/if}
  {#if status}<p class="banner" role="status">{status}</p>{/if}

  {#if edit}
    <form class="editor" aria-label={edit.type === 'proxy' ? 'Proxy settings' : 'Solver settings'}
      onsubmit={(event) => { event.preventDefault(); void run(save); }}>
      <label>Name <input bind:value={name} required maxlength="100" /></label>
      <label>URL <input bind:value={url} required type="url" maxlength="2048" /></label>
      {#if edit.type === 'proxy'}
        <label>Proxy type
          <select bind:value={proxyKind}>
            <option value="http">HTTP CONNECT</option>
            <option value="socks5">SOCKS5</option>
          </select>
        </label>
        <label>Proxy username <input bind:value={username} type="password" autocomplete="off" maxlength="512" disabled={clearCredentials} /></label>
        <label>Proxy password <input bind:value={password} type="password" autocomplete="new-password" maxlength="512" disabled={clearCredentials} /></label>
        {#if edit.row?.credentialsSet}
          <label class="check"><input type="checkbox" bind:checked={clearCredentials} /> Clear saved credentials</label>
        {/if}
        <label class="check"><input type="checkbox" bind:checked={isDefault} /> Use as the default proxy</label>
        {#if isDefault}
          <fieldset class="request-kinds">
            <legend>Requests that use the default proxy</legend>
            {#each requestKinds as { value, label } (value)}
              <label class="check"><input type="checkbox" {value} bind:group={defaultKinds} /> {label}</label>
            {/each}
            <p>A proxy chosen for a single indexer always applies.</p>
          </fieldset>
        {/if}
      {:else}
        <label>Solver type
          <select bind:value={solverKind}>
            <option value="flaresolverr">FlareSolverr</option>
            <option value="byparr">Byparr</option>
          </select>
        </label>
        <label>Maximum sessions <input type="number" min="1" max="16" bind:value={maxSessions} required /></label>
        <label>Timeout in seconds <input type="number" min="1" max="120" bind:value={timeoutSeconds} required /></label>
      {/if}
      <div class="actions">
        <button class="button primary" type="submit" disabled={busy}>{edit.type === 'proxy' ? 'Save proxy' : 'Save solver'}</button>
        <button class="button secondary" type="button" onclick={closeEditor} disabled={busy}>Cancel</button>
        {#if edit.row}
          {#if confirming}
            <button class="button secondary" type="button" onclick={() => run(remove)} disabled={busy}>Confirm deletion</button>
          {:else}
            <button class="button secondary" type="button" onclick={() => confirming = true} disabled={busy}>Delete</button>
          {/if}
        {/if}
      </div>
    </form>
  {/if}

  {#if assignment}
    <form class="editor" aria-label="Outbound assignment" onsubmit={(event) => { event.preventDefault(); void run(saveAssignment); }}>
      <label>{assignment === 'indexer' ? 'Indexer' : 'Notification target'}
        <select value={selected} onchange={(event) => { const id = event.currentTarget.value; void run(() => loadAssignment(id)); }} disabled={busy} required>
          <option value="">Choose a connection</option>
          {#each (assignment === 'indexer' ? indexers : targets) as row (row.id)}
            <option value={row.id}>{row.name}</option>
          {/each}
        </select>
      </label>
      <div class="field">
        <label for="outbound-assignment-proxy">Proxy</label>
        <select id="outbound-assignment-proxy" bind:value={proxyId} disabled={!selectionTag || busy}>
          <option value="">Use default egress</option>
          {#each proxies as row (row.id)}<option value={row.id}>{row.name}</option>{/each}
        </select>
      </div>
      {#if assignment === 'indexer'}
        <label>Solver
          <select bind:value={solverId} disabled={!selectionTag || busy}>
            <option value="">None</option>
            {#each solvers as row (row.id)}<option value={row.id}>{row.name}</option>{/each}
          </select>
        </label>
      {/if}
      <div class="actions">
        <button class="button primary" type="submit" disabled={!selectionTag || busy}>Save assignment</button>
        <button class="button secondary" type="button" onclick={() => assignment = undefined} disabled={busy}>Cancel</button>
      </div>
    </form>
  {/if}

  {#if proxies.length + solvers.length}
    <ul class="records">
      {#each proxies as row (row.id)}
        <li class="record">
          <div><strong>{row.name}</strong><div class="subtle">{row.kind === 'http' ? 'HTTP CONNECT' : 'SOCKS5'} · {row.url}{row.isDefault ? ' · Default' : ''}{row.credentialsSet ? ' · Credentials saved' : ''}</div></div>
          {#if manage}<button class="button secondary" onclick={() => openEditor({ type: 'proxy', row })} disabled={busy}>Edit<span class="visually-hidden"> {row.name}</span></button>{/if}
        </li>
      {/each}
      {#each solvers as row (row.id)}
        <li class="record">
          <div><strong>{row.name}</strong><div class="subtle">{row.kind === 'byparr' ? 'Byparr' : 'FlareSolverr'} · {row.url}</div></div>
          {#if manage}<button class="button secondary" onclick={() => openEditor({ type: 'solver', row })} disabled={busy}>Edit<span class="visually-hidden"> {row.name}</span></button>{/if}
        </li>
      {/each}
    </ul>
  {:else if loaded}
    <p class="empty">No proxies or solvers configured.</p>
  {/if}
</section>

<style>
  .request-kinds { display: grid; gap: 0.5rem; border: 0; padding: 0; margin: 0; }
  .request-kinds legend { margin-bottom: 0.5rem; }
  .request-kinds p { margin: 0; }
  .actions { display: flex; gap: 0.5rem; flex-wrap: wrap; }
  .editor { display: grid; gap: 0.75rem; max-width: 36rem; padding: 0 18px 18px; }
  .editor .check { display: flex; align-items: center; gap: 0.5rem; }
  .editor input[type="checkbox"] { width: auto; min-height: auto; }
  select { display: block; width: 100%; min-height: 39px; border: 1px solid #b9c8c3; border-radius: 6px; padding: 8px 10px; color: #1c292d; background: white; }
  .record { display: flex; align-items: center; justify-content: space-between; gap: 0.75rem; }
  .editor .actions { margin-top: 0.25rem; }
</style>
