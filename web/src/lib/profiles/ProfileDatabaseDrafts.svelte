<script lang="ts">
  import { untrack } from 'svelte';
  import type { Schema } from '$lib/api';
  import type { ProfileDatabases } from './pcd.svelte';

  // Drafts and publishing (07-profiles PRF-056..063): list the draft-layer
  // patches, discard some, publish the selection (its dependencies are
  // added by the server), or publish the Local database to a new repository.
  let { pcd, db }: { pcd: ProfileDatabases; db: Schema['ProfileDatabase'] } = $props();

  const busy = $derived(Boolean(pcd.busy));
  const isLocal = $derived(db.kind === 'local');
  let selected = $state<number[]>([]);
  let message = $state('');
  let repo = $state({ name: '', shortName: '', repoUrl: '', branch: 'main', accessToken: '' });

  // Reload only when the database or the publish right changes. loadDrafts
  // reads and writes pcd.busy, so tracking it would reload in a loop and keep
  // every PCD control disabled.
  $effect(() => {
    const id = db.id;
    if (pcd.canPublish) untrack(() => void pcd.loadDrafts(id));
  });

  const describeDraft = (d: Schema['ProfileDraft']) =>
    d.patch.path === 'create' ? 'create' : d.patch.path === 'delete' ? 'delete' : `${d.patch.op} ${d.patch.path}`;

  async function publish(event: SubmitEvent) {
    event.preventDefault();
    await pcd.publish(db.id, message.trim(), selected);
    if (!pcd.error) {
      message = '';
      selected = [];
    }
  }

  async function publishRepository(event: SubmitEvent) {
    event.preventDefault();
    const token = repo.accessToken.trim();
    await pcd.publishRepository(db.id, { name: repo.name.trim(), shortName: repo.shortName.trim(), repoUrl: repo.repoUrl.trim(),
      branch: repo.branch.trim() || 'main', ...(token ? { accessToken: token } : {}) });
    if (!pcd.error) repo = { name: '', shortName: '', repoUrl: '', branch: 'main', accessToken: '' };
  }
</script>

{#if pcd.canPublish}
  <section aria-labelledby="pcd-drafts-title">
    <h3 id="pcd-drafts-title">Drafts in {db.name}</h3>
    {#if !isLocal && !db.writable}
      <p class="subtle">This database does not take drafts. An administrator can make it writable in its settings.</p>
    {:else if pcd.drafts.length === 0}
      <p class="subtle">No drafts.</p>
    {:else}
      <ul class="records">
        {#each pcd.drafts as draft (draft.patchId)}
          <li class="record">
            <label>
              <input type="checkbox" value={draft.patchId} bind:group={selected} />
              {draft.entityName} <span class="subtle">· {describeDraft(draft)}{draft.patch.state === 'pending' ? ' · pending' : ''}</span>
            </label>
          </li>
        {/each}
      </ul>
      <div class="profile-actions">
        <button class="button secondary" type="button" disabled={busy || selected.length === 0}
          onclick={() => pcd.discardDrafts(db.id, selected).then(() => (selected = []))}>Discard selected</button>
      </div>
      {#if !isLocal}
        <form aria-label="Publish drafts" onsubmit={publish}>
          <label>Message <input required maxlength="200" bind:value={message} placeholder="What these drafts change" /></label>
          <button class="button" type="submit" disabled={busy}>{selected.length ? `Publish ${selected.length} selected` : 'Publish all drafts'}</button>
          <p class="subtle">Publishing pushes one op file directly to {db.branch}. Drafts the selected ones depend on are included.</p>
        </form>
      {/if}
    {/if}
    {#if isLocal && pcd.canManage && pcd.drafts.length > 0}
      <form aria-label="Publish to repository" onsubmit={publishRepository}>
        <h4>Publish to repository…</h4>
        <p class="subtle">The repository must be empty. Local becomes a git database under the new name, keeping every entity, and a new empty Local database is created.</p>
        <label>Name <input required maxlength="100" bind:value={repo.name} /></label>
        <label>Short name <input required maxlength="32" bind:value={repo.shortName} /></label>
        <label>Repository URL <input required type="url" placeholder="https://" bind:value={repo.repoUrl} /></label>
        <label>Branch <input maxlength="255" bind:value={repo.branch} /></label>
        <label>Access token <input type="password" autocomplete="off" bind:value={repo.accessToken} /></label>
        <button class="button" type="submit" disabled={busy}>Publish to repository</button>
      </form>
    {/if}
  </section>
{/if}
