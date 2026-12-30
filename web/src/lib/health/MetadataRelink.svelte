<script lang="ts">
  import { createAPI, describe, read, type Schema } from '$lib/api';

  let { base, kind, from, suggested = '', refresh }: {
    base: string;
    kind: 'movie' | 'tv';
    from: string;
    suggested?: string;
    refresh: () => void;
  } = $props();

  let to = $state('');
  let opened = $state(false);
  let busy = $state(false);
  let error = $state('');
  let preview = $state<Schema['MetadataRelinkImpact']>();
  let confirmations = $state<string[]>([]);

  const pairKey = (row: Schema['MetadataRelinkEpisode']) => `${row.from}:${row.to}`;
  let conflicts = $derived(preview?.episodes.filter((row) => row.verdict === 'conflict' && row.to) ?? []);
  let unresolvable = $derived(Boolean(preview?.blocked &&
    (conflicts.length === 0 || preview.episodes.some((row) => row.verdict === 'unknown' || (row.verdict === 'conflict' && !row.to)))));

  async function submit(apply: boolean) {
    busy = true;
    error = '';
    try {
      const prior = preview;
      if (!apply) {
        preview = undefined;
        confirmations = [];
      }
      const result = await read(createAPI(base).POST('/api/v1/metadata/relink', {
        body: {
          kind, from, to: to.trim(),
          ...(apply && prior ? {
            preview: prior.preview,
            confirmed: conflicts.filter((row) => confirmations.includes(pairKey(row))).map((row) => ({ from: row.from, to: row.to }))
          } : {})
        }
      }));
      preview = result;
      if (result.applied) refresh();
      else if (apply) error = 'The re-link is blocked. Review the episode mapping.';
    } catch (fault) {
      error = describe(fault);
    } finally {
      busy = false;
    }
  }
</script>

{#if !opened}
  <button type="button" onclick={() => { to = suggested; opened = true; }}>Re-link to another ID</button>
{:else}
  <form onsubmit={(event) => { event.preventDefault(); void submit(false); }}>
    <label>
      {kind === 'tv' ? 'Replacement TVDB ID' : 'Replacement TMDb ID'}
      <input
        value={to} inputmode="numeric" pattern="[1-9][0-9]*" required
        disabled={busy}
        oninput={(event) => { to = event.currentTarget.value; preview = undefined; confirmations = []; }}
      />
    </label>
    <button type="submit" disabled={busy}>Preview re-link</button>
    <button type="button" disabled={busy} onclick={() => { opened = false; preview = undefined; error = ''; }}>Cancel</button>
  </form>
  {#if error}<p role="alert">{error}</p>{/if}
  {#if preview?.applied}
    <p role="status">Re-linked to {preview.toTitle}.</p>
  {:else if preview}
    <p>{preview.fromTitle} ({preview.from}) will use the provider ID for {preview.toTitle} ({preview.to}).</p>
    {#if preview.fold}
      <p>Files, monitoring, requests and history will follow the surviving title. Media files will stay in their current locations.</p>
    {:else}
      <p>The existing title will keep its files, monitoring, requests and history.</p>
    {/if}
    {#if preview.episodes.length}
      <details open={preview.blocked}>
        <summary>Episode mapping ({preview.episodes.length})</summary>
        <ul class="episode-mapping">
          {#each preview.episodes as episode}
            <li>
              Season {episode.season}, episode {episode.number} · {episode.title} · TVDB {episode.from}
              {#if episode.to} → {episode.to}{/if} · {episode.verdict}
              {#if episode.verdict === 'conflict' && episode.to}
                <label>
                  <input type="checkbox" bind:group={confirmations} value={pairKey(episode)} disabled={busy} />
                  These two TVDB IDs describe the same episode
                </label>
              {/if}
            </li>
          {/each}
        </ul>
      </details>
    {/if}
    {#if unresolvable}<p role="status">The provider could not confirm the full mapping. Try a new preview after its records are updated.</p>{/if}
    <button type="button" disabled={busy || unresolvable || confirmations.length !== conflicts.length}
      onclick={() => void submit(true)}>Confirm re-link</button>
  {/if}
{/if}

<style>
  .episode-mapping { max-height: 18rem; overflow: auto; }
</style>
