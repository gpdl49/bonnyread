<script lang="ts">
  import type { Schema } from '$lib/api';
  import { can } from './permissions';
  import { focusOnMount, type Security } from './security.svelte';
  import './security.css';

  let { security }: { security: Security } = $props();
  const groups = $derived(security.groups);
  const principal = $derived(security.principal);
  const visible = $derived(can(principal, 'media_management:read'));
  const canCreate = $derived(can(principal, 'media_management:create'));
  const canUpdate = $derived(can(principal, 'media_management:update'));
  const canDelete = $derived(can(principal, 'media_management:delete'));
  const busy = $derived(Boolean(groups.busy));
  const editTarget = $derived(groups.items.find((group) => group.id === groups.editing));
  const rootPaths = $derived(new Map(groups.roots.map((root) => [root.id, root.path])));

  const blank = () => ({ name: '', roots: [] as string[] });
  let draft = $state(blank());
  let edit = $state(blank());

  const input = (value: { name: string; roots: string[] }): Schema['LibraryGroupInput'] =>
    ({ name: value.name.trim(), rootFolderIds: [...value.roots] });

  function openEdit(group: Schema['LibraryGroup']) {
    edit = { name: group.name, roots: [...group.rootFolderIds] };
    groups.editing = group.id;
  }
</script>

{#snippet rootChoices(id: string, value: { roots: string[] })}
  <fieldset aria-describedby="{id}-hint">
    <legend>Root folders</legend>
    {#each groups.roots as root (root.id)}
      <label class="check">
        <input type="checkbox" checked={value.roots.includes(root.id)} disabled={busy} onchange={(event) => {
          value.roots = event.currentTarget.checked ? [...value.roots, root.id] : value.roots.filter((id) => id !== root.id);
        }} /><span class="mono">{root.path}</span>
      </label>
    {/each}
    <small id="{id}-hint" class="field-hint">
      {groups.roots.length ? 'Movies placed in the chosen root folders belong to this group.' : 'There are no root folders yet.'}
    </small>
  </fieldset>
{/snippet}

{#if visible}
  <section id="library-groups" class="panel security admin-panel" aria-labelledby="library-groups-title">
    <header class="panel-head"><h2 id="library-groups-title">Library groups</h2></header>
    <p class="panel-intro">
      A library group names a set of root folders. A role assignment limited to library groups covers only the media in
      their root folders.
    </p>
    {#if groups.error}
      <p class="security-message error" role="alert">{groups.error}</p>
    {:else if groups.notice}
      <p class="security-message" role="status">{groups.notice}</p>
    {/if}

    {#if groups.items.length}
      <!-- The table scrolls horizontally; keyboard users need focus to scroll it (WCAG 2.1.1, axe scrollable-region-focusable). -->
      <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
      <div class="data-table" role="region" aria-label="Library groups list" tabindex="0">
        <table>
          <caption class="visually-hidden">Library groups, by name</caption>
          <thead>
            <tr>
              <th scope="col">Name</th>
              <th scope="col">Root folders</th>
              <th scope="col">Updated</th>
              {#if canUpdate || canDelete}<th scope="col">Actions</th>{/if}
            </tr>
          </thead>
          <tbody>
            {#each groups.items as group (group.id)}
              <tr data-group={group.id}>
                <th scope="row">{group.name}</th>
                <td>
                  {#if group.rootFolderIds.length}
                    <ul class="assignment-list">
                      {#each group.rootFolderIds as id (id)}<li class="mono">{rootPaths.get(id) ?? id}</li>{/each}
                    </ul>
                  {:else}
                    None
                  {/if}
                </td>
                <td>{new Date(group.updatedAt).toLocaleString()}</td>
                {#if canUpdate || canDelete}
                  <td>
                    <div class="row-actions">
                      {#if canUpdate}
                        <button class="button secondary" disabled={busy} onclick={() => openEdit(group)}>
                          Edit<span class="visually-hidden"> {group.name}</span>
                        </button>
                      {/if}
                      {#if canDelete}
                        {#if groups.confirming === group.id}
                          <span class="confirm-text">Delete {group.name}?</span>
                          <button class="button danger" disabled={busy} onclick={() => groups.remove(group)}>
                            Confirm delete<span class="visually-hidden"> {group.name}</span>
                          </button>
                          <button class="button secondary" onclick={() => { groups.confirming = ''; }}>
                            Cancel<span class="visually-hidden"> delete {group.name}</span>
                          </button>
                        {:else}
                          <button class="button danger" disabled={busy} onclick={() => { groups.confirming = group.id; }}>
                            Delete<span class="visually-hidden"> {group.name}</span>
                          </button>
                        {/if}
                      {/if}
                    </div>
                  </td>
                {/if}
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {:else}
      <p class="empty">{groups.loaded ? 'No library groups.' : 'Loading library groups…'}</p>
    {/if}

    {#if canUpdate && editTarget}
      {#key editTarget.id}
        <div class="security-part">
          <form class="security-form" aria-labelledby="edit-group-title" onsubmit={async (event) => {
            event.preventDefault();
            await groups.update(editTarget, input(edit));
          }}>
            <h3 id="edit-group-title" tabindex="-1" {@attach focusOnMount}>Edit {editTarget.name}</h3>
            <label for="edit-group-name">Name</label>
            <input id="edit-group-name" bind:value={edit.name} autocomplete="off" minlength="1" maxlength="64" required
              disabled={busy} />
            {@render rootChoices('edit-group-roots', edit)}
            <div class="form-actions">
              <button class="button primary" disabled={busy}>
                {groups.busy.startsWith('update:') ? 'Saving…' : 'Save library group'}
              </button>
              <button type="button" class="button secondary" disabled={busy} onclick={() => { groups.editing = ''; }}>
                Cancel
              </button>
            </div>
          </form>
        </div>
      {/key}
    {/if}

    {#if canCreate}
      <div class="security-part">
        <form class="security-form" aria-labelledby="create-group-title" onsubmit={async (event) => {
          event.preventDefault();
          if (await groups.create(input(draft))) draft = blank();
        }}>
          <h3 id="create-group-title">Create a library group</h3>
          <label for="new-group-name">Name</label>
          <input id="new-group-name" bind:value={draft.name} autocomplete="off" minlength="1" maxlength="64" required
            disabled={busy} />
          {@render rootChoices('new-group-roots', draft)}
          <div class="form-actions">
            <button class="button primary" disabled={busy}>{groups.busy === 'create' ? 'Creating…' : 'Create library group'}</button>
          </div>
        </form>
      </div>
    {/if}
  </section>
{/if}

<style>
  label.check > span.mono { overflow-wrap: anywhere; }
</style>
