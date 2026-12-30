<script lang="ts">
  import type { RequestBook } from './requests.svelte';
  import { quotaSummary } from './requests';
  import TVSlotPicker from './TVSlotPicker.svelte';

  // A series outside the TV library, requested by its TMDb id. Its seasons are
  // not known here, so only the whole series can be asked for.
  let { book, tmdbId, title }: { book: RequestBook; tmdbId: string; title: string } = $props();

  let includeSpecials = $state(false);
  let searchOnFulfil = $state(false);
  let outcome = $state<{ ok: boolean; message: string }>();

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    outcome = undefined;
    outcome = await book.createExternal({ provider: 'tmdb', id: tmdbId, mediaKind: 'tv' }, title, { includeSpecials, searchOnFulfil });
  }
</script>

<section class="panel lower-panel" aria-labelledby="tv-provider-request-title">
  <header class="panel-head"><h2 id="tv-provider-request-title">Request {title}</h2></header>
  <form class="lookup" onsubmit={submit}>
    <p class="detail">The whole series is requested.</p>
    <TVSlotPicker {book} fixed />
    <label><input type="checkbox" bind:checked={includeSpecials} /> Include specials</label>
    <div>
      <label><input type="checkbox" bind:checked={searchOnFulfil} aria-describedby="tv-provider-search-scope" /> Search when fulfilled</label>
      <p class="detail" id="tv-provider-search-scope">
        When the request is approved and fulfilled, the app searches for aired regular episodes that are still missing.
        If a release meets the quality profile, the app downloads it automatically.
      </p>
    </div>
    {#if book.quota && book.quota.limit !== null}<p class="detail">{quotaSummary(book.quota)}.</p>{/if}
    <div class="field-row">
      <button class="button primary" disabled={book.busy !== '' || !book.tvSlot}>
        {book.busy === `create:tmdb:tv:${tmdbId}` ? 'Submitting…' : 'Submit request'}
      </button>
    </div>
  </form>
  <div aria-live="polite">
    {#if outcome}<p class="empty" role={outcome.ok ? 'status' : 'alert'}>{outcome.message}</p>{/if}
  </div>
</section>

<style>
  .lower-panel { margin-top: 20px; }
</style>
