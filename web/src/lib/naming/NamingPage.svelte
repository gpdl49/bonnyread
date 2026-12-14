<script lang="ts">
  import { onMount } from 'svelte';
  import type { Naming } from '$lib/naming.svelte';
  import { unavailableMessage } from '$lib/naming.svelte';
  import AssignmentPanel from './AssignmentPanel.svelte';
  import RadarrImport from './RadarrImport.svelte';
  import RenamePlan from './RenamePlan.svelte';
  import SchemeEditor from './SchemeEditor.svelte';
  import SchemeList from './SchemeList.svelte';
  import './naming.css';

  let { naming }: { naming: Naming } = $props();

  onMount(() => naming.open());
</script>

{#if naming.state === 'unavailable'}
  <section id="naming-unavailable" class="panel" aria-labelledby="naming-unavailable-title">
    <header class="panel-head"><h2 id="naming-unavailable-title">Naming schemes</h2></header>
    <p class="empty" role="status">{unavailableMessage} Imports keep using the built-in scheme.</p>
  </section>
{:else}
  {#if naming.error}
    <p class="banner error" role="alert">{naming.error}</p>
  {:else if naming.notice}
    <p class="banner" role="status">{naming.notice}</p>
  {/if}
  {#if naming.loadErrors.length}
    <div class="banner error" role="status">
      <strong>Some naming data could not be loaded.</strong>
      <ul>{#each naming.loadErrors as error (error)}<li>{error}</li>{/each}</ul>
    </div>
  {/if}
  <div class="naming-grid">
    <div class="column">
      <SchemeList {naming} />
      {#if naming.draft}
        <SchemeEditor {naming} draft={naming.draft} />
      {/if}
    </div>
    <div class="column">
      <AssignmentPanel {naming} />
      <RadarrImport {naming} />
    </div>
    <div class="wide">
      <RenamePlan {naming} />
    </div>
  </div>
{/if}
