<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import type { Schema } from '$lib/api';
  import ReportIssueForm from './ReportIssueForm.svelte';
  import { IssueBook } from './issues.svelte';
  import { discoverIssueSupport, issueAccess, type IssueSeason } from './issues';

  // The issue report form on a series or movie page. It stays hidden unless
  // the server advertises createIssue and the principal holds issue:create.
  let { principal, unauthenticated, titleId, titleName, seasons = [] }: {
    principal: Schema['Principal'] | undefined;
    unauthenticated: () => void;
    titleId: string;
    titleName: string;
    seasons?: IssueSeason[];
  } = $props();

  const book = new IssueBook(base, () => unauthenticated());

  onMount(() => {
    const signal = new AbortController();
    void (async () => {
      const support = await discoverIssueSupport(base, signal.signal);
      if (signal.signal.aborted) return;
      if (support.state === 'unauthenticated') return unauthenticated();
      book.access = issueAccess(support, principal);
    })();
    return () => {
      signal.abort();
      book.dispose();
    };
  });
</script>

{#if book.access.report}
  <ReportIssueForm {book} {titleId} {titleName} {seasons} />
{/if}
