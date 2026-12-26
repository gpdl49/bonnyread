<script lang="ts">
  import type { MovieDiscovery, MovieList } from './discovery.svelte';
  import type { RequestBook } from './requests.svelte';
  import type { MovieDiscoveryResult } from './requests';

  let { discovery, book }: { discovery: MovieDiscovery; book: RequestBook } = $props();

  let list = $state<MovieList>('trending');
  let searchOnFulfil = $state(true);
  let outcome = $state<{ ok: boolean; message: string }>();
  let chosenSlot = $state('');
  // The principal's requestable movie slots, default first; the first is preselected.
  const slots = $derived(book.movieSlots ?? []);
  const slotId = $derived(slots.some(({ id }) => id === chosenSlot) ? chosenSlot : slots[0]?.id ?? '');

  function label(result: MovieDiscoveryResult) {
    return result.year ? `${result.title} (${result.year})` : result.title;
  }

  /** Library status is only present for principals who may read every movie library. */
  function monitored(result: MovieDiscoveryResult) {
    return result.library?.some((slot) => slot.slotId === slotId && slot.monitored) ?? false;
  }

  function load(page = 1, which = list) {
    outcome = undefined;
    void discovery.load(which, page);
  }

  function submit(event: SubmitEvent) {
    event.preventDefault();
    load();
  }

  async function request(result: MovieDiscoveryResult) {
    outcome = undefined;
    const done = await book.createExternal({ provider: 'tmdb', id: result.tmdbId, mediaKind: 'movie' }, label(result), { searchOnFulfil, slotId });
    if (done) outcome = { ok: done.ok, message: `${label(result)}: ${done.message}` };
  }
</script>

<section class="panel lower-panel" aria-labelledby="movie-discovery-title">
  <header class="panel-head"><h2 id="movie-discovery-title">Find movies to request</h2></header>
  <form class="lookup" onsubmit={submit}>
    <label>Movie list
      <select bind:value={list}>
        <option value="trending">Trending this week</option>
        <option value="popular">Popular</option>
        <option value="upcoming">Upcoming</option>
      </select>
    </label>
    {#if slots.length}
      <label>Movie slot
        <select value={slotId} onchange={(event) => { chosenSlot = event.currentTarget.value; }}>
          {#each slots as slot (slot.id)}
            <option value={slot.id}>{slot.name}{slot.default ? ' (default)' : ''}{slot.autoApprove ? '' : ' · needs approval'}</option>
          {/each}
        </select>
      </label>
    {:else if book.movieSlots}
      <p class="detail">You cannot request movies in any slot.</p>
    {/if}
    <label><input type="checkbox" bind:checked={searchOnFulfil} /> Search when fulfilled</label>
    <div class="field-row">
      <button class="button primary" disabled={discovery.busy}>{discovery.busy ? 'Loading…' : 'Show movies'}</button>
    </div>
  </form>
  {#if discovery.error}<p class="empty" role="alert">{discovery.error}</p>{/if}
  <div aria-live="polite">
    {#if outcome}<p class="empty" role={outcome.ok ? 'status' : 'alert'}>{outcome.message}</p>{/if}
  </div>
  {#if discovery.list}
    {#if discovery.results.length}
      <ul class="records" aria-label="TMDb movies to request">
        {#each discovery.results as result (result.tmdbId)}
          <li class="record release">
            <div><strong>{label(result)}</strong><p class="detail">TMDb {result.tmdbId}{monitored(result) ? ' · in the library' : ''}</p></div>
            {#if book.access.create && slotId && !monitored(result)}
              <button type="button" class="button secondary" disabled={book.busy !== ''}
                aria-label={`Request ${label(result)}`} onclick={() => request(result)}>
                {book.busy === `create:tmdb:movie:${result.tmdbId}` ? 'Requesting…' : 'Request'}
              </button>
            {/if}
          </li>
        {/each}
      </ul>
      {#if discovery.totalPages > 1}
        <div class="empty field-row">
          <button type="button" class="button secondary" disabled={discovery.busy || discovery.page <= 1}
            onclick={() => load(discovery.page - 1, discovery.list)}>Previous page</button>
          <button type="button" class="button secondary" disabled={discovery.busy || discovery.page >= Math.min(discovery.totalPages, 500)}
            onclick={() => load(discovery.page + 1, discovery.list)}>Next page</button>
        </div>
      {/if}
    {:else}
      <p class="empty" role="status">TMDb has no movies in this list.</p>
    {/if}
  {/if}
</section>

<style>
  .lower-panel { margin-top: 20px; }
</style>
