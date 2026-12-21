<script lang="ts">
  import type { Schema } from '$lib/api';
  import { rankKeyLabels, signed } from './labels';
  import './profiles.css';

  let { evaluation, releases, media = 'movie' }: {
    evaluation: Schema['ReleaseEvaluation'];
    releases: Schema['ReleaseResult'][];
    media?: 'movie' | 'episode';
  } = $props();

  // The winner is the release ranked first; its rank comes from the list when it is loaded.
  const winnerRank = $derived(evaluation.lostTo
    ? releases.find((release) => release.id === evaluation.lostTo!.releaseId)?.evaluation?.rank ?? 1
    : undefined);
  const unknownRuntime = $derived(evaluation.findings.some((finding) => finding.code === 'UnknownRuntime'));
  const revision = $derived(evaluation.revision && (evaluation.revision.version > 1 || evaluation.revision.real > 0)
    ? [evaluation.revision.version > 1 ? `v${evaluation.revision.version}` : '',
      evaluation.revision.real > 0 ? `REAL${evaluation.revision.real > 1 ? ` ×${evaluation.revision.real}` : ''}` : '']
      .filter(Boolean).join(' ')
    : '');
</script>

<dl class="facts evaluation">
  <dt>Quality</dt><dd>{evaluation.quality}{revision ? ` · ${revision}` : ''}</dd>
  <dt>Score</dt><dd>{signed(evaluation.score)}</dd>
  {#if evaluation.formats.length}
    <dt>Formats</dt>
    <dd>
      <ul class="format-scores">
        {#each evaluation.formats as format (format.name)}<li>{format.name} {signed(format.score)}</li>{/each}
      </ul>
    </dd>
  {/if}
  <dt>Profile</dt><dd>{evaluation.profileName} · version {evaluation.profileVersion}</dd>
  {#if unknownRuntime}
    <dt>Size check</dt><dd>{media === 'episode' ? 'Episode runtime is unknown.' : 'Movie runtime is unknown. Refresh the movie metadata before searching again.'}</dd>
  {/if}
  {#if evaluation.lostTo}
    <dt>Ranking</dt><dd class="lost-to">Lost to #{winnerRank} on {rankKeyLabels[evaluation.lostTo.key] ?? evaluation.lostTo.key}</dd>
  {/if}
</dl>
