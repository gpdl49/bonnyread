<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { SvelteMap } from 'svelte/reactivity';
  import { APIError, createAPI, read, readPages, type Schema } from '$lib/api';
  import { downloadPhases, releaseUnavailableLabel } from '$lib/workflow-labels';
  import { acquisitionError, episodeLabel, supportsTVCommand, tvCommand, tvRetryImportPath } from './tv-acquisition';

  let { details, queuedId, canRetryImport, unauthenticated }: {
    details: Schema['TVSeriesDetails'];
    queuedId: string;
    canRetryImport: boolean;
    unauthenticated: () => void;
  } = $props();

  type Download = Schema['TVDownload'];
  type Retry = { state: 'accepted' | 'stale'; version: number } |
    { state: 'error' | 'unavailable'; message: string };
  const api = createAPI(base);
  const requests = new AbortController();
  const retryKeys = new Map<string, string>();
  const retries = new SvelteMap<string, Retry>();
  let downloads = $state<Download[]>();
  let busy = $state(false);
  let error = $state('');
  let retrySupported = $state(false);
  let retrying = $state('');

  const daily = $derived(details.seriesType.selected === 'daily');
  const episodeNames = $derived(new Map(details.seasons.flatMap((season) => season.episodes.map((episode) =>
    [episode.id, `${episodeLabel(daily, season.number, episode)} · ${episode.title}`] as const))));

  const pending = $derived(Boolean(queuedId && !downloads?.some(({ id }) => id === queuedId)));
  const active = $derived(downloads?.some(({ phase }) => phase === 'submitting' || phase === 'downloading' ||
    phase === 'submission_unknown' || phase === 'importing'));
  const awaitingRetry = $derived(downloads?.some(({ id, version }) => {
    const retry = retries.get(id);
    return retry?.state === 'accepted' && version <= retry.version;
  }));

  $effect(() => {
    if (canRetryImport) {
      void supportsTVCommand(base, tvRetryImportPath, 'retryTVImport', requests.signal, unauthenticated)
        .then((supported) => { retrySupported = supported; });
    } else {
      retrySupported = false;
    }
  });

  onMount(() => {
    void loadDownloads();
    const timer = window.setInterval(() => {
      if (!error && !retrying && (pending || active || awaitingRetry)) void loadDownloads();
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

  function canRetry(download: Download, retry?: Retry) {
    // The list cannot distinguish a stranded import from an active one.
    return canRetryImport && retrySupported && (download.phase === 'import_blocked' ||
      (download.phase === 'imported' && download.detail === 'library_cleanup_conflict')) &&
      !['unsafe_or_missing_payload', 'payload_mismatch', 'library_path_unusable', 'episode_unavailable',
        'episode_already_imported'].includes(download.detail) && retry?.state !== 'unavailable' &&
      (!(retry?.state === 'accepted' || retry?.state === 'stale') || download.version > retry.version);
  }

  async function retryImport(download: Download) {
    if (busy || retrying || !canRetry(download, retries.get(download.id))) return;
    const { id, version } = download;
    retrying = id;
    retries.delete(id);
    try {
      await tvCommand(retryKeys, `${id}:${version}`, (key) => read(api.POST(tvRetryImportPath, {
        params: { path: { downloadId: id }, header: { 'Idempotency-Key': key } },
        body: { version }, signal: requests.signal
      })));
      if (requests.signal.aborted) return;
      retries.set(id, { state: 'accepted', version });
      await loadDownloads();
    } catch (cause) {
      if (requests.signal.aborted) return;
      if (cause instanceof APIError) {
        if (cause.status === 412) {
          retries.set(id, { state: 'stale', version });
          await loadDownloads();
          return;
        }
        if ([403, 404, 405].includes(cause.status)) {
          retries.set(id, { state: 'unavailable', message: 'This action is unavailable or outside your access.' });
          return;
        }
        if (cause.status === 409 && cause.problem?.detail ===
          'This TV download was restored from a sanitized backup and cannot resume.') {
          retries.set(id, { state: 'unavailable', message: cause.problem.detail });
          return;
        }
        if (cause.status === 409 && cause.problem?.code === 'conflict') {
          retries.set(id, { state: 'error', message: 'This download has no import available to retry right now.' });
          await loadDownloads();
          return;
        }
      }
      const message = acquisitionError(cause, unauthenticated, 'Could not confirm the import retry. Try again.');
      if (message) retries.set(id, { state: 'error', message });
    } finally {
      retrying = '';
    }
  }
</script>

<section class="panel tv-downloads" aria-labelledby="tv-downloads-title">
  <header class="panel-head">
    <h2 id="tv-downloads-title">TV downloads</h2>
    <button type="button" class="button secondary" disabled={busy || Boolean(retrying)} onclick={loadDownloads}>Reload TV downloads</button>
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
        {@const retry = retries.get(download.id)}
        <li class="record">
          <div class="record-top">
            <span class="pill" data-tone={download.phase === 'imported' ? 'good' :
              ['failed', 'import_blocked', 'duplicate_held', 'submission_unknown'].includes(download.phase) ? 'warn' : 'neutral'}>
              {downloadPhases[download.phase]}
            </span>
          </div>
          <strong>{download.releaseTitle}</strong>
          <p class="detail">{episodeNames.get(download.episodeId) ?? `Episode ID ${download.episodeId}`}</p>
          {#if download.detail === 'release_unavailable'}
            <p class="detail">{releaseUnavailableLabel}</p>
          {:else if download.detail}<p class="detail"><code>{download.detail}</code></p>{/if}
          {#if retry?.state === 'error' || retry?.state === 'unavailable'}
            <p class="detail" role="alert">{retry.message}</p>
          {:else if retry?.state === 'stale'}
            <p class="detail" role="alert">The download changed before the retry. Check its latest status.</p>
          {:else if retry?.state === 'accepted'}
            <p class="detail" role="status">{download.version <= retry.version ? 'Import retry queued.' :
              download.phase === 'import_blocked' ? 'Import blocked again.' :
              download.phase === 'imported' && download.detail === 'library_cleanup_conflict' ? 'Cleanup still needs attention.' :
              download.phase === 'imported' ? 'Import completed.' : 'Import retry accepted.'}</p>
          {/if}
          {#if canRetry(download, retry)}
            <button type="button" class="button secondary" disabled={busy || Boolean(retrying)}
              aria-label={`Retry import for ${download.releaseTitle}`} onclick={() => retryImport(download)}>
              {retrying === download.id ? 'Requesting retry…' : download.phase === 'imported' ? 'Retry cleanup' : 'Retry import'}
            </button>
          {/if}
        </li>
      {/each}
    </ul>
  {/if}
</section>

<style>
  .tv-downloads { margin-top: 20px; }
</style>
