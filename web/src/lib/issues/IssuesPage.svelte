<script lang="ts">
  import { base } from '$app/paths';
  import { onMount, tick } from 'svelte';
  import { describe, type Schema } from '$lib/api';
  import IssueDetail from './IssueDetail.svelte';
  import { IssueBook } from './issues.svelte';
  import {
    discoverIssueSupport,
    issueAccess,
    kindLabels,
    placeLabel,
    statusLabels,
    statusTones,
    userLabel,
    type Issue
  } from './issues';

  let { principal, unauthenticated, loadPrincipal }: {
    principal: Schema['Principal'] | undefined;
    unauthenticated: () => void;
    loadPrincipal: () => Promise<unknown>;
  } = $props();

  const book = new IssueBook(base, () => unauthenticated());
  let checked = $state(false);
  let loadError = $state('');
  /** The row button that opened the detail, to return focus to on close. */
  let opener: HTMLElement | undefined;

  onMount(() => {
    const signal = new AbortController();
    void (async () => {
      try {
        await loadPrincipal();
        const support = await discoverIssueSupport(base, signal.signal);
        if (signal.signal.aborted) return;
        if (support.state === 'unauthenticated') return unauthenticated();
        book.access = issueAccess(support, principal);
        checked = true;
        await book.list();
      } catch (cause) {
        if (!signal.signal.aborted) loadError = describe(cause);
        checked = true;
      }
    })();
    return () => {
      signal.abort();
      book.dispose();
    };
  });

  function open(event: MouseEvent & { currentTarget: HTMLElement }, issue: Issue) {
    opener = event.currentTarget;
    void book.open(issue);
  }

  async function close() {
    book.close();
    await tick();
    if (opener?.isConnected) opener.focus();
    else document.getElementById('issue-status')?.focus();
  }
</script>

{#if !checked}
  <p class="banner" role="status">Loading issues…</p>
{:else if loadError}
  <p class="banner error" role="alert">{loadError}</p>
{:else if !book.access.list && !book.access.report}
  <p class="banner" role="status">Issues are not available on this server.</p>
{:else}
  {#if book.access.list}
    <section class="panel" aria-labelledby="issue-list-title">
      <header class="panel-head">
        <h2 id="issue-list-title">Reported problems</h2>
        <div class="controls">
          <label for="issue-status">Status</label>
          <select id="issue-status" bind:value={book.filter} onchange={() => book.list()}>
            <option value="open">Open</option>
            <option value="resolved">Resolved</option>
            <option value="all">All</option>
          </select>
          <button type="button" class="button secondary" disabled={book.listing} onclick={() => book.list()}>Reload issues</button>
        </div>
      </header>
      {#if book.listError}<p class="empty" role="alert">{book.listError}</p>{/if}
      <p class="empty" role="status">{book.listing ? 'Loading issues…' :
        book.loaded ? (book.items.length ? `${book.items.length} issue${book.items.length === 1 ? '' : 's'} shown.` : 'No issues to show.') : ''}</p>
      {#if book.items.length}
        <ul class="records" aria-label="Issues">
          {#each book.items as issue (issue.id)}
            <li class="record release">
              <div>
                <div class="record-top">
                  <strong>{issue.titleName}</strong>
                  <span class="pill">{kindLabels[issue.kind]}</span>
                  <span class="pill" data-tone={statusTones[issue.status]}>{statusLabels[issue.status]}</span>
                </div>
                <p class="detail">
                  {placeLabel(issue) ? `${placeLabel(issue)} · ` : ''}Reported by {userLabel(issue.reportedBy, issue.reporterName)}
                  · {issue.commentCount} comment{issue.commentCount === 1 ? '' : 's'}
                  · <time datetime={issue.createdAt}>{new Date(issue.createdAt).toLocaleDateString()}</time>
                </p>
              </div>
              {#if book.access.read}
                <button type="button" class="button secondary" aria-label={`View issue ${issue.id} for ${issue.titleName}`}
                  aria-pressed={book.opened?.id === issue.id} onclick={(event) => open(event, issue)}>View</button>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
      {#if book.nextCursor}
        <div class="empty">
          <button type="button" class="button secondary" disabled={book.listing}
            onclick={() => book.nextCursor && book.list(book.nextCursor)}>Load more issues</button>
        </div>
      {/if}
    </section>
  {/if}
  <IssueDetail {book} onclose={close} />
  {#if book.access.report}
    <p class="empty">To report a problem, open the series or movie and use its report form.</p>
  {/if}
{/if}

<style>
  /* A live region stays in the page while it has nothing to say. */
  [role="status"].empty:empty { padding: 0; border: 0; }
  .controls { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
  .controls label { margin: 0; }
  select { min-height: 39px; font: inherit; }
</style>
