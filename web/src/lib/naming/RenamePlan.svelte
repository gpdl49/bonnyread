<script lang="ts">
  import type { Naming } from '$lib/naming.svelte';
  import { planReasonLabels, planStatusLabels, planStatusTone } from '$lib/naming-labels';

  let { naming }: { naming: Naming } = $props();
  const plan = $derived(naming.plan);
  const counts = $derived.by(() => {
    const total = { rename: 0, unchanged: 0, blocked: 0 };
    for (const entry of plan?.entries ?? []) total[entry.status]++;
    return total;
  });
</script>

<section id="naming-plan" class="panel" aria-labelledby="naming-plan-title">
  <header class="panel-head">
    <h2 id="naming-plan-title">Rename plan</h2>
    <button class="button secondary" disabled={naming.planLoading} onclick={() => naming.loadPlan()}>
      {naming.planLoading ? 'Computing…' : 'Refresh plan'}
    </button>
  </header>
  <p class="inline-note plan-note" role="note">
    Read-only preview: nothing is moved or renamed. Bonnyread cannot apply renames yet, and adopted files always stay where they are.
  </p>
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
              <th scope="col">Current path</th>
              <th scope="col">Proposed path</th>
              <th scope="col">Status</th>
              <th scope="col">Reason</th>
            </tr>
          </thead>
          <tbody>
            {#each plan.entries as entry (entry.mediaFileId)}
              <tr>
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
