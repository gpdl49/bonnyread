<script lang="ts">
  import { untrack } from 'svelte';
  import type { Draft, IssueField, Naming } from '$lib/naming.svelte';
  import { colonModeLabels, describeIssue, illegalModeLabels, rangeStyleLabels } from '$lib/naming-labels';

  let { naming, draft }: { naming: Naming; draft: Draft } = $props();
  const busy = $derived(Boolean(naming.busy));
  const colonModes = Object.keys(colonModeLabels) as (keyof typeof colonModeLabels)[];
  const illegalModes = Object.keys(illegalModeLabels) as (keyof typeof illegalModeLabels)[];
  const rangeStyles = Object.keys(rangeStyleLabels) as (keyof typeof rangeStyleLabels)[];
  const tv = $derived(naming.kind === 'tv');
  // Optional TV templates; empty selects the built-in one (IMP-097).
  const tvFields = [
    { field: 'seasonFolder', label: 'Season folder template', placeholder: 'Season {season}' },
    { field: 'specialsFolder', label: 'Specials folder template', placeholder: 'Specials' },
    { field: 'fileDaily', label: 'Daily episode file template', placeholder: '{Series Title} - {Air-Date} - {Episode Title}' },
    { field: 'fileAnime', label: 'Anime episode file template', placeholder: '{Series Title} - S{season:00}E{episode:00} - {Episode Title}' }
  ] as const;
  const samples = $derived(naming.preview?.samples ?? []);
  const errorCount = $derived(naming.preview?.issues.filter((issue) => issue.severity === 'error').length ?? 0);
  const warningCount = $derived(samples.reduce((total, sample) => total + sample.warnings.length, 0) +
    (naming.preview?.issues.filter((issue) => issue.severity === 'warning').length ?? 0));

  $effect(() => {
    void [draft.name, draft.templates.containerFolder, draft.templates.file, draft.options.rename,
      draft.options.colonMode, draft.options.colonCustom, draft.options.illegalMode, draft.options.rangeStyle,
      draft.templates.seasonFolder, draft.templates.specialsFolder, draft.templates.fileDaily, draft.templates.fileAnime];
    untrack(() => naming.draftChanged());
  });

  // Re-render the preview (debounced in the store) whenever a template or option changes.
  $effect(() => {
    void [draft.templates.containerFolder, draft.templates.file, draft.options.rename,
      draft.options.colonMode, draft.options.colonCustom, draft.options.illegalMode, draft.options.rangeStyle,
      draft.templates.seasonFolder, draft.templates.specialsFolder, draft.templates.fileDaily, draft.templates.fileAnime];
    untrack(() => naming.schedulePreview());
  });

  function invalid(field: IssueField) {
    return naming.issuesFor(field).some((issue) => issue.severity === 'error');
  }

  function describedBy(field: IssueField) {
    return naming.issuesFor(field).length ? `naming-${field}-issues` : undefined;
  }
</script>

