<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { APIError, createAPI, describe, read, type Schema } from '$lib/api';

  let { editable, unauthenticated }: { editable: boolean; unauthenticated: () => void } = $props();
  const api = createAPI(base);
  let items = $state<Schema['QualitySize'][]>([]);
  let selected = $state('');
  let minimum = $state<number | undefined>();
  let preferred = $state<number | undefined>();
  let maximum = $state<number | undefined>();
  let reserve = $state<number | undefined>();
  let loading = $state(true);
  let busy = $state(false);
  let error = $state('');
  let notice = $state('');

  function selectQuality(id: string) {
    const item = items.find((row) => row.qualityId === id);
    if (!item) return;
    selected = id;
    minimum = item.minMbPerMinute;
    preferred = item.preferredMbPerMinute;
    maximum = item.maxMbPerMinute ?? undefined;
  }

  function showError(cause: unknown) {
    if (cause instanceof APIError && cause.status === 401) unauthenticated();
    else if (cause instanceof APIError && cause.status === 501) error = 'Movie evaluation settings are unavailable.';
    else error = describe(cause);
  }

  onMount(() => {
    void Promise.all([read(api.GET('/api/v1/quality-sizes')), read(api.GET('/api/v1/free-space'))])
      .then(([sizes, space]) => {
        items = sizes.items;
        selectQuality(items.find((row) => row.qualityId === 'WEBDL-1080p')?.qualityId ?? items[0]?.qualityId ?? '');
        reserve = space.minimumFreeBytes;
      })
      .catch(showError)
      .finally(() => { loading = false; });
  });

  async function saveSize(event: SubmitEvent) {
    event.preventDefault();
    if (busy || minimum === undefined || preferred === undefined) return;
    busy = true;
    error = notice = '';
    try {
      const saved = await read(api.PUT('/api/v1/quality-sizes/{qualityId}', {
        params: { path: { qualityId: selected } },
        body: { minMbPerMinute: minimum, preferredMbPerMinute: preferred, maxMbPerMinute: maximum ?? null }
      }));
      items = items.map((row) => row.qualityId === saved.qualityId ? saved : row);
      selectQuality(saved.qualityId);
      notice = `Saved size definition for ${saved.qualityId}.`;
    } catch (cause) {
      showError(cause);
    } finally {
      busy = false;
    }
  }

  async function saveReserve(event: SubmitEvent) {
    event.preventDefault();
    if (busy || reserve === undefined) return;
    busy = true;
    error = notice = '';
    try {
      const settings = await read(api.PUT('/api/v1/free-space', { body: { minimumFreeBytes: reserve } }));
      reserve = settings.minimumFreeBytes;
      notice = 'Saved the free space reserve.';
    } catch (cause) {
      showError(cause);
    } finally {
      busy = false;
    }
  }
</script>

<section class="panel" aria-labelledby="quality-size-title">
  <header class="panel-head"><h2 id="quality-size-title">Quality sizes</h2></header>
  {#if error}<p class="banner error" role="alert">{error}</p>{/if}
  {#if notice}<p class="banner" role="status">{notice}</p>{/if}
  {#if loading}
    <p class="empty" role="status">Loading quality sizes…</p>
  {:else if items.length}
    <form onsubmit={saveSize}>
      <div class="number-fields">
        <label class="field">
          <span>Movie quality</span>
          <select value={selected} disabled={busy} onchange={(event) => selectQuality(event.currentTarget.value)}>
            {#each items as item (item.qualityId)}
              <option value={item.qualityId}>{item.qualityId}</option>
            {/each}
          </select>
        </label>
        <label class="field">
          <span>Minimum size (MB/min)</span>
          <input type="number" min="0" max="1000000" step="any" required bind:value={minimum} readonly={!editable} />
        </label>
        <label class="field">
          <span>Preferred size (MB/min)</span>
          <input type="number" min="0" max="1000000" step="any" required bind:value={preferred} readonly={!editable} />
        </label>
        <label class="field">
          <span>Maximum size (MB/min)</span>
          <input type="number" min="0" max="1000000" step="any" bind:value={maximum} readonly={!editable} />
        </label>
      </div>
      <p class="subtle">Zero preferred size favors larger releases. Leave the maximum empty for no limit.</p>
      {#if editable}<button class="button primary" type="submit" disabled={busy}>Save size definition</button>{/if}
    </form>
    <form onsubmit={saveReserve}>
      <label class="field">
        <span>Minimum free space (bytes)</span>
        <input type="number" min="0" max="9007199254740991" step="1" required bind:value={reserve} readonly={!editable} />
      </label>
      <p class="subtle">This reserve remains available after accounting for the known payload size.</p>
      {#if editable}<button class="button secondary" type="submit" disabled={busy}>Save free space reserve</button>{/if}
    </form>
  {/if}
</section>

<style>
  form { display: grid; gap: 8px; padding: 12px 0; }
  form + form { border-top: 1px solid var(--line); }
  .field { display: grid; gap: 4px; }
  .button { justify-self: start; }
  .subtle { margin: 0; }
</style>
