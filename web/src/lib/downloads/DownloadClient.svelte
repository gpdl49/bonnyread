<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, request, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  const endpoint = '/api/v1/settings/download-client';
  const modeLabels: Record<Schema['TorrentClientMode'], string> = {
    cookie: 'qBittorrent WebUI login', bearer: 'qBittorrent API key', qui: 'Qui client proxy', transmission: 'Transmission RPC',
    deluge: 'Deluge Web UI', rtorrent: 'rTorrent XML-RPC', blackhole: 'Torrent blackhole'
  };
  // Modes that sign in with a username. The others use only a key.
  const usernameLabels: Partial<Record<Schema['TorrentClientMode'], string>> = {
    cookie: 'WebUI username', transmission: 'RPC username', rtorrent: 'Gateway username'
  };
  const secretLabels: Partial<Record<Schema['TorrentClientMode'], string>> = {
    cookie: 'WebUI password', bearer: 'API key', qui: 'Client proxy key', transmission: 'RPC password',
    deluge: 'Web UI password', rtorrent: 'Gateway password'
  };
  // Modes whose credentials are optional: an rTorrent gateway may have none.
  const optionalCredentials: Partial<Record<Schema['TorrentClientMode'], boolean>> = { rtorrent: true };
  const urlLabels: Partial<Record<Schema['TorrentClientMode'], string>> = { rtorrent: 'XML-RPC endpoint' };
  const obligationLabels: Record<Schema['SeedObligationMode'], string> = {
    ratio_or_time: 'Ratio or time', ratio_and_time: 'Ratio and time', time_only: 'Time only'
  };
  const removalLabels: Record<Schema['TorrentSeedingSettings']['removal'], string> = {
    remove: 'Remove the torrent, keep its data', remove_data: 'Remove the torrent and its data'
  };
  const defaults: Schema['TorrentSeedingSettings'] = {
    removal: 'remove', removeLinkedData: false, seedMode: 'ratio_or_time', seedRatio: 1, seedSeconds: 259200,
    stallPublicSeconds: 21600, stallPrivateSeconds: 86400, seedPollSeconds: 300
  };

  let settings = $state<Schema['TorrentClient']>();
  let mode = $state<Schema['TorrentClientMode']>('cookie');
  let url = $state('');
  let username = $state('');
  let secret = $state('');
  let watchDir = $state('');
  let completedDir = $state('');
  let settleSeconds = $state(60);
  // The max_age threshold in hours; 0 turns it off.
  let maxAgeHours = $state(168);
  let maxAgeAction = $state<NonNullable<Schema['TorrentBlackholeSettings']['maxAgeAction']>>('notify');
  let saveMagnetFiles = $state(false);
  let busy = $state(false);
  let error = $state('');
  let status = $state('');
  let confirming = $state(false);
  // Form units: hours for seeding time, minutes for no-progress thresholds.
  let seeding = $state({ ...defaults });
  let seedHours = $state(72);
  let stallPublicMinutes = $state(360);
  let stallPrivateMinutes = $state(1440);

  function showSeeding(value: Schema['TorrentSeedingSettings'] | undefined) {
    seeding = { ...(value ?? defaults) };
    seedHours = seeding.seedSeconds / 3600;
    stallPublicMinutes = seeding.stallPublicSeconds / 60;
    stallPrivateMinutes = seeding.stallPrivateSeconds / 60;
  }
  const manage = $derived(can(principal, 'settings:manage'));

  onMount(() => void run(async () => {
    settings = await read(api.GET(endpoint));
    mode = settings.mode ?? 'cookie';
    url = settings.url ?? '';
    showBlackhole(settings.blackhole);
    showSeeding(settings.seeding);
  }));

  function showBlackhole(value: Schema['TorrentBlackholeSettings'] | undefined) {
    watchDir = value?.watchDir ?? '';
    completedDir = value?.completedDir ?? '';
    settleSeconds = value?.settleSeconds ?? 60;
    maxAgeHours = (value?.maxAgeSeconds ?? 604800) / 3600;
    maxAgeAction = value?.maxAgeAction ?? 'notify';
    saveMagnetFiles = value?.saveMagnetFiles ?? false;
  }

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
    const body = {
      ...seeding, seedSeconds: Math.round(seedHours * 3600),
      stallPublicSeconds: Math.round(stallPublicMinutes * 60), stallPrivateSeconds: Math.round(stallPrivateMinutes * 60)
    };
    const credentials = optionalCredentials[mode] && !username && !secret
      ? {}
      : { secret, ...(usernameLabels[mode] ? { username } : {}) };
    const connection = mode === 'blackhole'
      ? { blackhole: { watchDir, completedDir, settleSeconds, maxAgeSeconds: Math.round(maxAgeHours * 3600), maxAgeAction, saveMagnetFiles } }
      : { url, ...credentials };
    settings = await read(api.PUT(endpoint, { body: { mode, seeding: body, ...connection } }));
    url = settings.url ?? '';
    showBlackhole(settings.blackhole);
    showSeeding(settings.seeding);
    secret = '';
    username = '';
    status = 'Download client saved.';
  }

  async function testConnection() {
    const result = await read(api.POST('/api/v1/settings/download-client/test'));
    status = `Connected. Client version: ${result.webApiVersion}.`;
  }

  async function remove() {
    await request(api.DELETE(endpoint));
    settings = { configured: false };
    showSeeding(undefined);
    mode = 'cookie';
    url = '';
    username = '';
    secret = '';
    showBlackhole(undefined);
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
        <label>Connection
          <select bind:value={mode} onchange={() => { username = ''; secret = ''; }}>
            {#each Object.entries(modeLabels) as [value, label] (value)}
              <option {value}>{label}</option>
            {/each}
          </select>
        </label>
        {#if mode === 'blackhole'}
          <p>Bonnyread writes each torrent into the watch folder as <code>&lt;download ID&gt;.torrent</code>. Your client must put the finished download into the completed folder named with that ID, as a folder or a file with an extension. The completed folder must be inside the download folder. Only the node that saves the blackhole runs it. Bonnyread never removes anything from either folder.</p>
          <label>Watch folder <input bind:value={watchDir} required /></label>
          <label>Completed folder <input bind:value={completedDir} required /></label>
          <label>Settle time (seconds) <input type="number" min="1" max="86400" step="1" bind:value={settleSeconds} required /></label>
          <label>Maximum age (hours, 0 for none) <input type="number" min="0" max="8760" step="any" bind:value={maxAgeHours} required /></label>
          <label>At the maximum age
            <select bind:value={maxAgeAction}>
              <option value="notify">Notify once and keep waiting</option>
              <option value="fail">Fail the download and search again</option>
            </select>
          </label>
          <label class="check"><input type="checkbox" bind:checked={saveMagnetFiles} />
            Save magnet links as <code>&lt;download ID&gt;.magnet</code> files</label>
        {:else}
        <label>{urlLabels[mode] ?? 'Base URL'}
          <input type="url" bind:value={url} required />
        </label>
        {/if}
        {#if mode === 'qui'}
          <p>Enter the Qui base URL and paste the key from its Client proxy URL.</p>
        {/if}
        {#if mode === 'transmission'}
          <p>Requires Transmission 4.0.x (RPC v17) with RPC authentication on. A URL without a path uses <code>/transmission/rpc</code>.</p>
        {/if}
        {#if mode === 'deluge'}
          <p>Requires Deluge 2 with the Web UI connected to its daemon. If Deluge sees the download folder at another path, add a remote path mapping.</p>
        {/if}
        {#if mode === 'rtorrent'}
          <p>Requires rTorrent 0.9.8 behind an HTTP XML-RPC gateway, for example <code>https://host/RPC2</code>. Credentials are optional and need HTTPS or a loopback address. If rTorrent sees the download folder at another path, add a remote path mapping.</p>
        {/if}
        {#if usernameLabels[mode]}
          <label>{usernameLabels[mode]} <input bind:value={username} autocomplete="off" required={!optionalCredentials[mode]} /></label>
        {/if}
        {#if secretLabels[mode]}
          <label>{secretLabels[mode]}
            <input type="password" bind:value={secret} autocomplete="new-password" required={!optionalCredentials[mode]} />
          </label>
        {/if}
        <fieldset hidden={mode === 'blackhole'}>
          <legend>Seeding and failures</legend>
          <p>The indexer's minimum ratio and seeding time apply when it sets them. These values apply otherwise.</p>
          <label>Seed obligation
            <select bind:value={seeding.seedMode}>
              {#each Object.entries(obligationLabels) as [value, label] (value)}
                <option {value}>{label}</option>
              {/each}
            </select>
          </label>
          <label>Minimum ratio <input type="number" min="0" max="100" step="0.01" bind:value={seeding.seedRatio} required /></label>
          <label>Minimum seeding time (hours) <input type="number" min="0" max="8760" step="any" bind:value={seedHours} required /></label>
          <label>After the seed goal
            <select bind:value={seeding.removal}>
              {#each Object.entries(removalLabels) as [value, label] (value)}
                <option {value}>{label}</option>
              {/each}
            </select>
          </label>
          <label class="check"><input type="checkbox" bind:checked={seeding.removeLinkedData} />
            Also delete data a library file shares by hardlink</label>
          <label>Fail public torrents without progress after (minutes)
            <input type="number" min="1" max="43200" step="any" bind:value={stallPublicMinutes} required /></label>
          <label>Fail private torrents without progress after (minutes)
            <input type="number" min="1" max="43200" step="any" bind:value={stallPrivateMinutes} required /></label>
          <label>Seeding check interval (seconds)
            <input type="number" min="1" max="86400" step="1" bind:value={seeding.seedPollSeconds} required /></label>
        </fieldset>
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
  fieldset { flex-basis: 100%; display: flex; flex-wrap: wrap; align-items: end; gap: .75rem; }
  fieldset > p { flex-basis: 100%; margin: 0; }
  fieldset[hidden] { display: none; }
  label.check { display: flex; align-items: center; gap: .4rem; }
</style>
