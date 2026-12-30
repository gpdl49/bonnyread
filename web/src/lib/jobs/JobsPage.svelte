<script lang="ts">
  import { base } from '$app/paths';
  import { onMount, tick } from 'svelte';
  import { createAPI, describe, read, type Schema } from '$lib/api';
  import { connectivity } from '$lib/connectivity.svelte';

  let { revision }: { revision: number } = $props();
  type Job = Schema['Job'];
  type State = NonNullable<Job['queueState']>;
  const api = createAPI(base);
  const states: Record<State, string> = {
    queued: 'Queued', scheduled: 'Scheduled', retrying: 'Retrying', running: 'Running',
    succeeded: 'Succeeded', failed: 'Failed', cancelled: 'Cancelled'
  };
  const labels: Record<string, string> = {
    search: 'Search for movie releases', tv_search: 'Search for episode releases',
    tv_season_search: 'Search for season releases', submit: 'Grab movie release',
    tv_submit: 'Grab episode release', tv_pack_submission: 'Grab season pack',
    observe: 'Check movie download', tv_observe: 'Check episode download',
    import: 'Import movie', tv_import: 'Import episode', tv_pack_import: 'Import season pack',
    reindex: 'Reindex library', request_fulfil: 'Fulfil request', 'housekeeping.run': 'Housekeeping',
    'housekeeping.task': 'Housekeeping task', library_scan: 'Scan library',
    'health.run': 'Run health check', indexer_rss: 'Check indexer RSS', backup_archive: 'Backup archive'
  };
  const words = (value: string) => value.replace(/[_.:]+/g, ' ');
  const label = (type: string) => labels[type] ?? words(type).replace(/^./, (initial) => initial.toUpperCase());
  const time = (value?: string | null) => value ? new Date(value).toLocaleString() : '—';

  let selectedState = $state<State | ''>('');
  let type = $state('');
  let targetId = $state('');
  let createdBy = $state('');
  let filter = $state<{ state?: State; type?: string; targetId?: string; createdBy?: string }>({});
  let items = $state<Job[]>([]);
  let next = $state<string | null>(null);
  let cursors = $state<(string | undefined)[]>([undefined]);
  let loading = $state(true);
  let refreshing = $state(false);
  let error = $state('');
  let notice = $state('');
  let mutationError = $state('');
  let selection = $state<{ job: Job; key: string; trigger: HTMLButtonElement }>();
  let keep = $state<HTMLButtonElement>();
  let busy = $state(false);
  let controller: AbortController | undefined;

  async function load(cursor = cursors.at(-1), showLoading = false) {
    controller?.abort();
    const current = new AbortController();
    controller = current;
    loading = showLoading;
    refreshing = true;
    try {
      const page = await read(api.GET('/api/v1/jobs', {
        signal: current.signal, params: { query: { ...filter, cursor, limit: 25 } }
      }));
      if (current.signal.aborted) return;
      items = page.items;
      next = page.nextCursor;
      error = '';
    } catch (cause) {
      if (!current.signal.aborted) error = describe(cause);
    } finally {
      if (!current.signal.aborted) {
        loading = false;
        refreshing = false;
      }
    }
  }

  function applyFilters() {
    filter = { state: selectedState || undefined, type: type.trim() || undefined,
      targetId: targetId.trim() || undefined, createdBy: createdBy.trim() || undefined };
    cursors = [undefined];
    void load(undefined, true);
  }

  function move(cursor?: string) {
    cursors = cursor ? [...cursors, cursor] : cursors.slice(0, -1);
    void load(cursors.at(-1), true);
  }

  async function ask(job: Job, event: MouseEvent) {
    selection = { job, key: crypto.randomUUID(), trigger: event.currentTarget as HTMLButtonElement };
    mutationError = '';
    notice = '';
    await tick();
    keep?.focus();
  }

  async function dismiss() {
    const trigger = selection?.trigger;
    selection = undefined;
    await tick();
    trigger?.focus();
  }

  async function cancel() {
    const chosen = selection;
    if (!chosen || busy) return;
    busy = true;
    mutationError = '';
    try {
      const job = await read(api.POST('/api/v1/jobs/{jobId}/cancel', {
        params: { path: { jobId: chosen.job.id }, header: { 'Idempotency-Key': chosen.key } }
      }));
      items = items.map((item) => item.id === job.id ? job : item);
      notice = job.cancellationRequested ? 'Cancellation requested.' : 'Job cancelled.';
      await dismiss();
      await load();
    } catch (cause) {
      mutationError = describe(cause);
      await load();
    } finally {
      busy = false;
    }
  }

  onMount(() => {
    // River can change attempt state without a domain event. Refresh that
    // state alongside the immediate updates from the dashboard's shared SSE.
    const timer = window.setInterval(() => {
      if (!document.hidden && !connectivity.offline && !refreshing) void load();
    }, 5000);
    return () => {
      window.clearInterval(timer);
      controller?.abort();
    };
  });

  $effect(() => {
    // Read revision here, outside the async fetch, to subscribe to SSE.
    if (revision >= 0) void tick().then(() => load(cursors.at(-1), !items.length));
  });
