<script lang="ts">
  import { attributions, type Provenance } from './attribution';

  /** The sources an item page shows data from (MET-095). */
  let { sources }: { sources: Provenance[] } = $props();
</script>

{#if sources.length}
  <footer class="provenance" aria-label="Data sources">
    {#each sources as entry, index (entry.label)}
      {#if index > 0}<span aria-hidden="true"> · </span>{/if}
      <span>{entry.label}: <a href={attributions[entry.source].url} rel="noopener noreferrer" target="_blank">{attributions[entry.source].name}</a></span>
    {/each}
    <a class="about-link" href="#about">About data sources</a>
  </footer>
{/if}

<style>
  .provenance {
    margin-top: 1rem;
    padding-top: 0.5rem;
    border-top: 1px solid var(--provenance-line, var(--line, #d8dee4));
    color: var(--provenance-color, var(--muted, #57606a));
    font-size: 0.8125rem;
  }
  .about-link {
    margin-left: 0.75rem;
  }
</style>
