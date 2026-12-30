<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, type Schema } from '$lib/api';
  import { canAccessTV } from '$lib/security/permissions';
  import ApprovalQueuePanel from './ApprovalQueuePanel.svelte';
  import { ApprovalQueue } from './approvals.svelte';
  import MovieDiscoveryPanel from './MovieDiscoveryPanel.svelte';
  import RequestList from './RequestList.svelte';
  import RequestPolicyPanel from './RequestPolicyPanel.svelte';
  import { RequestPolicy } from './policy.svelte';
  import TVDiscoveryPanel from './TVDiscoveryPanel.svelte';
  import { MovieDiscovery, TVDiscovery } from './discovery.svelte';
  import { RequestBook } from './requests.svelte';
  import { discoverRequestSupport, mayRequest, quotaSummary, requestAccess, targetEntity, targetSeasons, type UserRequest } from './requests';

  let { principal, unauthenticated, loadPrincipal }: {
    principal: Schema['Principal'] | undefined;
    unauthenticated: () => void;
    loadPrincipal: () => Promise<unknown>;
  } = $props();

  const book = new RequestBook(base, () => principal?.user.id, () => unauthenticated());
  const discovery = new TVDiscovery(base, () => unauthenticated());
  const movies = new MovieDiscovery(base, () => unauthenticated());
  // A decision can change the approver's own list and quota as well.
  const queue = new ApprovalQueue(base, () => unauthenticated(), () => void book.refreshAll());
  const policy = new RequestPolicy(base, () => unauthenticated(), () => void book.loadQuota());
  const api = createAPI(base);
  let checked = $state(false);
  let loadError = $state('');
  let titles = $state<Record<string, string>>({});

  onMount(() => {
    const signal = new AbortController();
    void (async () => {
      try {
        await loadPrincipal();
        const support = mayRequest(principal) ? await discoverRequestSupport(base, signal.signal) : undefined;
        if (signal.signal.aborted) return;
        if (support?.state === 'unauthenticated') return unauthenticated();
        book.access = requestAccess(support, principal);
        discovery.enabled = book.access.discover;
        queue.access = book.access;
        policy.support = support;
        policy.principal = principal;
        checked = true;
        await Promise.all([book.refreshAll(), book.loadSlots('movie'), queue.list(), policy.load()]);
      } catch (cause) {
        if (!signal.signal.aborted) loadError = describe(cause);
        checked = true;
      }
    })();
    return () => {
      signal.abort();
      book.dispose();
      discovery.dispose();
      movies.dispose();
      queue.dispose();
      policy.dispose();
    };
  });

  // A requestable discovery target names its series for principals without library:read.
  $effect(() => {
    const target = discovery.target?.target;
    if (target && !titles[target.entityId]) titles[target.entityId] = target.title;
  });

  // Series titles are only readable with TV library access; otherwise the catalog ID is shown.
  $effect(() => {
    if (!canAccessTV(principal, 'library:read')) return;
    for (const request of [...book.items, ...queue.items]) {
      const id = targetEntity(request);
      if (id && !(id in titles)) void loadTitle(id);
    }
  });

  async function loadTitle(id: string) {
    titles[id] = '';
    const { data } = await api.GET('/api/v1/tv/series/{seriesId}', { params: { path: { seriesId: id } } });
    if (data) titles[id] = data.series.title;
  }

  function describeTarget(request: UserRequest) {
    if (request.mediaKind === 'movie') {
      const item = 'itemId' in request.target ? request.target.itemId : '';
      return book.names[item] || `Movie catalog item ${item}`;
    }
    const id = targetEntity(request) ?? '';
    const name = titles[id] || book.names[id] || `TV catalog entry ${id}`;
    const seasons = targetSeasons(request);
    if (seasons.length) return `${name} · ${seasons.length} season${seasons.length === 1 ? '' : 's'}`;
    return `${name}${request.includeSpecials ? ' · with specials' : ''}`;
  }
</script>

{#if !checked}
  <p class="banner" role="status">Loading requests…</p>
{:else if loadError}
  <p class="banner error" role="alert">{loadError}</p>
{:else if !book.access.list && !book.access.quota && !book.access.discover && !book.access.discoverMovies && !queue.enabled && !policy.enabled}
  <p class="banner" role="status">Requests are not available on this server.</p>
{:else}
  <section class="panel" aria-labelledby="my-requests-title">
    <header class="panel-head">
      <h2 id="my-requests-title">My requests</h2>
      <button type="button" class="button secondary" disabled={book.busy !== ''} onclick={() => book.refreshAll()}>Reload requests</button>
    </header>
    {#if book.quota && book.quota.limit !== null}
      <p class="empty">TV quota: {quotaSummary(book.quota)}{#if book.quota.resetsAt}; the oldest counted request leaves the window
        <time datetime={book.quota.resetsAt}>{new Date(book.quota.resetsAt).toLocaleString()}</time>{/if}.</p>
    {:else if book.quotaLoaded && !book.quota}
      <p class="empty">You cannot request TV series.</p>
    {/if}
    {#if book.movieQuota && book.movieQuota.limit !== null && book.access.discoverMovies}
      <p class="empty">Movie quota: {quotaSummary(book.movieQuota, 'movie')}.</p>
    {/if}
    <!-- An open request form shows the same feedback next to its controls. -->
    {#if discovery.target?.status !== 'requestable'}
      {#if book.error}<p class="empty" role="alert">{book.error}</p>{/if}
      {#if book.notice}<p class="empty" role="status">{book.notice}</p>{/if}
    {/if}
    {#if book.access.list}
      {#if book.items.length}
        <RequestList {book} items={book.items} label="Your requests" {describeTarget} />
        {#if book.nextCursor}
          <div class="empty">
            <button type="button" class="button secondary" disabled={book.busy !== ''}
              onclick={() => book.nextCursor && book.list(book.nextCursor)}>Load more requests</button>
          </div>
        {/if}
      {:else if book.loaded}
        <p class="empty">You have no requests.</p>
      {:else if book.busy === 'list'}
        <p class="empty" role="status">Loading your requests…</p>
      {/if}
    {/if}
    {#if book.access.create && canAccessTV(principal, 'library:read')}
      <p class="empty">You can also request a series from the <a href="#tv">TV library</a>.</p>
    {/if}
  </section>
  {#if queue.enabled}
    <ApprovalQueuePanel {queue} {describeTarget} />
  {/if}
  {#if book.access.discover}
    <TVDiscoveryPanel {discovery} {book} />
  {/if}
  {#if book.access.discoverMovies}
    <MovieDiscoveryPanel discovery={movies} {book} />
  {/if}
  {#if policy.enabled}
    <RequestPolicyPanel {policy} />
  {/if}
{/if}
