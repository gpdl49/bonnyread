<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';
  import { countLabels, statusLabels, statusTone, unmappedLabels } from './labels';
  import RootScanSettings from './RootScanSettings.svelte';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();

  const api = createAPI(base);
  let roots = $state<Schema['LibraryScanResource'][]>([]);
  let missing = $state<Schema['MissingFile'][]>([]);
  let unmapped = $state<Schema['UnmappedFile'][]>([]);
  let loaded = $state(false);
  let busy = $state('');
  let error = $state('');
  let notice = $state('');
  let stopped = false;
  let poll: ReturnType<typeof setTimeout> | undefined;

  const configurable = $derived(can(principal, 'media_management:read') && can(principal, 'media_management:update'));
  const active = (root: Schema['LibraryScanResource']) => root.status === 'queued' || root.status === 'running';

  async function refresh() {
    // Read the status first: polling stops once no scan is active, so the file
    // lists must be read after the status that says the scan finished.
    const scans = await read(api.GET('/api/v1/library/scans'));
    const [missingFiles, unmappedFiles] = await Promise.all([
      read(api.GET('/api/v1/library/missing-files')),
      read(api.GET('/api/v1/library/unmapped-files'))
    ]);
    roots = scans.roots;
    missing = missingFiles.files;
    unmapped = unmappedFiles.files;
    loaded = true;
  }

  function watch() {
    clearTimeout(poll);
    if (stopped || !roots.some(active)) return;
    poll = setTimeout(() => {
      void refresh().then(watch, (cause: unknown) => { error = describe(cause); });
    }, 750);
  }

  onMount(() => {
    void refresh().then(watch, (cause: unknown) => { error = describe(cause); });
    return () => {
      stopped = true;
      clearTimeout(poll);
    };
  });

  async function rescan(root: Schema['LibraryScanResource'], mode: Schema['LibraryScanMode']) {
    busy = root.rootId;
    error = '';
    notice = '';
    try {
      await read(api.POST('/api/v1/root-folders/{rootId}/scan', {
        params: { path: { rootId: root.rootId } },
        body: { mode: mode === 'light' ? 'light' : 'full' }
      }));
      notice = `Rescan of ${root.path} queued.`;
      await refresh();
      watch();
    } catch (cause) {
      error = describe(cause);
    } finally {
      busy = '';
    }
  }

  function time(value?: string) {
    return value ? new Date(value).toLocaleString() : '—';
  }

  function summary(counts?: Schema['LibraryScanCounts']) {
    if (!counts) return '';
    const parts = (Object.keys(countLabels) as (keyof Schema['LibraryScanCounts'])[])
      .filter((key) => key !== 'scanned' && counts[key] > 0)
      .map((key) => `${counts[key]} ${countLabels[key]}`);
    return `${counts.scanned} files checked${parts.length ? ` · ${parts.join(' · ')}` : ' · no changes'}`;
  }
</script>

<section id="library-scans" class="panel" aria-labelledby="library-scans-title">
  <header class="panel-head">
    <h2 id="library-scans-title">Library scans</h2>
    <button class="button secondary" type="button" disabled={busy !== ''}
      onclick={() => { void refresh().then(watch, (cause: unknown) => { error = describe(cause); }); }}>Reload scan status</button>
  </header>
  {#if error}<p class="banner error" role="alert">{error}</p>{/if}
  {#if notice}<p class="banner" role="status">{notice}</p>{/if}

  {#if roots.length}
    <ul class="records" aria-label="Root folders">
      {#each roots as root (root.rootId)}
        <li class="record">
          <div class="record-top">
            <strong class="file-path">{root.path}</strong>
            <span class="pill" data-tone={statusTone(root.status)}>{statusLabels[root.status]}</span>
            {#if root.mediaKind === 'tv'}<span class="pill">TV</span>{/if}
            {#if root.readOnly}<span class="pill">Read-only</span>{/if}
          </div>
          <dl class="facts">
            <dt>Last scan</dt><dd>{time(root.finishedAt)}{root.mode ? ` · ${root.mode}` : ''}{root.trigger ? ` · ${root.trigger}` : ''}</dd>
            {#if root.counts}<dt>Result</dt><dd>{summary(root.counts)}</dd>{/if}
            <dt>Last full scan</dt><dd>{time(root.lastFullScanAt)}</dd>
            <dt>Missing files</dt><dd>{root.missingFiles}</dd>
            <dt>Unmapped files</dt><dd>{root.unmappedFiles}</dd>
            <dt>Watcher</dt><dd>{root.watch ? (root.watcherNode ? `Watching on ${root.watcherNode}` : 'Not watching') : 'Off'}</dd>
            {#if root.error}<dt>Problem</dt><dd><code>{root.error}</code></dd>{/if}
          </dl>
          {#if can(principal, 'library:execute:import') || configurable}
            <div class="actions">
              {#if can(principal, 'library:execute:import')}
                {@const action = busy === root.rootId ? 'Queuing…' : active(root) ? 'Scanning…' : 'Rescan'}
                <button class="button secondary" type="button" disabled={busy !== '' || active(root)}
                  aria-label={`${action} ${root.path}`} onclick={() => rescan(root, 'full')}>
                  {action}
                </button>
              {/if}
              {#if configurable && root.mediaKind !== 'tv'}
                <RootScanSettings rootId={root.rootId} path={root.path} disabled={busy !== ''}
                  onreport={(message) => { notice = message.notice ?? ''; error = message.error ?? ''; }}
                  onsaved={async () => { await refresh(); watch(); }} />
              {/if}
            </div>
          {/if}
        </li>
      {/each}
    </ul>
  {:else if loaded}
    <p class="empty">No movie or TV root folders in your libraries.</p>
  {:else if !error}
    <p class="empty" role="status">Loading scan status…</p>
  {/if}

  <h3 class="subhead" id="missing-files-title">Missing files</h3>
  {#if missing.length}
    <ul class="records" aria-labelledby="missing-files-title">
      {#each missing as file (file.id)}
        <li class="record">
          <strong class="file-path">{file.path}</strong>
          <p class="detail">{file.title}{file.year ? ` (${file.year})` : ''}{file.episodes ? ` · ${file.episodes}` : ''} · missing since {time(file.missingSince)} · removed from the catalog after {time(file.deleteAfter)} unless it reappears</p>
        </li>
      {/each}
    </ul>
  {:else if loaded}
    <p class="empty">No catalogued file is missing.</p>
  {/if}

  {#if unmapped.length}
    <h3 class="subhead" id="unmapped-files-title">Unmapped files</h3>
    <ul class="records" aria-labelledby="unmapped-files-title">
      {#each unmapped as file (`${file.rootId}:${file.path}`)}
        <li class="record">
          <strong class="file-path">{file.path}</strong>
          <p class="detail">{unmappedLabels[file.reason]} · first seen {time(file.firstSeen)}</p>
        </li>
      {/each}
    </ul>
  {/if}
</section>

<style>
  .subhead { margin: 0; padding: 14px 18px 8px; border-top: 1px solid var(--line); font-size: .86rem; }
  .actions { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-top: 11px; }
</style>
