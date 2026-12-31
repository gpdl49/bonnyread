<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { APIError, createAPI, read, type Schema } from '$lib/api';
  import { acquisitionError, tvCommand } from './tv-acquisition';
  import {
    episodeList, orderCandidates, outcomeLabels, seasonCoverage, tvSeasonSearchPath, tvSeasonSearchTTL, verdictLabels
  } from './tv-season-search';

  let { seriesId, season, label, unauthenticated }: {
    seriesId: string;
    season: Schema['TVSeason'];
    label: string;
    unauthenticated: () => void;
  } = $props();

  // Poll for two minutes; after that the user checks manually until results expire.
  const pollWindow = 120_000;
  const api = createAPI(base);
  const requests = new AbortController();
  const retryKeys = new Map<string, string>();
  let heading: HTMLHeadingElement;
  let job = $state<Schema['TVSeasonSearchJob']>();
  let expiresAt = $state(0);
  let pollUntil = $state(0);
  let expired = $state(false);
  let busy = $state(false);
  let checking = $state(false);
  let error = $state('');
  // Grabbed candidates by ID: the reservation phase the grab returned.
  let grabbed = $state<Record<string, string>>({});
  let grabbing = $state('');
  let grabNotice = $state('');
  const pending = $derived(job?.state === 'queued' || job?.state === 'running');
  const coverage = $derived(job?.result && seasonCoverage(job.result, season));

  onMount(() => {
    heading.focus();
    void start();
    const timer = window.setInterval(() => {
      if (job && expiresAt && Date.now() >= expiresAt) return expire();
      if (pollUntil && Date.now() >= pollUntil) pollUntil = 0;
      if (pollUntil && pending && !error) void check();
    }, 2000);
    return () => {
      requests.abort();
      window.clearInterval(timer);
    };
  });

  function expire() {
    job = undefined;
    expiresAt = 0;
    pollUntil = 0;
    expired = true;
  }

  async function start() {
    if (busy || checking) return;
    busy = true;
    job = undefined;
    expired = false;
    error = '';
    // A new search is a new offer: grabs from the previous job do not carry over.
    grabbed = {};
    grabNotice = '';
    try {
      const accepted = await tvCommand(retryKeys, 'season-search', (key) => read(api.POST(tvSeasonSearchPath, {
        params: { path: { seriesId, seasonId: season.id }, header: { 'Idempotency-Key': key } }, signal: requests.signal
      })));
      if (requests.signal.aborted) return;
      job = accepted;
      expiresAt = Date.now() + tvSeasonSearchTTL;
      pollUntil = Date.now() + pollWindow;
      // A replayed request can report a finished job; its result comes from the poll URL.
      if (pending || (accepted.state === 'succeeded' && !accepted.result)) await check();
    } catch (cause) {
      if (requests.signal.aborted) return;
      if (cause instanceof APIError && cause.status === 409) {
        error = 'This season is not eligible for a season search. It needs standard, verified numbering and at least one monitored, aired episode in the TV library.';
      } else {
        error = acquisitionError(cause, unauthenticated, 'Could not start a season search. Try again.');
      }
    } finally {
      busy = false;
    }
  }

  async function grab(candidate: Schema['TVSeasonCandidate']) {
    if (!job || grabbing || grabbed[candidate.id]) return;
    const jobId = job.id;
    grabbing = candidate.id;
    grabNotice = '';
    error = '';
    try {
      const reservation = await tvCommand(retryKeys, `pack-grab:${jobId}:${candidate.id}`, (key) => read(api.POST(
        '/api/v1/tv/season-searches/{jobId}/candidates/{candidateId}/grab', {
          params: { path: { jobId, candidateId: candidate.id }, header: { 'Idempotency-Key': key } }, signal: requests.signal
        })));
      if (requests.signal.aborted) return;
      grabbed = { ...grabbed, [candidate.id]: reservation.id };
      grabNotice = reservation.torrent
        ? `Torrent pack queued for ${episodeList(reservation.targetEpisodes ?? candidate.gain)}. Follow it under TV pack reservations.`
        : 'Season pack grabbed. Its download is queued; follow it under TV pack reservations.';
    } catch (cause) {
      if (requests.signal.aborted) return;
      if (cause instanceof APIError && cause.problem?.code === 'search_expired') return expire();
      if (cause instanceof APIError && cause.status === 409) {
        error = 'This season pack can no longer be grabbed: the offer changed or another download holds one of its episodes. Search the season again.';
      } else {
        error = acquisitionError(cause, unauthenticated, 'Could not grab the season pack. Try again.');
      }
    } finally {
      grabbing = '';
    }
  }

  /** Only a recommended, accepted pack keeps a grabbable offer on the server. */
  function grabbable(candidate: Schema['TVSeasonCandidate']) {
    return candidate.selected && candidate.verdict === 'accept' && (candidate.fullSeason || candidate.episodes.length > 1);
  }

  async function check() {
    if (checking || !job) return;
    checking = true;
    error = '';
    try {
      const next = await read(api.GET('/api/v1/tv/season-searches/{jobId}', {
        params: { path: { jobId: job.id } }, signal: requests.signal
      }));
      if (!requests.signal.aborted && job?.id === next.id) job = next;
    } catch (cause) {
      if (requests.signal.aborted) return;
      if (cause instanceof APIError && cause.problem?.code === 'search_expired') return expire();
      if (cause instanceof APIError && [403, 404].includes(cause.status)) {
        job = undefined;
        pollUntil = 0;
      }
      error = acquisitionError(cause, unauthenticated, 'Could not check the season search. Try again.');
    } finally {
      checking = false;
    }
  }
