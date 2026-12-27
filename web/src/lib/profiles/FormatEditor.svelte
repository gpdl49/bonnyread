<script lang="ts">
  import type { FormatDraft, Profiles } from './profiles.svelte';
  import { conditionKind, conditionTypes } from './labels';
  import FormatTestResults from './FormatTestResults.svelte';

  let { profiles, draft }: { profiles: Profiles; draft: FormatDraft } = $props();
  const busy = $derived(Boolean(profiles.busy));
  const creating = $derived(draft.id === undefined);
</script>

<section id="format-editor" class="panel" aria-labelledby="format-editor-title">
  <header class="panel-head">
    <h2 id="format-editor-title">{creating ? 'New custom format' : 'Edit custom format'}</h2>
  </header>
  <form class="panel-body" onsubmit={(event) => { event.preventDefault(); void profiles.saveFormat(); }}>
    <label for="format-name">Name</label>
    <input id="format-name" bind:value={draft.name} required maxlength="128" />
    <label for="format-description">Description <span class="subtle">(optional)</span></label>
    <input id="format-description" bind:value={draft.description} maxlength="500" />
    <label class="check"><input type="checkbox" bind:checked={draft.includeInRename} /> Include in file names</label>

    {#each draft.conditions as condition, index (condition.key)}
      {@const kind = conditionKind(condition.type)}
      {@const id = `format-condition-${condition.key}`}
      <fieldset>
        <legend>Condition {index + 1}</legend>
        <label for={`${id}-name`}>Condition name</label>
        <input id={`${id}-name`} bind:value={condition.name} required maxlength="128" />
        <label for={`${id}-type`}>Type</label>
        <select id={`${id}-type`} bind:value={condition.type}>
          {#each conditionTypes as entry (entry.type)}<option value={entry.type}>{entry.label}</option>{/each}
        </select>
        {#if kind === 'text'}
          <label for={`${id}-text`}>Patterns</label>
          <textarea id={`${id}-text`} class="pattern-input" rows="2" bind:value={condition.text}
            aria-describedby={`${id}-hint`} spellcheck="false"></textarea>
          <p id={`${id}-hint`} class="subtle">.NET regular expressions, one per line. Any match satisfies the condition.</p>
        {:else if kind === 'values'}
          <label for={`${id}-text`}>Values</label>
          <input id={`${id}-text`} bind:value={condition.text} aria-describedby={`${id}-hint`} />
          <p id={`${id}-hint`} class="subtle">Separate values with commas, for example <code>h265, av1</code>.</p>
        {:else}
          <div class="number-fields">
            <div>
              <label for={`${id}-min`}>Minimum</label>
              <input id={`${id}-min`} type="number" bind:value={condition.min} />
            </div>
            <div>
              <label for={`${id}-max`}>Maximum</label>
              <input id={`${id}-max`} type="number" bind:value={condition.max} />
            </div>
          </div>
        {/if}
        <label class="check"><input type="checkbox" bind:checked={condition.negate} /> Negate</label>
        <label class="check"><input type="checkbox" bind:checked={condition.required} /> Required</label>
        <button class="button danger" type="button" disabled={busy} onclick={() => profiles.removeCondition(condition.key)}>
          Remove condition {index + 1}
        </button>
      </fieldset>
    {/each}
    <button class="button secondary" type="button" disabled={busy} onclick={() => profiles.addCondition()}>Add condition</button>

    <fieldset class="format-test-input">
      <legend>Test these conditions</legend>
      <label for="format-test-titles">Release titles</label>
      <textarea id="format-test-titles" rows="3" bind:value={profiles.testTitles} spellcheck="false"
        aria-describedby="format-test-hint"></textarea>
      <p id="format-test-hint" class="subtle">One per line. Parsed and evaluated as evaluation would, without saving.</p>
      <label for="format-test-domain">Parse as</label>
      <select id="format-test-domain" bind:value={profiles.testDomain}>
        <option value="movie">Movie</option>
        <option value="tv">TV</option>
      </select>
      <button class="button secondary" type="button" disabled={busy} onclick={() => profiles.testFormatDraft()}>Test conditions</button>
      {#if profiles.formatTest?.key === 'draft'}<FormatTestResults test={profiles.formatTest} />{/if}
    </fieldset>

    {#if profiles.formatError}
      <p class="inline-error" role="alert">{profiles.formatError}</p>
    {/if}
    <div class="form-actions">
      <button class="button primary" disabled={busy}>{creating ? 'Create custom format' : 'Save custom format'}</button>
      <button class="button secondary" type="button" disabled={busy} onclick={() => profiles.cancelFormat()}>Cancel</button>
    </div>
  </form>
</section>
