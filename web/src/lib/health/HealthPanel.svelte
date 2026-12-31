<script lang="ts">
  import type { HealthPanel } from './health.svelte';
  import MetadataRelink from './MetadataRelink.svelte';
  import { healthTitle, severityLabels } from './labels';

  let { panel, base, canRelink }: { panel: HealthPanel; base: string; canRelink: boolean } = $props();

  const tones = { error: 'bad', warning: 'warn', info: 'neutral' } as const;
</script>

<section id="health" class="panel health" aria-labelledby="health-title">
  <header class="panel-head">
    <h2 id="health-title">Health</h2>
    <span class="count">{panel.issues.length} active {panel.issues.length === 1 ? 'issue' : 'issues'}</span>
  </header>
  <div aria-live="polite">
    {#if panel.error}
      <p class="empty" role="alert">Health could not be loaded: {panel.error}</p>
    {:else if !panel.loaded}
      <p class="empty">Loading health…</p>
    {:else if panel.issues.length === 0}
      <p class="empty">No active health issues.</p>
    {:else}
      <ul class="records">
        {#each panel.issues as issue (issue.id)}
          <li class="record" data-code={issue.code}>
            <div class="record-top">
              <span class="pill" data-tone={tones[issue.severity]}>{severityLabels[issue.severity]}</span>
              <span class="subtle">{issue.checkId}{issue.nodeId ? ` · ${issue.nodeId}` : ''}</span>
            </div>
            <strong>{healthTitle(issue.code)}</strong>
            <dl class="facts">
              <dt>Code</dt><dd><code>{issue.code}</code></dd>
              <dt>Subject</dt><dd><code>{issue.subject}</code></dd>
              {#if (issue.code === 'downloads.unresolved' || issue.code === 'downloads.cleanup_blocked') && typeof issue.args?.count === 'number'}
                <dt>Affected downloads</dt><dd>{issue.args.count}</dd>
                {#if Array.isArray(issue.args.examples) && issue.args.examples.every((id) => typeof id === 'string')}
                  <dt>Example download IDs</dt><dd><code>{issue.args.examples.join(', ')}</code></dd>
                {/if}
              {/if}
              <dt>Since</dt><dd><time datetime={issue.firstSeen}>{new Date(issue.firstSeen).toLocaleString()}</time></dd>
              {#if issue.code === 'metadata.merge_blocked'}
                <dt>Series</dt><dd>{String(issue.args?.fromTitle ?? '')} → {String(issue.args?.toTitle ?? '')}</dd>
              {:else if issue.code === 'metadata.removed_upstream'}
                <dt>Title</dt><dd>{String(issue.args?.title ?? '')}</dd>
              {/if}
            </dl>
            {#if canRelink && issue.code === 'metadata.removed_upstream' && typeof issue.args?.providerId === 'string' &&
              (issue.args.kind === 'movie' || issue.args.kind === 'series')}
              <MetadataRelink {base} kind={issue.args.kind === 'movie' ? 'movie' : 'tv'} from={issue.args.providerId} refresh={() => void panel.refresh()} />
            {:else if canRelink && issue.code === 'metadata.merge_blocked' && typeof issue.args?.from === 'string' && typeof issue.args?.to === 'string'}
              <MetadataRelink {base} kind="tv" from={issue.args.from} suggested={issue.args.to} refresh={() => void panel.refresh()} />
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
  </div>
</section>

<style>
  .health { margin-bottom: 20px; }
  .pill[data-tone='bad'] { color: #7a1f12; background: #fde4dc; }
</style>
