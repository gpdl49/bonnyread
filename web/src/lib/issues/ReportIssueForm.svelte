<script lang="ts">
  import type { IssueBook } from './issues.svelte';
  import { issueMessageLimit, kindLabels, type IssueKind, type IssueSeason } from './issues';

  let { book, titleId, titleName, seasons = [] }: {
    book: IssueBook;
    titleId: string;
    titleName: string;
    /** The seasons and episodes of a series, to narrow the report; empty for a movie. */
    seasons?: IssueSeason[];
  } = $props();

  let seasonId = $state('');
  let itemId = $state('');
  let kind = $state<IssueKind>('video');
  let message = $state('');

  const episodes = $derived(seasons.find(({ id }) => id === seasonId)?.episodes ?? []);

  function chooseSeason() {
    itemId = '';
  }

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    const sent = await book.report({
      titleId,
      entityId: seasonId || undefined,
      itemId: itemId || undefined,
      kind,
      message
    });
    if (sent) message = '';
  }
</script>

<section class="panel lower-panel" aria-labelledby="report-issue-title">
  <header class="panel-head">
    <h2 id="report-issue-title">Report a problem with {titleName}</h2>
  </header>
  {#if book.reportError}<p class="empty" role="alert">{book.reportError}</p>{/if}
  <p class="empty" role="status">{book.reporting ? 'Sending report…' : book.reportNotice}</p>
  <form class="lookup issue-form" onsubmit={submit}>
    {#if seasons.length}
      <div>
        <label for="issue-season">Season</label>
        <select id="issue-season" bind:value={seasonId} onchange={chooseSeason}>
          <option value="">Whole series</option>
          {#each seasons as season (season.id)}<option value={season.id}>{season.label}</option>{/each}
        </select>
      </div>
      {#if episodes.length}
        <div>
          <label for="issue-episode">Episode</label>
          <select id="issue-episode" bind:value={itemId}>
            <option value="">Whole season</option>
            {#each episodes as episode (episode.id)}<option value={episode.id}>{episode.label}</option>{/each}
          </select>
        </div>
      {/if}
    {/if}
    <div>
      <label for="issue-kind">Kind of problem</label>
      <select id="issue-kind" bind:value={kind}>
        {#each Object.entries(kindLabels) as [value, label] (value)}<option {value}>{label}</option>{/each}
      </select>
    </div>
    <div>
      <label for="issue-message">What is wrong?</label>
      <textarea id="issue-message" rows="3" required maxlength={issueMessageLimit} bind:value={message}></textarea>
    </div>
    <div>
      <button class="button primary" disabled={book.reporting || !message.trim()}>Report problem</button>
    </div>
  </form>
</section>

<style>
  /* A live region stays in the page while it has nothing to say. */
  [role="status"].empty:empty { padding: 0; border: 0; }
  .lower-panel { margin-top: 20px; }
  .issue-form { display: grid; gap: 12px; }
  select, textarea { width: 100%; font: inherit; }
  select { min-height: 39px; }
</style>
