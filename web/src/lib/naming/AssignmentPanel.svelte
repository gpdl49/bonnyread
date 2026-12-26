<script lang="ts">
  import type { Naming } from '$lib/naming.svelte';

  let { naming }: { naming: Naming } = $props();
  const busy = $derived(Boolean(naming.busy));

  function label(id: string) {
    const name = naming.schemeName(id);
    return id === naming.builtinId && !/built-?in/i.test(name) ? `${name} (built-in)` : name;
  }
</script>

<section id="naming-assignment" class="panel" aria-labelledby="naming-assignment-title">
  <header class="panel-head">
    <h2 id="naming-assignment-title">{naming.kind === 'tv' ? 'TV library root' : 'Library root'}</h2>
  </header>
  <form class="panel-body" onsubmit={(event) => {
    event.preventDefault();
    void naming.saveAssignment();
  }}>
    {#if naming.assignment}
      <p class="effective-scheme">Imports into the library root use
        <strong>{label(naming.assignment.effectiveSchemeId)}</strong>.</p>
    {/if}
    <label for="naming-root-scheme">Naming scheme for the library root</label>
    <div class="field-row">
      <select id="naming-root-scheme" bind:value={naming.selection} disabled={!naming.schemes.length}>
        {#each naming.schemes as scheme (scheme.id)}
          <option value={scheme.id}>{label(scheme.id)}</option>
        {/each}
      </select>
      <button class="button primary" disabled={busy || naming.selection === naming.assignedId}>Use scheme</button>
    </div>
    <div class="form-actions">
      <button type="button" class="button secondary" disabled={busy || naming.assignedId === naming.builtinId}
        onclick={() => naming.saveAssignment(true)}>Reset to built-in</button>
    </div>
    <p>A change applies to imports planned afterwards. Downloads already planned keep their destination.
      {#if naming.kind === 'tv'}A series with its own scheme keeps it.{/if}</p>
  </form>
</section>
