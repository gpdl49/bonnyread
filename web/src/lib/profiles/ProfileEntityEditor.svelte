<script lang="ts">
  import { newPathProblem } from './entity-edit';
  import type { ProfileDatabases } from './pcd.svelte';

  let { pcd }: { pcd: ProfileDatabases } = $props();

  const busy = $derived(Boolean(pcd.busy));
  const editor = $derived(pcd.editor);
  const entity = $derived(pcd.entity);
  const saving = $derived(pcd.writing?.action === 'save' ? pcd.writing : undefined);
  const listed = $derived(new Set(editor?.rows.map((row) => row.path) ?? []));
  // Server problems for a path the draft does not list, such as an object a nested path belongs to.
  const unlisted = $derived(editor ? Object.entries(editor.problems).filter(([path]) => !listed.has(path)) : []);

  let newPath = $state('');
  let newValue = $state('');
  let addProblem = $state('');

  function fieldId(index: number) {
    return `pcd-edit-${editor?.entityId}-${index}`;
  }

  function add(event: SubmitEvent) {
    event.preventDefault();
    if (!editor) return;
    addProblem = newPathProblem(editor.rows, newPath);
    if (addProblem) return;
    editor.rows.push({ path: newPath, text: newValue.trim() || 'null', removed: false });
    newPath = '';
    newValue = '';
  }

  function review(event: SubmitEvent) {
    event.preventDefault();
    pcd.reviewEdit();
  }

  function forget(index: number) {
    editor?.rows.splice(index, 1);
  }
</script>

{#if editor && entity}
  <form class="pcd-editor" aria-label={`Edit local values of ${entity.name}`} onsubmit={review} novalidate>
    <p class="subtle">
      Edits are stored in your local layer on top of upstream; upstream values are not changed and a reset restores them.
      Enter each value as JSON. Removing a path removes it from the effective entity.
    </p>
    {#if editor.general.length || unlisted.length}
      <ul class="pcd-problems" aria-label="Problems with this edit">
        {#each editor.general as message, i (i)}<li>{message}</li>{/each}
        {#each unlisted as [path, messages] (path)}<li><code>{path}</code>: {messages.join(' ')}</li>{/each}
      </ul>
    {/if}
    <ul class="pcd-edit-rows">
      {#each editor.rows as row, index (row.path)}
        {@const problems = editor.problems[row.path]}
        {@const id = fieldId(index)}
        <li data-removed={row.removed ? 'true' : undefined} data-invalid={problems ? 'true' : undefined}>
          <label for={id}><code>{row.path}</code>{#if row.original === undefined} <span class="pill">new</span>{/if}</label>
          <input {id} class="pattern-input" type="text" spellcheck="false" autocomplete="off" bind:value={row.text}
            disabled={busy || row.removed || Boolean(saving)} aria-invalid={problems ? 'true' : undefined}
            aria-describedby={problems ? `${id}-problem` : undefined} />
          {#if row.original === undefined}
            <button class="button secondary" type="button" disabled={busy || Boolean(saving)} onclick={() => forget(index)}>
              Discard<span class="visually-hidden"> new path {row.path}</span>
            </button>
          {:else}
            <label class="check"><input type="checkbox" bind:checked={row.removed} disabled={busy || Boolean(saving)} />
              Remove<span class="visually-hidden"> {row.path}</span></label>
          {/if}
          {#if problems}<p class="field-problem" id={`${id}-problem`}>{problems.join(' ')}</p>{/if}
        </li>
      {/each}
    </ul>
    {#if !saving}
      <div class="profile-actions">
        <button class="button" type="submit" disabled={busy}>Review changes</button>
        <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.cancelEdit()}>Cancel editing</button>
      </div>
    {/if}
  </form>

  {#if !saving}
    <form class="pcd-add" aria-label={`Add a path to ${entity.name}`} onsubmit={add} novalidate>
      <label>Path <input class="pattern-input" type="text" bind:value={newPath} spellcheck="false" autocomplete="off" disabled={busy}
        maxlength="512" aria-invalid={addProblem ? 'true' : undefined} aria-describedby={addProblem ? 'pcd-add-problem' : undefined} /></label>
      <label>Value (JSON) <input class="pattern-input" type="text" bind:value={newValue} spellcheck="false" autocomplete="off" disabled={busy} /></label>
      <button class="button secondary" type="submit" disabled={busy}>Add path</button>
      {#if addProblem}<p class="field-problem" id="pcd-add-problem">{addProblem}</p>{/if}
    </form>
  {/if}

  {#if saving}
    <div class="pcd-confirm" role="group" aria-label={`Confirm saving local values of ${saving.entityName}`}>
      <p class="confirm-text">
        {saving.changes.length === 1 ? 'This change is' : `These ${saving.changes.length} changes are`} stored in your local layer
        and take effect over upstream. Reviewed at revision {saving.revision}.
      </p>
      <ul class="pcd-changes">
        {#each saving.changes as change (change.path)}
          <li data-kind={change.kind}>
            <code>{change.path}</code>:
            {#if change.kind === 'changed'}<code>{change.before}</code> → <code>{change.after}</code>
            {:else if change.kind === 'removed'}removed (was <code>{change.before}</code>)
            {:else}added as <code>{change.after}</code>{/if}
          </li>
        {/each}
      </ul>
      <button class="button" type="button" disabled={busy} onclick={() => pcd.write()}>Confirm save</button>
      <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.cancelWrite()}>Back to editing</button>
    </div>
  {/if}
{/if}