</script>

<section class="panel" aria-labelledby="jobs-list-heading">
  <header class="panel-head"><h2 id="jobs-list-heading">Job history</h2></header>
  <form class="job-filters" onsubmit={(event) => { event.preventDefault(); applyFilters(); }}>
    <div class="job-filter">
      <label for="jobs-state">State</label>
      <select id="jobs-state" bind:value={selectedState}>
        <option value="">All states</option>
        {#each Object.entries(states) as [value, name] (value)}
          <option {value}>{name}</option>
        {/each}
      </select>
    </div>
    <label>Job type <input bind:value={type} list="job-types" /></label>
    <datalist id="job-types">
      {#each Object.keys(labels) as jobType (jobType)}<option value={jobType}>{label(jobType)}</option>{/each}
    </datalist>
    <label>Target ID <input bind:value={targetId} /></label>
    <label>Started by <input bind:value={createdBy} /></label>
    <button class="button secondary">Apply filters</button>
  </form>

  {#if notice}<p role="status">{notice}</p>{/if}
  {#if error}
    <div class="banner error" role="alert">
      <p>{error}</p>
      <button class="button secondary" onclick={() => load(cursors.at(-1), true)}>Retry</button>
    </div>
  {:else if loading}
    <p role="status">Loading jobs…</p>
  {:else if !items.length}
    <p class="subtle">No jobs match these filters.</p>
  {/if}

  <ul class="records" aria-busy={loading}>
    {#each items as job (job.id)}
      <li class="record">
        <div class="job-heading">
          <strong>{label(job.type)}</strong>
          <span class="pill" data-tone={job.state === 'succeeded' ? 'good' : job.state === 'failed' ? 'warn' : 'neutral'}>
            {job.cancellationRequested ? 'Cancellation requested' : states[job.queueState ?? job.state]}
          </span>
        </div>
        <dl class="facts">
          <dt>Job ID</dt><dd>{job.id}</dd>
          <dt>Target</dt><dd>{job.target.id ? `${words(job.target.type)} · ${job.target.id}` : '—'}</dd>
          <dt>Started by</dt><dd>{job.createdBy || 'Unrecorded'}</dd>
          <dt>Created</dt><dd>{time(job.createdAt)}</dd>
          {#if job.queueState === 'scheduled' || job.queueState === 'retrying'}
            <dt>Next attempt</dt><dd>{time(job.scheduledAt)}</dd>
          {/if}
          <dt>Last started</dt><dd>{time(job.startedAt)}</dd>
          <dt>Finished</dt><dd>{time(job.finishedAt)}</dd>
          <dt>Attempts</dt><dd>{job.attempt ?? '—'} / {job.maxAttempts ?? '—'}</dd>
          {#if job.lastError}<dt>Last error</dt><dd>{job.lastError}</dd>{/if}
        </dl>
        {#if selection?.job.id === job.id}
          <div role="group" aria-label="Confirm job cancellation">
            <p>{selection.job.cancelEffect}</p>
            {#if mutationError}<p role="alert" class="error">{mutationError}</p>{/if}
            <button class="button secondary" disabled={busy} bind:this={keep} onclick={dismiss}>Keep job</button>
            <button class="button" disabled={busy || connectivity.offline} onclick={cancel}>
              {busy ? 'Cancelling…' : 'Confirm cancellation'}
            </button>
          </div>
        {:else if job.canCancel}
          <button class="button secondary" disabled={busy || connectivity.offline} onclick={(event) => ask(job, event)}>
            Cancel job<span class="visually-hidden"> {job.id}</span>
          </button>
        {:else if job.cancelReason && !job.finishedAt && !job.cancellationRequested}
          <p class="subtle">{job.cancelReason}</p>
        {/if}
      </li>
    {/each}
  </ul>
  {#if cursors.length > 1 || next}
    <nav aria-label="Job pages" class="job-heading">
      <button class="button secondary" disabled={refreshing || cursors.length <= 1} onclick={() => move()}>Previous page</button>
      <button class="button secondary" disabled={refreshing || !next} onclick={() => next && move(next)}>Next page</button>
    </nav>
  {/if}
</section>

<style>
  .job-filters, .job-heading { display: flex; flex-wrap: wrap; gap: .75rem; align-items: end; }
  .job-filters > label, .job-filter { flex: 1 1 10rem; min-width: 0; }
  .job-filters input, .job-filters select { display: block; width: 100%; }
  .job-heading { align-items: center; justify-content: space-between; }
  .record { overflow-wrap: anywhere; }
</style>
