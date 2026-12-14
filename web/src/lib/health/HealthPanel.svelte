<script lang="ts">
  import type { HealthPanel } from './health.svelte';

  let { panel }: { panel: HealthPanel } = $props();

  function label(severity: string) {
    return severity.charAt(0).toUpperCase() + severity.slice(1);
  }
</script>

<section id="health" class="health-panel" aria-labelledby="health-heading">
  <h2 id="health-heading">Domain health</h2>
  {#if panel.loading && panel.issues.length === 0}
    <p>Loading health issues…</p>
  {:else if panel.error}
    <p role="alert">{panel.error}</p>
  {:else if panel.issues.length === 0}
    <p class="health-ok">No active health issues.</p>
  {:else}
    <ul class="health-list">
      {#each panel.issues as issue (issue.id)}
        <li data-severity={issue.severity}>
          <strong>{label(issue.severity)}</strong>
          <span>{issue.checkId}</span>
          <code>{issue.code}</code>
          <span>{issue.subject}</span>
        </li>
      {/each}
    </ul>
  {/if}
</section>

<style>
  .health-panel { margin-block: 1.5rem; }
  .health-ok { color: var(--ok, #1b7f3a); }
  .health-list { list-style: none; padding: 0; display: grid; gap: 0.5rem; }
  .health-list li {
    display: grid;
    gap: 0.25rem 0.75rem;
    grid-template-columns: auto 1fr;
    padding: 0.5rem 0.75rem;
    border: 1px solid color-mix(in srgb, currentColor 20%, transparent);
    border-radius: 0.5rem;
  }
  .health-list li[data-severity='error'] { border-color: #c62828; }
  .health-list li[data-severity='warning'] { border-color: #ef6c00; }
</style>