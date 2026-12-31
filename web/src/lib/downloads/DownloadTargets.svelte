<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, request, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';
  import { downloadPhases } from '$lib/workflow-labels';
  import TorrentState from './TorrentState.svelte';

  // DLD-048: the queue and history per (item, slot) target. A download that
  // feeds two slots is listed once for each, and a failed target is
  // redownloaded for its own slot.
  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  type Row = Schema['DownloadTargetRow'];
  type View = 'queue' | 'history';
  const api = createAPI(base);
  const outcomeLabels: Record<Row['outcome'], string> = {
    pending: 'Pending', imported: 'Imported', not_wanted: 'Not wanted', rejected: 'Rejected', skipped: 'Skipped', superseded: 'Superseded'
  };

  let view = $state<View>('queue');
  let slot = $state('');
  let rows = $state<Row[]>();
  let next = $state<string | null>(null);
  let busy = $state(false);
  let error = $state('');
  let status = $state('');
  const mayRedownload = $derived(can(principal, 'library:execute:search'));

  const groups = $derived.by(() => {
    const grouped = new Map<string, [Row, ...Row[]]>();
    for (const row of rows ?? []) {
      const key = row.torrentPack ? row.downloadId : String(row.id);
      const targets = grouped.get(key);
      if (targets) targets.push(row);
      else grouped.set(key, [row]);
    }
    return [...grouped.entries()];
  });

  onMount(() => void load());

  async function load(cursor?: string) {
    if (busy) return;
    busy = true;
    error = '';
    try {
      const page = await read(api.GET('/api/v1/download-targets', {
        params: { query: { view, slotId: slot.trim() || undefined, cursor } }
      }));
      rows = cursor ? [...(rows ?? []), ...page.items] : page.items;
      next = page.nextCursor;
    } catch (cause) {
      error = describe(cause);
    } finally {
      busy = false;
    }
  }

  function show(selected: View) {
    view = selected;
    status = '';
    void load();
  }

  async function redownload(row: Row) {
    if (busy) return;
    busy = true;
    error = '';
    status = '';
    try {
      const result = await request(api.POST('/api/v1/download-targets/{targetId}/redownload', {
        params: { path: { targetId: row.id }, header: { 'Idempotency-Key': crypto.randomUUID() } }
      }));
      status = result?.queued ? `Redownload queued for slot ${row.slotId}.` : `A redownload search is already waiting for slot ${row.slotId}.`;
    } catch (cause) {
      error = describe(cause);
    } finally {
      busy = false;
    }
    await load();
  }
</script>

<section id="download-targets" class="panel" aria-labelledby="download-targets-title">
  <header class="panel-head">
    <h2 id="download-targets-title">Queue and history by slot</h2>
    <div role="group" aria-label="Download target view">
      <button class="button secondary" aria-pressed={view === 'queue'} disabled={busy} onclick={() => show('queue')}>Queue</button>
      <button class="button secondary" aria-pressed={view === 'history'} disabled={busy} onclick={() => show('history')}>History</button>
    </div>
  </header>
  <form onsubmit={(event) => { event.preventDefault(); void load(); }}>
    <label>Slot <input bind:value={slot} placeholder="All slots" /></label>
    <button class="button secondary" disabled={busy}>Filter</button>
  </form>
  {#if error}<p role="alert">{error}</p>{/if}
  {#if status}<p role="status">{status}</p>{/if}
  {#if rows?.length}
    <ul class="records">
      {#each groups as [id, targets] (id)}
        {@const row = targets[0]}
        <li class="record">
          <div class="record-top">
            <span class="pill" data-tone={row.outcome === 'imported' ? 'good' : row.phase === 'failed' || row.outcome === 'rejected' ? 'warn' : 'neutral'}>
              {downloadPhases[row.phase]}
            </span>
            {#if row.torrentPack}
              <span class="subtle">TV torrent pack</span>
            {:else}
              <span class="subtle">{row.kind === 'tv' ? 'Episode' : 'Movie'} {row.itemId} · slot <code>{row.slotId}</code></span>
            {/if}
          </div>
          <strong>{row.releaseTitle}</strong>
          {#if row.torrentPack}
            <TorrentState download={{ torrent: row.torrentPack, phase: row.phase, detail: row.detail }} />
            <ul aria-label="Episode targets">
              {#each targets as target (target.id)}
                <li>
                  <span class="subtle">Episode {target.itemId} · slot <code>{target.slotId}</code></span>
                  {@render targetStatus(target)}
                </li>
              {/each}
            </ul>
          {:else}
            {@render targetStatus(row)}
          {/if}
        </li>
      {/each}
    </ul>
    {#if next}<button class="button secondary" disabled={busy} onclick={() => void load(next ?? undefined)}>Load more</button>{/if}
  {:else if rows}
    <p class="empty">{view === 'queue' ? 'No download is in progress for any slot.' : 'No finished downloads yet.'}</p>
  {/if}
</section>

{#snippet targetStatus(row: Row)}
  <dl class="facts">
    <dt>Target</dt><dd>{outcomeLabels[row.outcome]}{#if row.reason} (<code>{row.reason}</code>){/if}</dd>
    {#if row.detail}<dt>Detail</dt><dd>{#if row.outcome === 'superseded'}{row.detail}{:else}<code>{row.detail}</code>{/if}</dd>{/if}
    <dt>Failures in 24 h</dt><dd>{row.recentFailures}</dd>
  </dl>
  {#if mayRedownload && row.redownloadable}
    <button class="button secondary" disabled={busy} onclick={() => void redownload(row)}>Redownload for slot {row.slotId}</button>
  {/if}
{/snippet}
