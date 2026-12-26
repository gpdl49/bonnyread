<script lang="ts">
  import { tick } from 'svelte';
  import type { IssueBook } from './issues.svelte';
  import {
    issueMessageLimit,
    kindLabels,
    placeLabel,
    statusLabels,
    statusTones,
    userLabel
  } from './issues';

  let { book, onclose }: { book: IssueBook; onclose: () => void } = $props();

  let draft = $state('');
  let heading = $state<HTMLHeadingElement>();
  const issue = $derived(book.opened);
  const openedId = $derived(book.opened?.id);

  // Opening another issue starts a new comment and moves focus to its heading.
  $effect(() => {
    if (!openedId) return;
    draft = '';
    void tick().then(() => heading?.focus());
  });

  function time(value: string) {
    return new Date(value).toLocaleString();
  }

  async function addComment(event: SubmitEvent) {
    event.preventDefault();
    if (await book.comment(draft)) draft = '';
  }
</script>

{#if issue}
  <section class="panel lower-panel" aria-labelledby="issue-detail-title">
    <header class="panel-head">
      <h2 id="issue-detail-title" tabindex="-1" bind:this={heading}>Issue {issue.id} · {issue.titleName}</h2>
      <div class="actions">
        {#if issue.status === 'open' && book.access.resolve}
          <button type="button" class="button primary" disabled={book.busy !== ''} onclick={() => book.setStatus(true)}>Resolve</button>
        {:else if issue.status === 'resolved' && book.access.reopen}
          <button type="button" class="button primary" disabled={book.busy !== ''} onclick={() => book.setStatus(false)}>Reopen</button>
        {/if}
        <button type="button" class="button secondary" onclick={onclose}>Close</button>
      </div>
    </header>
    {#if book.detailError}<p class="empty" role="alert">{book.detailError}</p>{/if}
    <p class="empty" role="status">{book.busy === 'open' ? 'Loading the issue…' : book.busy === 'status' ? 'Updating the issue…' :
      book.busy === 'comment' ? 'Adding comment…' : book.detailNotice}</p>
    <div class="record">
      <div class="record-top">
        <span class="pill">{kindLabels[issue.kind]}</span>
        <span class="pill" data-tone={statusTones[issue.status]}>{statusLabels[issue.status]}</span>
      </div>
      <p class="message">{issue.message}</p>
      <p class="detail">
        {placeLabel(issue) ? `${placeLabel(issue)} · ` : ''}Reported by {userLabel(issue.reportedBy, issue.reporterName)}
        · <time datetime={issue.createdAt}>{time(issue.createdAt)}</time>
        {#if issue.resolvedAt}{' · '}Resolved <time datetime={issue.resolvedAt}>{time(issue.resolvedAt)}</time>{/if}
      </p>
    </div>
    {#if book.comments}
      {#if book.comments.length}
        <ul class="records" aria-label="Comments">
          {#each book.comments as comment (comment.id)}
            <li class="record">
              <p class="detail">{userLabel(comment.authorId, comment.authorName)}
                · <time datetime={comment.createdAt}>{time(comment.createdAt)}</time></p>
              <p class="message">{comment.message}</p>
            </li>
          {/each}
        </ul>
      {:else}
        <p class="empty">No comments yet.</p>
      {/if}
      {#if book.access.comment}
        <form class="lookup comment-form" onsubmit={addComment}>
          <label for="issue-comment">Add a comment</label>
          <textarea id="issue-comment" rows="3" required maxlength={issueMessageLimit} bind:value={draft}></textarea>
          <div>
            <button class="button secondary" disabled={book.busy !== '' || !draft.trim()}>Add comment</button>
          </div>
        </form>
      {/if}
    {/if}
  </section>
{/if}

<style>
  /* A live region stays in the page while it has nothing to say. */
  [role="status"].empty:empty { padding: 0; border: 0; }
  .lower-panel { margin-top: 20px; }
  .actions { display: flex; flex-wrap: wrap; gap: 8px; }
  .message { white-space: pre-wrap; }
  .comment-form { display: grid; gap: 8px; }
  textarea { width: 100%; font: inherit; }
</style>
