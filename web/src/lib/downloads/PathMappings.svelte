<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  const endpoint = '/api/v1/settings/download-client/path-mappings';
  const clientLabels: Record<Schema['DownloadPathMapping']['client'], string> = {
    torrent: 'Torrent client', nzbfast: 'NZBFast'
  };

  let rows = $state<Schema['DownloadPathMapping'][]>();
  let busy = $state(false);
  let error = $state('');
  let status = $state('');
  const manage = $derived(can(principal, 'settings:manage'));

  onMount(() => void run(async () => {
    rows = (await read(api.GET(endpoint))).items;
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
    rows = (await read(api.PUT(endpoint, { body: { items: rows ?? [] } }))).items;
    status = 'Path mappings saved.';
  }
</script>

<section id="path-mappings" class="panel" aria-labelledby="path-mappings-heading">
  <h2 id="path-mappings-heading">Remote path mappings</h2>
  <p>Use a mapping when a download client sees the download folder at another path than Bonnyread, for example inside its own container. Bonnyread sends save paths in the client's form and reads the client's paths back as local paths. The longest matching prefix wins. Paths that no mapping covers are used unchanged. A blackhole needs no mapping.</p>
  {#if error}<p role="alert">{error}</p>{/if}
  {#if status}<p role="status">{status}</p>{/if}
  {#if rows}
    {#if manage}
      <form onsubmit={(event) => { event.preventDefault(); void run(save); }}>
        {#each rows as row, index (index)}
          <fieldset>
            <legend>Mapping {index + 1}</legend>
            <label>Client
              <select bind:value={row.client}>
                {#each Object.entries(clientLabels) as [value, label] (value)}
                  <option {value}>{label}</option>
                {/each}
              </select>
            </label>
            <label>Remote path <input bind:value={row.remotePrefix} required placeholder="/downloads" /></label>
            <label>Local path <input bind:value={row.localPrefix} required /></label>
            <button type="button" disabled={busy} onclick={() => { rows = rows?.filter((_, i) => i !== index); }}>Remove mapping {index + 1}</button>
          </fieldset>
        {/each}
        <button type="button" disabled={busy} onclick={() => { rows = [...(rows ?? []), { client: 'torrent', remotePrefix: '', localPrefix: '' }]; }}>Add mapping</button>
        <button type="submit" disabled={busy}>Save path mappings</button>
      </form>
    {:else if rows.length}
      <ul>
        {#each rows as row, index (index)}
          <li>{clientLabels[row.client]}: <code>{row.remotePrefix}</code> → <code>{row.localPrefix}</code></li>
        {/each}
      </ul>
    {:else}
      <p>No path mappings.</p>
    {/if}
  {/if}
</section>

<style>
  form { display: flex; flex-wrap: wrap; align-items: end; gap: .75rem; margin-block: 1rem; }
  fieldset { flex-basis: 100%; display: flex; flex-wrap: wrap; align-items: end; gap: .75rem; }
  label { display: grid; gap: .25rem; }
</style>
