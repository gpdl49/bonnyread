<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  let { principal, policy = $bindable(), clientHint = $bindable() }: {
    principal: Schema['Principal'] | undefined;
    policy: NonNullable<Schema['IndexerTorrentPolicy']>;
    clientHint: string;
  } = $props();

  const api = createAPI(base);
  // The current settings endpoint exposes the singleton without its ID.
  const movieClientId = 'movie';
  let configured = $state(false);
  let loading = $state(false);
  let error = $state('');
  let details = $state<HTMLDetailsElement>();
  let loadedClientHint = $state('');

  const minimums = [
    { field: 'minSeeders', label: 'Minimum seeders', max: 2147483647, step: 1 },
    { field: 'seedRatio', label: 'Minimum seed ratio', max: 100, step: 'any' },
    { field: 'seedSeconds', label: 'Minimum seed time (seconds)', max: 31536000, step: 1 },
    { field: 'packSeedSeconds', label: 'Minimum season pack seed time (seconds)', max: 31536000, step: 1 }
  ] as const;
  const flags = [
    { field: 'preferMagnet', label: 'Prefer magnet links' },
    { field: 'rejectBlockedExtensions', label: 'Reject blocked extensions' }
  ] as const;

  onMount(() => {
    loadedClientHint = clientHint;
    if (can(principal, 'settings:read')) void loadClient();
  });

  async function loadClient() {
    loading = true;
    try {
      configured = (await read(api.GET('/api/v1/settings/download-client'))).configured;
    } catch (cause) {
      error = describe(cause);
    } finally {
      loading = false;
    }
  }
</script>

<details bind:this={details}>
  <summary>Torrent settings</summary>
  <p class="subtle" id="indexer-seed-defaults">Leave minimums blank to use the default behavior.</p>
  {#each minimums as { field, label, max, step } (field)}
    <label>{label}
      <input type="number" min="0" {max} {step} aria-describedby="indexer-seed-defaults"
        bind:value={() => policy[field], (value) => { policy[field] = value ?? undefined; }}
        oninvalid={() => { if (details) details.open = true; }} />
    </label>
  {/each}
  {#each flags as { field, label } (field)}
    <label>{label}
      <select bind:value={policy[field]}>
        <option value={undefined}>Default</option>
        <option value={true}>Yes</option>
        <option value={false}>No</option>
      </select>
    </label>
  {/each}
  <label>Preferred download client
    <select bind:value={clientHint} disabled={loading}
      aria-describedby={error ? 'indexer-client-error' : undefined}>
      <option value="">No preference</option>
      {#if configured}<option value={movieClientId}>Configured torrent client</option>{/if}
      {#if loadedClientHint && (!configured || loadedClientHint !== movieClientId)}
        <option value={loadedClientHint}>Stored client ({loadedClientHint})</option>
      {/if}
    </select>
  </label>
  {#if error}<p id="indexer-client-error" class="banner error" role="alert">{error}</p>{/if}
</details>

<style>
  label { display: grid; gap: 0.4rem; margin-block: 0.5rem; }
  input, select { width: 100%; min-width: 0; }
</style>
