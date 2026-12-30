<script lang="ts">
  import type { HealthPanel } from './health.svelte';
  import { healthTitle, severityLabels } from './labels';

  let { panel }: { panel: HealthPanel } = $props();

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
            </dl>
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
