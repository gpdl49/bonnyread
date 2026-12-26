<script lang="ts">
  import type { IssueBook } from './issues.svelte';
  import { issueMessageLimit, kindLabels, type IssueKind } from './issues';

  let { book }: { book: IssueBook } = $props();

  let titleId = $state('');
  let seasonId = $state('');
  let itemId = $state('');
  let kind = $state<IssueKind>('video');
  let message = $state('');

  const catalogId = '[1-9][0-9]*';

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    const sent = await book.report({
      titleId: titleId.trim(),
      entityId: seasonId.trim() || undefined,
      itemId: itemId.trim() || undefined,
      kind,
      message
    });
    if (sent) message = '';
  }
</script>

<section class="panel lower-panel" aria-labelledby="report-issue-title">
  <header class="panel-head">
    <h2 id="report-issue-title">Report a problem</h2>
  </header>
  {#if book.reportError}<p class="empty" role="alert">{book.reportError}</p>{/if}
  <p class="empty" role="status">{book.reporting ? 'Sending report…' : book.reportNotice}</p>
  <form class="lookup issue-form" onsubmit={submit}>
    <div>
      <label for="issue-title-id">Title ID</label>
      <input id="issue-title-id" inputmode="numeric" required pattern={catalogId} bind:value={titleId}
        aria-describedby="issue-title-id-hint" />
      <small id="issue-title-id-hint" class="detail">The library catalog ID of the series or movie.</small>
    </div>
    <div>
      <label for="issue-season-id">Season ID (optional)</label>
      <input id="issue-season-id" inputmode="numeric" pattern={catalogId} bind:value={seasonId} />
    </div>
    <div>
      <label for="issue-item-id">Episode or movie ID (optional)</label>
      <input id="issue-item-id" inputmode="numeric" pattern={catalogId} bind:value={itemId} />
    </div>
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
      <button class="button primary" disabled={book.reporting || !titleId.trim() || !message.trim()}>Report problem</button>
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
