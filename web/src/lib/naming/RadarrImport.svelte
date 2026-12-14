<script lang="ts">
  import type { FieldOutcome, Naming } from '$lib/naming.svelte';
  import { importStatusLabels, importStatusTone } from '$lib/naming-labels';

  let { naming }: { naming: Naming } = $props();
  const busy = $derived(Boolean(naming.busy));
  const result = $derived(naming.radarrResult);
</script>

{#snippet outcomes(fields: FieldOutcome[], label: string)}
  <!-- The table scrolls horizontally; keyboard users need focus to scroll it (WCAG 2.1.1). -->
  <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
  <div class="preview-table" role="region" aria-label={label} tabindex="0">
    <table>
      <thead>
        <tr><th scope="col">Radarr field</th><th scope="col">Outcome</th><th scope="col">Detail</th></tr>
      </thead>
      <tbody>
        {#each fields as field, index (index)}
          <tr>
            <td><code>{field.target}</code></td>
            <td><span class="pill" data-tone={importStatusTone[field.status]}>{importStatusLabels[field.status]}</span></td>
            <td>{field.detail ?? '—'}</td>
          </tr>
        {/each}
      </tbody>
    </table>
  </div>
{/snippet}

<section id="naming-radarr" class="panel" aria-labelledby="naming-radarr-title">
  <header class="panel-head">
    <h2 id="naming-radarr-title">Create from Radarr</h2>
  </header>
  <form class="panel-body" onsubmit={(event) => {
    event.preventDefault();
    void naming.importFromRadarr(false);
  }}>
    <p>Reads the configured Radarr naming settings through the server and creates a new scheme.
      Credentials stay on the server; nothing in Radarr changes.</p>
    <label for="naming-radarr-name">New scheme name</label>
    <div class="field-row">
      <input id="naming-radarr-name" bind:value={naming.radarrName} maxlength="64" required autocomplete="off" />
      <button class="button primary" disabled={busy}>
        {naming.busy === 'radarr' ? 'Reading Radarr…' : 'Create from Radarr'}
      </button>
    </div>
    {#if naming.radarrError}
      <p class="inline-error" role="alert">{naming.radarrError}</p>
    {/if}
  </form>

  {#if naming.radarrPending.length}
    <div class="panel-body" role="group" aria-labelledby="naming-radarr-pending-title">
      <h3 id="naming-radarr-pending-title">Fields that need a decision</h3>
      <p>No scheme was created. Fields marked Manual have no Bonnyread equivalent. You can accept Bonnyread's
        defaults for them, or create the scheme by hand instead.</p>
      {@render outcomes(naming.radarrPending, 'Radarr fields to review')}
      <div class="form-actions">
        <button class="button primary" disabled={busy} onclick={() => naming.importFromRadarr(true)}>
          Accept defaults and create
        </button>
        <button class="button secondary" disabled={busy} onclick={() => naming.cancelRadarrImport()}>Cancel</button>
      </div>
    </div>
  {/if}

  {#if result}
    <div class="panel-body" role="group" aria-labelledby="naming-radarr-result-title">
      <h3 id="naming-radarr-result-title">Created {result.scheme.name}</h3>
      {@render outcomes(result.fields, 'Radarr field outcomes')}
    </div>
  {/if}
</section>
