<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, request, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  const endpoint = '/api/v1/settings/download-client';
  const modeLabels = { cookie: 'qBittorrent WebUI login', bearer: 'qBittorrent API key', qui: 'Qui client proxy' };

  let settings = $state<Schema['TorrentClient']>();
  let mode = $state<Schema['TorrentClientMode']>('cookie');
  let url = $state('');
  let username = $state('');
  let secret = $state('');
  let busy = $state(false);
  let error = $state('');
  let status = $state('');
  let confirming = $state(false);
  const manage = $derived(can(principal, 'settings:manage'));

  onMount(() => void run(async () => {
    settings = await read(api.GET(endpoint));
    mode = settings.mode ?? 'cookie';
    url = settings.url ?? '';
  }));

  async function run(work: () => Promise<void>) {
    if (busy) return;
    busy = true;
    error = '';
    status = '';
    try { await work(); }
    catch (cause) { error = describe(cause); }
    finally { busy = false; }
  }

  async function save() {
    settings = await read(api.PUT(endpoint, { body: { url, mode, secret, ...(mode === 'cookie' ? { username } : {}) } }));
    url = settings.url ?? '';
    secret = '';
    username = '';
    status = 'Download client saved.';
  }

  async function testConnection() {
    const result = await read(api.POST('/api/v1/settings/download-client/test'));
    status = `Connected to WebAPI ${result.webApiVersion}.`;
  }

  async function remove() {
    await request(api.DELETE(endpoint));
    settings = { configured: false };
    mode = 'cookie';
    url = '';
    username = '';
    secret = '';
    confirming = false;
    status = 'Download client removed.';
  }
</script>

<section id="download-client" class="panel" aria-labelledby="download-client-heading">
  <h2 id="download-client-heading">Download client</h2>
  {#if error}<p role="alert">{error}</p>{/if}
  {#if status}<p role="status">{status}</p>{/if}
  {#if settings}
    {#if settings.configured && settings.mode}
      <p>{modeLabels[settings.mode]} at <code>{settings.url}</code></p>
    {:else}
      <p>No torrent client configured.</p>
    {/if}
    {#if manage}
      <form onsubmit={(event) => { event.preventDefault(); void run(save); }}>
        <label>Authentication
          <select bind:value={mode} onchange={() => { username = ''; secret = ''; }}>
            {#each Object.entries(modeLabels) as [value, label] (value)}
              <option {value}>{label}</option>
            {/each}
          </select>
        </label>
        <label>Base URL
          <input type="url" bind:value={url} required />
        </label>
        {#if mode === 'qui'}
          <p>Enter the Qui base URL and paste the key from its Client proxy URL.</p>
        {/if}
        {#if mode === 'cookie'}
          <label>WebUI username <input bind:value={username} autocomplete="off" required /></label>
        {/if}
        <label>{mode === 'cookie' ? 'WebUI password' : mode === 'qui' ? 'Client proxy key' : 'API key'}
          <input type="password" bind:value={secret} autocomplete="new-password" required />
        </label>
        <button type="submit" disabled={busy}>Save download client</button>
      </form>
      {#if settings.configured}
        <button type="button" disabled={busy} onclick={() => void run(testConnection)}>Test connection</button>
        {#if confirming}
          <p>Removing the client pauses tracking for downloads it is still handling.</p>
          <button type="button" disabled={busy} onclick={() => void run(remove)}>Remove download client</button>
          <button type="button" disabled={busy} onclick={() => { confirming = false; }}>Cancel</button>
        {:else}
          <button type="button" disabled={busy} onclick={() => { confirming = true; }}>Remove client</button>
        {/if}
      {/if}
    {/if}
  {/if}
</section>

<style>
  form { display: flex; flex-wrap: wrap; align-items: end; gap: .75rem; margin-block: 1rem; }
  label { display: grid; gap: .25rem; }
  form > p { flex-basis: 100%; margin: 0; }
</style>
