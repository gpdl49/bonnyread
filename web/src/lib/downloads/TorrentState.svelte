<script lang="ts">
  import type { Schema } from '$lib/api';
  import { duration, obligationModeLabels, obligationProgress, retentionLabels, torrentReasonLabels } from './torrent-labels';

  let { download }: { download: Pick<Schema['Download'], 'torrent'> & { phase: string; detail: string } } = $props();
  const torrent = $derived(download.torrent);
  const reason = $derived(download.phase === 'failed' ? torrentReasonLabels[download.detail] : undefined);
  const summary = $derived(torrent ? [retentionLabels[torrent.retention],
    torrent.private === undefined ? '' : torrent.private ? 'Private tracker' : 'Public tracker'].filter(Boolean).join(' · ') : '');
  const ratioText = $derived.by(() => {
    const o = torrent?.obligation;
    const ratio = (torrent?.ratio ?? 0).toFixed(2);
    return o && o.minRatio > 0 && o.mode !== 'time_only' ? `${ratio} of ${o.minRatio.toFixed(2)}` : ratio;
  });
  const timeText = $derived.by(() => {
    const o = torrent?.obligation;
    const time = duration(torrent?.seedingSeconds ?? 0);
    return o && o.minSeconds > 0 ? `${time} of ${duration(o.minSeconds)}` : time;
  });
  const remainingText = $derived.by(() => {
    if (!torrent) return '';
    const parts = [];
    if ((torrent.remainingRatio ?? 0) > 0) parts.push(`ratio ${(torrent.remainingRatio ?? 0).toFixed(2)}`);
    if ((torrent.remainingSeconds ?? 0) > 0) parts.push(duration(torrent.remainingSeconds ?? 0));
    return parts.join(torrent.obligation?.mode === 'ratio_or_time' ? ' or ' : ' and ');
  });
</script>

{#if torrent}
  <div class="torrent">
    {#if reason}<p class="reason" data-tone="warn">{reason}</p>{/if}
    <p class="subtle">{summary}</p>
    {#if download.phase === 'downloading' && torrent.stallAfterSeconds}
      <p class="subtle" aria-label="No-progress clock">
        No progress for {duration(torrent.noProgressSeconds)}; fails at {duration(torrent.stallAfterSeconds)}
      </p>
    {/if}
    {#if torrent.retention === 'seeding' && (!torrent.removal || !torrent.obligationMet) && torrent.obligation}
      {@const o = torrent.obligation}
      <div role="group" aria-label="Seeding progress">
        <progress max="1" value={obligationProgress(torrent)} aria-label="Seed obligation progress"></progress>
        <dl class="facts">
          <dt>Ratio</dt><dd>{ratioText}</dd>
          <dt>Seeding time</dt><dd>{timeText}</dd>
          <dt>Obligation</dt><dd>{obligationModeLabels[o.mode]} ({o.source === 'indexer' ? 'from the indexer' : 'client default'})</dd>
          {#if !torrent.obligationMet}
            <dt>Remaining</dt><dd>{remainingText}</dd>
          {/if}
        </dl>
      </div>
    {/if}
    {#if torrent.retentionDetail && torrent.retention !== 'seeding'}
      <p class="subtle">{torrentReasonLabels[torrent.retentionDetail] ?? torrent.retentionDetail}</p>
    {:else if torrent.removal && torrent.obligationMet !== false}
      <p class="subtle">{torrent.removal === 'remove_data' ? 'Removing the torrent and its data' : 'Removing the torrent'}</p>
    {/if}
  </div>
{/if}

<style>
  .torrent { display: grid; gap: .35rem; margin-top: .4rem; }
  .torrent p { margin: 0; }
  progress { inline-size: 100%; block-size: .5rem; }
  .reason { font-weight: 600; }
</style>