{#snippet issues(field: IssueField)}
  {@const list = naming.issuesFor(field)}
  {#if list.length}
    <ul class="field-issues" id={`naming-${field}-issues`}>
      {#each list as issue (`${issue.severity}:${issue.code}:${issue.detail ?? ''}`)}
        <li data-severity={issue.severity}>
          <span class="pill" data-tone={issue.severity === 'error' ? 'warn' : 'neutral'}>
            {issue.severity === 'error' ? 'Error' : 'Warning'}
          </span>
          {describeIssue(issue.code)} <code>{issue.code}</code>{#if issue.detail}<span> · {issue.detail}</span>{/if}
        </li>
      {/each}
    </ul>
  {/if}
{/snippet}

<section id="naming-editor" class="panel" aria-labelledby="naming-editor-title">
  <header class="panel-head">
    <h2 id="naming-editor-title">{draft.mode === 'create' ? 'New' : 'Edit'} {tv ? 'TV' : 'movie'} scheme</h2>
    {#if draft.mode === 'edit'}<span class="count">Version {draft.version}</span>{/if}
  </header>
  <form class="panel-body" onsubmit={(event) => {
    event.preventDefault();
    void naming.save();
  }}>
    {#if naming.conflict}
      <p class="inline-error" role="alert">{naming.conflict}</p>
    {/if}
    {#if naming.stale}
      <div class="inline-note" role="status">
        {naming.stale}
        {#if draft.mode === 'edit' && !naming.stale.includes('deleted')}
          <button type="button" class="button secondary" disabled={busy} onclick={() => naming.reloadDraft()}>
            Load latest version
          </button>
        {/if}
      </div>
    {/if}
    {#if naming.saveError}
      <p class="inline-error" role="alert">{naming.saveError}</p>
    {/if}

    <label for="naming-name">Name</label>
    <input id="naming-name" bind:value={draft.name} maxlength="64" required autocomplete="off"
      aria-invalid={invalid('name')} aria-describedby={describedBy('name')} />
    {@render issues('name')}

    <label for="naming-folder">{tv ? 'Series folder template' : 'Movie folder template'}</label>
    <input id="naming-folder" class="template-input" bind:value={draft.templates.containerFolder} spellcheck="false"
      autocomplete="off" aria-invalid={invalid('containerFolder')} aria-describedby={describedBy('containerFolder')} />
    {@render issues('containerFolder')}

    <label for="naming-file">{tv ? 'Episode file template' : 'File template'}</label>
    <input id="naming-file" class="template-input" bind:value={draft.templates.file} spellcheck="false"
      autocomplete="off" aria-invalid={invalid('file')} aria-describedby={describedBy('file')} />
    {@render issues('file')}

    {#if tv}
      {#each tvFields as entry (entry.field)}
        <label for={`naming-${entry.field}`}>{entry.label} <span class="subtle">(optional)</span></label>
        <input id={`naming-${entry.field}`} class="template-input" bind:value={draft.templates[entry.field]} spellcheck="false"
          autocomplete="off" placeholder={entry.placeholder} aria-invalid={invalid(entry.field)}
          aria-describedby={describedBy(entry.field)} />
        {@render issues(entry.field)}
      {/each}
    {/if}

    <fieldset aria-describedby={describedBy('options')}>
      <legend>Options</legend>
      <label class="check" for="naming-rename">
        <input id="naming-rename" type="checkbox" bind:checked={draft.options.rename} />
        Rename files (off keeps the release file name under the folder)
      </label>
      <label for="naming-colon">Colons</label>
      <select id="naming-colon" bind:value={draft.options.colonMode}>
        {#each colonModes as mode (mode)}<option value={mode}>{colonModeLabels[mode]}</option>{/each}
      </select>
      {#if draft.options.colonMode === 'custom'}
        <label for="naming-colon-custom">Colon replacement</label>
        <input id="naming-colon-custom" bind:value={draft.options.colonCustom} maxlength="8" autocomplete="off" />
      {/if}
      <label for="naming-illegal">Illegal characters</label>
      <select id="naming-illegal" bind:value={draft.options.illegalMode}>
        {#each illegalModes as mode (mode)}<option value={mode}>{illegalModeLabels[mode]}</option>{/each}
      </select>
      {#if tv}
        <label for="naming-range">Multi-episode style</label>
        <select id="naming-range" bind:value={draft.options.rangeStyle}>
          <option value={undefined}>Default ({rangeStyleLabels.prefixed_range})</option>
          {#each rangeStyles as style (style)}<option value={style}>{rangeStyleLabels[style]}</option>{/each}
        </select>
      {/if}
    </fieldset>
    {@render issues('options')}
    {#if naming.generalIssues.length}
      <ul class="field-issues">
        {#each naming.generalIssues as issue (`${issue.severity}:${issue.code}:${issue.detail ?? ''}`)}
          <li data-severity={issue.severity}>
            <span class="pill" data-tone={issue.severity === 'error' ? 'warn' : 'neutral'}>
              {issue.severity === 'error' ? 'Error' : 'Warning'}
            </span>
            {describeIssue(issue.code)} <code>{issue.code}</code>{#if issue.detail}<span> · {issue.detail}</span>{/if}
          </li>
        {/each}
      </ul>
    {/if}

    <section class="naming-preview" aria-labelledby="naming-preview-title">
      <h3 id="naming-preview-title">Preview</h3>
      <p class="subtle" aria-live="polite">
        {#if naming.previewState === 'loading'}
          Rendering preview…
        {:else if naming.previewState === 'error'}
          Preview unavailable: {naming.previewError}
        {:else if naming.previewState === 'ready'}
          {samples.length} sample path{samples.length === 1 ? '' : 's'}{errorCount ? ` · ${errorCount} error${errorCount === 1 ? '' : 's'}` : ''}{warningCount ? ` · ${warningCount} warning${warningCount === 1 ? '' : 's'}` : ''}. Nothing is saved until you save the scheme.
        {/if}
      </p>
      {#if samples.length}
        <ul class="sample-paths">
          {#each samples as sample, index (index)}
            <li>
              <div class="record-top">
                <span class="pill">{sample.source === 'catalog' ? 'Catalog' : 'Sample'}</span>
                <span class="subtle">{sample.title} ({sample.year})</span>
              </div>
              {#if sample.path}
                <code class="file-path sample-path">{sample.path}</code>
              {:else}
                <span class="field-issues"><span class="pill" data-tone="warn">No usable path</span></span>
              {/if}
              {#if sample.warnings.length}
                <ul class="reasons">
                  {#each sample.warnings as warning, w (w)}<li><code>{warning}</code></li>{/each}
                </ul>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    </section>

    <div class="form-actions">
      <button class="button primary" disabled={busy}>
        {naming.busy === 'save' ? 'Saving…' : draft.mode === 'create' ? 'Create scheme' : 'Save scheme'}
      </button>
      <button type="button" class="button secondary" onclick={() => naming.cancelEdit()}>Cancel</button>
    </div>
  </form>
</section>
