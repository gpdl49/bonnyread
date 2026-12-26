<script lang="ts">
  import TVProviderRequestForm from './TVProviderRequestForm.svelte';
  import TVRequestForm from './TVRequestForm.svelte';
  import TVSlotPicker from './TVSlotPicker.svelte';
  import type { TVDiscovery } from './discovery.svelte';
  import type { RequestBook } from './requests.svelte';
  import type { TVDiscoveryResult } from './requests';

  let { discovery, book }: { discovery: TVDiscovery; book: RequestBook } = $props();

  let query = $state('');

  const requestable = $derived(discovery.target?.status === 'requestable' ? discovery.target.target : undefined);
  const details = $derived(requestable && {
    series: { id: requestable.entityId, title: requestable.title },
    seasons: requestable.seasons.map(({ entityId, number, title }) => ({ id: entityId, number, title: title || `Season ${number}` }))
  });

  // not_in_catalog covers absent series and series outside the request scope alike;
  // either can be asked for by its TMDb id, and the server decides.
  const outcomes = {
    slot_not_requestable: 'Your role cannot request TV series in this quality slot. Ask an administrator.',
    not_in_catalog: 'This series is not in the TV library yet. You can request it below.',
    selection_required: 'TMDb does not identify a single TheTVDB series for this title. An administrator must choose it before it can be requested.'
  } as const;

  function label(result: TVDiscoveryResult) {
    return result.year ? `${result.title} (${result.year})` : result.title;
  }

  /** A check answers for one slot, so choosing another discards it. */
  function slotChanged() {
    discovery.target = undefined;
    discovery.chosen = undefined;
  }

  function submit(event: SubmitEvent) {
    event.preventDefault();
    void discovery.search(query);
  }
</script>

<section class="panel lower-panel" aria-labelledby="tv-discovery-title">
  <header class="panel-head"><h2 id="tv-discovery-title">Find TV series to request</h2></header>
  <form class="lookup" onsubmit={submit}>
    <label>Series title <input type="search" bind:value={query} maxlength="200" required autocomplete="off" /></label>
    <TVSlotPicker {book} onchange={slotChanged} />
    <div class="field-row">
      <button class="button primary" disabled={discovery.busy !== '' || !query.trim()}>
        {discovery.busy === 'search' ? 'Searching…' : 'Search TMDb'}
      </button>
    </div>
  </form>
  {#if discovery.error}<p class="empty" role="alert">{discovery.error}</p>{/if}
  {#if discovery.searched}
    {#if discovery.results.length}
      <ul class="records" aria-label="TMDb matches to request">
        {#each discovery.results as result (result.tmdbId)}
          <li class="record release" data-chosen={discovery.chosen?.tmdbId === result.tmdbId ? 'true' : undefined}>
            <div><strong>{label(result)}</strong><p class="detail">TMDb {result.tmdbId}</p></div>
            <button type="button" class="button secondary" disabled={discovery.busy !== '' || !book.tvSlot}
              aria-label={`Check ${label(result)}`} onclick={() => book.tvSlot && discovery.check(result, book.tvSlot.id)}>
              {discovery.busy === `check:${result.tmdbId}` ? 'Checking…' : 'Check'}
            </button>
          </li>
        {/each}
      </ul>
    {:else}
      <p class="empty" role="status">TMDb has no series matching “{discovery.searched}”.</p>
    {/if}
  {/if}
  {#if discovery.target && discovery.chosen && discovery.target.status !== 'requestable'}
    <p class="empty" role="status">{label(discovery.chosen)}: {outcomes[discovery.target.status]}</p>
  {/if}
</section>

{#if details}
  {#key details.series.id}
    <TVRequestForm {book} {details} fixedSlot />
  {/key}
{:else if discovery.target?.status === 'not_in_catalog' && discovery.chosen}
  {#key discovery.chosen.tmdbId}
    <TVProviderRequestForm {book} tmdbId={discovery.chosen.tmdbId} title={label(discovery.chosen)} />
  {/key}
{/if}

<style>
  .lower-panel { margin-top: 20px; }
  li[data-chosen] { box-shadow: inset 3px 0 0 #5d9ee7; }
</style>
