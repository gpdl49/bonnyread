<script lang="ts">
  import RequestList from './RequestList.svelte';
  import TVSlotPicker from './TVSlotPicker.svelte';
  import type { RequestBook } from './requests.svelte';
  import { activeStatuses, quotaSummary, targetEntity, targetSeasons, type UserRequest } from './requests';

  /**
   * The series and seasons to request: a TV library entry, or a discovery
   * handoff target for a principal without library:read.
   */
  type RequestableSeries = {
    series: { id: string; title: string };
    seasons: readonly { id: string; number: number; title: string }[];
  };

  let { book, details, feedback = true, fixedSlot = false }: {
    book: RequestBook;
    details: RequestableSeries;
    /** The slot was chosen before this form opened (a discovery check), so it is only named here. */
    fixedSlot?: boolean;
    /** Show the book's error and notice here; off when the page shows them. */
    feedback?: boolean;
  } = $props();

  let scope = $state<'series' | 'seasons'>('series');
  let chosen = $state<string[]>([]);
  let includeSpecials = $state(false);
  let searchOnFulfil = $state(false);

  const seriesId = $derived(details.series.id);
  const seasons = $derived(details.seasons);
  const seasonIds = $derived(new Set(seasons.map(({ id }) => id)));

  /** The season IDs a scope covers in this series; `whole` also covers seasons added later. */
  type Coverage = { whole: boolean; ids: Set<string> };

  function wholeSeries(specials: boolean): Coverage {
    return { whole: true, ids: new Set(seasons.filter(({ number }) => number !== 0 || specials).map(({ id }) => id)) };
  }

  function coverage(request: UserRequest): Coverage | undefined {
    const entity = targetEntity(request);
    if (entity === seriesId) {
      const children = targetSeasons(request);
      return children.length ? { whole: false, ids: new Set(children) } : wholeSeries(request.includeSpecials);
    }
    if (entity && seasonIds.has(entity)) return { whole: false, ids: new Set([entity]) };
    return undefined;
  }

  const draft = $derived<Coverage>(scope === 'series' ? wholeSeries(includeSpecials) : { whole: false, ids: new Set(chosen) });
  const units = $derived(draft.ids.size);
  const mine = $derived(book.items.filter((request) => coverage(request)));
  const overlapping = $derived(mine.filter((request) => {
    const covered = coverage(request);
    if (!covered || !activeStatuses.has(request.status)) return false;
    return (covered.whole && draft.whole) || [...draft.ids].some((id) => covered.ids.has(id));
  }));
  const highlighted = $derived([...new Set([...overlapping.map(({ id }) => id), ...book.overlap])]);
  const overQuota = $derived(Boolean(book.quota && book.quota.remaining !== null && units > book.quota.remaining));

  function seasonLabel(id: string) {
    return seasons.find((season) => season.id === id)?.title ?? `Season ${id}`;
  }

  function describe(request: UserRequest) {
    const children = targetSeasons(request);
    if (targetEntity(request) === seriesId && !children.length) {
      return `Whole series${request.includeSpecials ? ' with specials' : ''}`;
    }
    const ids = children.length ? children : [targetEntity(request) ?? ''];
    return ids.map(seasonLabel).join(', ');
  }

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    if (!units) return;
    const created = await book.create({ seriesId, seasonIds: scope === 'seasons' ? chosen : [], includeSpecials, searchOnFulfil });
    if (created) {
      chosen = [];
      includeSpecials = false;
      searchOnFulfil = false;
    }
  }
</script>

<section class="panel lower-panel" aria-labelledby="tv-request-title">
  <header class="panel-head"><h2 id="tv-request-title">Request {details.series.title}</h2></header>
  {#if book.access.create}
    <form class="lookup" onsubmit={submit}>
      <TVSlotPicker {book} fixed={fixedSlot} />
      <fieldset>
        <legend>What to request</legend>
        <label><input type="radio" name="tv-request-scope" value="series" bind:group={scope} /> Whole series</label>
        <label><input type="radio" name="tv-request-scope" value="seasons" bind:group={scope} /> Selected seasons</label>
      </fieldset>
      {#if scope === 'series'}
        <label><input type="checkbox" bind:checked={includeSpecials} /> Include specials</label>
      {:else}
        <fieldset>
          <legend>Seasons</legend>
          {#each seasons as season (season.id)}
            <label><input type="checkbox" value={season.id} bind:group={chosen} /> {season.title}</label>
          {:else}
            <p class="empty">No seasons in this series.</p>
          {/each}
        </fieldset>
      {/if}
      <div>
        <label><input type="checkbox" bind:checked={searchOnFulfil} aria-describedby="tv-request-search-scope" /> Search when fulfilled</label>
        <p class="detail" id="tv-request-search-scope">
          When the request is fulfilled, search indexers once for each regular episode in scope that has already aired
          and is not yet complete in this slot. Specials and episodes that have not aired yet are not searched. Results are listed for
          review; nothing is downloaded automatically.
        </p>
      </div>
      {#if book.quota && book.quota.limit !== null}
        <p class="detail" role="status">
          {units} season{units === 1 ? '' : 's'} counted against your quota.
          {quotaSummary(book.quota)}.
        </p>
      {/if}
      {#if overQuota && book.quota}
        <p class="empty" role="alert">This request needs {units} seasons, but only {book.quota.remaining} are left in your quota.</p>
      {/if}
      {#if overlapping.length}
        <p class="empty" role="alert">You already have an active request covering some of these seasons.</p>
      {/if}
      <div class="field-row">
        <button class="button primary" disabled={book.busy !== '' || !units || !book.tvSlot}>
          {book.busy === 'create' ? 'Submitting…' : 'Submit request'}
        </button>
      </div>
    </form>
  {/if}
  {#if feedback}
    {#if book.error}<p class="empty" role="alert">{book.error}</p>{/if}
    {#if book.notice}<p class="empty" role="status">{book.notice}</p>{/if}
  {/if}
  {#if book.access.list}
    {#if mine.length}
      <RequestList {book} items={mine} label={`Your requests for ${details.series.title}`} describeTarget={describe} highlight={highlighted} />
    {:else if book.loaded}
      <p class="empty">You have not requested this series.</p>
    {/if}
  {/if}
</section>

<style>
  .lower-panel { margin-top: 20px; }
  fieldset { border: 0; margin: 0; padding: 0; display: flex; flex-wrap: wrap; gap: 8px 16px; }
  legend { font-weight: 600; margin-bottom: 6px; width: 100%; }
</style>
