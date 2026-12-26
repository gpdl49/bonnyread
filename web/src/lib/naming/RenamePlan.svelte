<script lang="ts">
  import type { Naming } from '$lib/naming.svelte';
  import { planKindLabels, planReasonLabels, planStatusLabels, planStatusTone, skipReasonLabels } from '$lib/naming-labels';

  let { naming }: { naming: Naming } = $props();
  const plan = $derived(naming.plan);
  const counts = $derived.by(() => {
    const total = { rename: 0, unchanged: 0, blocked: 0 };
    for (const entry of plan?.entries ?? []) total[entry.status]++;
    return total;
  });
  const result = $derived(naming.applyResult);
  const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? '' : 's'}`;
</script>

<section id="naming-plan" class="panel" aria-labelledby="naming-plan-title">
  <header class="panel-head">
    <h2 id="naming-plan-title">Rename plan</h2>
    <div class="plan-actions">
      <button class="button secondary" disabled={naming.planLoading || naming.applying} onclick={() => naming.loadPlan()}>
        {naming.planLoading ? 'Computing…' : 'Refresh plan'}
      </button>
      {#if naming.confirmingApply}
        <button class="button" disabled={naming.applying} onclick={() => naming.applyPlan()}>Confirm apply</button>
        <button class="button secondary" onclick={() => (naming.confirmingApply = false)}>Cancel</button>
      {:else}
        <button class="button" disabled={!counts.rename || naming.applying || naming.planLoading} onclick={() => (naming.confirmingApply = true)}>
          {naming.applying ? 'Applying…' : 'Apply renames'}
        </button>
      {/if}
    </div>
  </header>
  <p class="inline-note plan-note" role="note">
    Refreshing only previews: nothing is moved until you apply. Applying renames the files marked “Would rename” and moves their extras with them. It never overwrites an existing file, and adopted files always stay where they are.
  </p>
  {#if result}
    <p class="plan-summary" role="status" aria-label="Apply result">
      Renamed {plural(result.renamed.length, 'file')} · skipped {result.skipped.length}
    </p>
    {#if result.skipped.length}
      <ul class="plan-skips" aria-label="Skipped files">
        {#each result.skipped as skip (skip.mediaFileId)}
          <li>File {skip.mediaFileId}: {skipReasonLabels[skip.reason]}</li>
        {/each}
      </ul>
    {/if}
  {/if}
  {#if naming.planError}
    <p class="inline-error plan-note" role="alert">{naming.planError}</p>
  {/if}
  {#if plan}
    <p class="plan-summary" role="status">
      Using {naming.schemeName(plan.schemeId)} · {counts.rename} would rename · {counts.unchanged} unchanged · {counts.blocked} blocked
    </p>
    {#if plan.entries.length}
      <!-- The table scrolls horizontally; keyboard users need focus to scroll it (WCAG 2.1.1). -->
      <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
      <div class="preview-table" role="region" aria-label="Rename plan entries" tabindex="0">
        <table>
          <thead>
            <tr>
              <th scope="col">Kind</th>
              <th scope="col">Current path</th>
              <th scope="col">Proposed path</th>
              <th scope="col">Status</th>
              <th scope="col">Reason</th>
            </tr>
          </thead>
          <tbody>
            {#each plan.entries as entry (entry.mediaFileId)}
              <tr>
                <td>{planKindLabels[entry.kind]}</td>
                <td class="path">{entry.currentPath}</td>
                <td class="path">{entry.proposedPath || '—'}</td>
                <td><span class="pill" data-tone={planStatusTone[entry.status]}>{planStatusLabels[entry.status]}</span></td>
                <td>{entry.reason ? planReasonLabels[entry.reason] : '—'}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {:else}
      <p class="empty">No imported library files to plan.</p>
    {/if}
  {:else if naming.planLoading}
    <p class="empty" role="status">Computing the rename plan…</p>
  {/if}
</section>
