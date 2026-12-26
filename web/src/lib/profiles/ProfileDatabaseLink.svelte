<script lang="ts">
  import type { LinkInput, ProfileDatabases } from './pcd.svelte';

  let { pcd }: { pcd: ProfileDatabases } = $props();

  let open = $state(false);
  let name = $state('');
  let shortName = $state('');
  let repoUrl = $state('');
  let branch = $state('main');
  let strategy = $state<NonNullable<LinkInput['strategy']>>('override');
  let updatePolicy = $state<NonNullable<LinkInput['updatePolicy']>>('auto');
  let checkIntervalMin = $state(60);
  let accessToken = $state('');

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    const input: LinkInput = { name: name.trim(), shortName: shortName.trim(), repoUrl: repoUrl.trim(), branch: branch.trim() || 'main',
      strategy, updatePolicy, checkIntervalMin, ...(accessToken.trim() ? { accessToken: accessToken.trim() } : {}) };
    if (await pcd.link(input)) {
      open = false;
      name = shortName = repoUrl = accessToken = '';
      branch = 'main';
    }
  }
</script>

{#if pcd.canLink}
  {#if !open}
    <button class="button secondary" type="button" onclick={() => (open = true)}>Link a repository</button>
  {:else}
    <form class="pcd-link" aria-label="Link a profile database" onsubmit={submit}>
      <label>Name <input required maxlength="100" bind:value={name} /></label>
      <label>Short name <input required maxlength="32" bind:value={shortName} /></label>
      <label>Repository URL <input required type="url" inputmode="url" placeholder="https://github.com/owner/repo" bind:value={repoUrl} /></label>
      <label>Branch <input required maxlength="255" bind:value={branch} /></label>
      <label>Conflict strategy
        <select bind:value={strategy}>
          <option value="override">Override: your values win</option>
          <option value="align">Align: upstream wins</option>
          <option value="ask">Ask: conflicts wait for review</option>
        </select>
      </label>
      <label>Updates
        <select bind:value={updatePolicy}>
          <option value="auto">Pull automatically</option>
          <option value="notify">Check and notify only</option>
          <option value="frozen">Frozen</option>
        </select>
      </label>
      <label>Check every (minutes) <input type="number" min="5" max="10080" required bind:value={checkIntervalMin} /></label>
      <label>Access token <input type="password" autocomplete="off" maxlength="1024" placeholder="Only for private repositories" bind:value={accessToken} /></label>
      <p class="subtle">Anonymous access is tried first. The token is stored as a secret and never shown again.</p>
      <div class="profile-actions">
        <button class="button" type="submit" disabled={Boolean(pcd.busy)}>Link</button>
        <button class="button secondary" type="button" onclick={() => (open = false)}>Cancel</button>
      </div>
    </form>
  {/if}
{/if}
