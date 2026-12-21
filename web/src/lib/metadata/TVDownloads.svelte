<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, read, readPages, type Schema } from '$lib/api';
  import { downloadPhases } from '$lib/workflow-labels';
  import { acquisitionError, episodeCode } from './tv-acquisition';

  let { details, queuedId, unauthenticated }: {
    details: Schema['TVSeriesDetails'];
    queuedId: string;
    unauthenticated: () => void;
  } = $props();

  const api = createAPI(base);
  const requests = new AbortController();
  let downloads = $state<Schema['TVDownload'][]>();
  let busy = $state(false);
  let error = $state('');

  const episodeNames = $derived(new Map(details.seasons.flatMap((season) => season.episodes.map((episode) =>
    [episode.id, `${episodeCode(season.number, episode.number)} · ${episode.title}`] as const))));

  const pending = $derived(Boolean(queuedId && !downloads?.some(({ id }) => id === queuedId)));
  const active = $derived(downloads?.some(({ phase }) => phase === 'submitting' || phase === 'downloading' ||
    phase === 'submission_unknown' || phase === 'importing'));

  onMount(() => {
    void loadDownloads();
    const timer = window.setInterval(() => {
      if (!error && (pending || active)) void loadDownloads();
    }, 3000);
    return () => {
      requests.abort();
      window.clearInterval(timer);
    };
  });

  async function loadDownloads() {
    if (busy || requests.signal.aborted) return;
    busy = true;
    error = '';
    try {
      const items = await readPages((cursor) => read(api.GET('/api/v1/tv/downloads', {
        params: { query: { cursor } }, signal: requests.signal
      })));
      downloads = items.filter(({ seriesId }) => seriesId === details.series.id);
    } catch (cause) {
      if (requests.signal.aborted) return;
      downloads = undefined;
      error = acquisitionError(cause, unauthenticated, 'Could not load TV downloads. Try again.');
    } finally {
      busy = false;
    }
  }
</script>

<section class="panel tv-downloads" aria-labelledby="tv-downloads-title">
  <header class="panel-head">
    <h2 id="tv-downloads-title">TV downloads</h2>
    <button type="button" class="button secondary" disabled={busy} onclick={loadDownloads}>Reload TV downloads</button>
  </header>
  {#if error}
    <p class="empty" role="alert">{error}</p>
  {:else if pending}
    <p class="empty" role="status">Waiting for the queued release to appear in TV downloads…</p>
  {:else if !downloads}
    <p class="empty" role="status">Loading TV downloads…</p>
  {:else if !downloads.length}
    <p class="empty">No downloads for this series.</p>
  {/if}
  {#if downloads?.length}
    <ul class="records" aria-label="Series downloads" aria-live="polite">
      {#each downloads as download (download.id)}
        <li class="record">
          <div class="record-top">
            <span class="pill" data-tone={download.phase === 'imported' ? 'good' :
              ['failed', 'import_blocked', 'duplicate_held', 'submission_unknown'].includes(download.phase) ? 'warn' : 'neutral'}>
              {downloadPhases[download.phase]}
            </span>
          </div>
          <strong>{download.releaseTitle}</strong>
          <p class="detail">{episodeNames.get(download.episodeId) ?? `Episode ID ${download.episodeId}`}</p>
          {#if download.detail}<p class="detail"><code>{download.detail}</code></p>{/if}
        </li>
      {/each}
    </ul>
  {/if}
</section>

<style>
  .tv-downloads { margin-top: 20px; }
</style>