</script>

<section aria-labelledby="tv-season-search-title" class="season-search">
  <header class="panel-head">
    <h3 id="tv-season-search-title" tabindex="-1" bind:this={heading}>Season recommendations for {label}</h3>
    <button type="button" class="button secondary" disabled={busy || checking} onclick={start}>Search season again</button>
  </header>
  <p class="detail">Season recommendations start no download until you grab a recommended pack.</p>
  {#if error}<p class="empty" role="alert">{error}</p>{/if}
  {#if grabNotice}<p class="empty" role="status">{grabNotice}</p>{/if}
  {#if expired}
    <p class="empty" role="alert">Season recommendations expired after 60 minutes. Search the season again.</p>
  {:else if busy}
    <p class="empty" role="status">Queueing season search…</p>
  {:else if job}
    <p class="detail">
      Results available until <time datetime={new Date(expiresAt).toISOString()}>{new Date(expiresAt).toLocaleTimeString()}</time>.
    </p>
    {#if pending}
      <p class="empty" role="status">
        {#if pollUntil}{job.state === 'running' ? 'Searching indexers for this season…' : 'Season search queued…'}
        {:else}Season search is still {job.state === 'running' ? 'running' : 'queued'}. Check again for results.{/if}
      </p>
      {#if !pollUntil || error}
        <div class="empty">
          <button type="button" class="button secondary" disabled={checking} onclick={check}>Check season search</button>
        </div>
      {/if}
    {:else if job.state === 'failed' || job.state === 'cancelled'}
      <p class="empty" role="alert">The season search {job.state === 'failed' ? 'failed' : 'was cancelled'}. Search the season again to retry.</p>
    {:else if job.result && coverage}
      <section aria-label="Season coverage" class="coverage">
        {#if coverage.picks}
          <p>{coverage.picks === 1 ? '1 recommended release' : `${coverage.picks} recommended releases`} would fill or upgrade
            {coverage.gain.length ? episodeList(coverage.gain) : 'no episodes'}.</p>
        {:else}
          <p>No release is recommended for this season.</p>
        {/if}
        {#if coverage.uncovered.length}
          <p>Wanted episodes left uncovered: {episodeList(coverage.uncovered)}.</p>
        {:else if season.episodes.some(({ wanted }) => wanted)}
          <p>Every wanted episode is covered by the recommendation.</p>
        {/if}
      </section>
      {#if job.result.indexers.length}
        <ul class="records" aria-label="Indexer outcomes">
          {#each job.result.indexers as source (source.indexerId)}
            <li class="record indexer">
              <div class="record-top">
                <span class="pill" data-tone={source.outcome === 'ok' ? 'good' : 'warn'}>{outcomeLabels[source.outcome]}</span>
                <span class="subtle">Indexer <code>{source.indexerId}</code></span>
                <span class="subtle">{source.count === 1 ? '1 result' : `${source.count} results`}</span>
              </div>
              {#if source.reason || source.errorClass || source.retryAt}
                <p class="detail">
                  {#if source.reason}Reason <code>{source.reason}</code>{/if}
                  {#if source.errorClass} · Class <code>{source.errorClass}</code>{/if}
                  {#if source.retryAt} · Retry after <time datetime={source.retryAt}>{new Date(source.retryAt).toLocaleString()}</time>{/if}
                </p>
              {/if}
              {#if source.candidates.length}
                <ul class="records" aria-label={`Season candidates from ${source.indexerId}`}>
                  {#each orderCandidates(source.candidates) as candidate (candidate.id)}
                    <li class="record release">
                      <div>
                        <div class="record-top">
                          <span class="pill" data-tone={candidate.verdict === 'accept' ? 'good' : candidate.verdict === 'defer' ? 'warn' : 'neutral'}>{verdictLabels[candidate.verdict]}</span>
                          {#if candidate.selected}<span class="pill" data-tone="good">Recommended</span>{/if}
                          {#if candidate.fallback}<span class="pill" data-tone="neutral">Alternative</span>{/if}
                          {#if candidate.rank}<span class="pill rank" data-tone="good">Rank #{candidate.rank}</span>{/if}
                          {#if candidate.fullSeason}<span class="subtle">Full season</span>{/if}
                        </div>
                        <strong>{candidate.title}</strong>
                        <p class="detail">Covers {candidate.episodes.length ? episodeList(candidate.episodes) : 'no episodes'}</p>
                        <p class="detail">Gain {candidate.gain.length ? episodeList(candidate.gain) : 'none'}</p>
                        {#if candidate.selectionFallback}<p class="detail">Chosen by the bounded fallback selector.</p>{/if}
                        {#if grabbable(candidate)}
                          {#if grabbed[candidate.id]}
                            <p class="detail">Grabbed as reservation <code>{grabbed[candidate.id]}</code>.</p>
                          {:else}
                            <button type="button" class="button" aria-disabled={grabbing !== ''}
                              onclick={() => grab(candidate)}>Grab season pack</button>
                          {/if}
                        {/if}
                        {#if candidate.findings.length}
                          <ul class="reasons" aria-label="Evaluation findings">
                            {#each candidate.findings as finding}
                              <li>
                                {#if finding.code === 'PackCoveredGain'}
                                  This pack would replace an episode that already has a file.
                                {:else}
                                  <code>{finding.code}</code> · {finding.outcome}
                                {/if}
                              </li>
                            {/each}
                          </ul>
                        {/if}
                      </div>
                    </li>
                  {/each}
                </ul>
              {/if}
            </li>
          {/each}
        </ul>
      {:else}
        <p class="empty" role="status">No interactive Newznab indexers are enabled.</p>
      {/if}
    {:else}
      <p class="empty" role="status">The season search finished without recommendations.</p>
    {/if}
  {/if}
</section>

<style>
  .season-search { border-top: 1px solid var(--line); }
  h3 { font-size: 1rem; }
  .coverage p { margin: 4px 0; }
  .indexer { display: block; }
  .indexer > .records { margin-top: 8px; }
</style>
