<script lang="ts">
  import type { Schema } from '$lib/api';
  import type { ProfileDatabases, SettingsInput } from './pcd.svelte';

  let { pcd, db }: { pcd: ProfileDatabases; db: Schema['ProfileDatabase'] } = $props();

  const busy = $derived(Boolean(pcd.busy));
  const canUpdate = $derived(pcd.canResolve && Boolean(db.repoUrl));

  let editing = $state(false);
  let branch = $state('');
  let updatePolicy = $state<NonNullable<SettingsInput['updatePolicy']>>('auto');
  let strategy = $state<NonNullable<SettingsInput['strategy']>>('override');
  let checkIntervalMin = $state(60);
  let priority = $state<number | undefined>();
  let commit = $state('');
  let accessToken = $state('');
  let clearToken = $state(false);
  let authorName = $state('');
  let authorEmail = $state('');
  /** The database whose extension confirmation is open (PRF-068). */
  let confirmingExtension = $state<number>();

  async function addExtension() {
    await pcd.addExtension(db.id);
    confirmingExtension = undefined;
  }

  function startEdit() {
    branch = db.branch;
    updatePolicy = db.updatePolicy;
    strategy = db.strategy;
    checkIntervalMin = db.checkIntervalMin;
    priority = db.priority ?? undefined;
    accessToken = '';
    clearToken = false;
    authorName = db.gitAuthorName ?? '';
    authorEmail = db.gitAuthorEmail ?? '';
    editing = true;
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    const token = clearToken ? { accessToken: '' } : accessToken.trim() ? { accessToken: accessToken.trim() } : {};
    await pcd.saveSettings(db.id, { branch: branch.trim(), updatePolicy, strategy, checkIntervalMin, ...(priority ? { priority } : {}),
      ...token, gitAuthorName: authorName.trim(), gitAuthorEmail: authorEmail.trim() });
    if (!pcd.error) editing = false;
  }

  async function pin(event: SubmitEvent) {
    event.preventDefault();
    await pcd.pull(db.id, commit.trim());
    if (!pcd.error) commit = '';
  }

  const healthText = { ok: 'Healthy', update_blocked: 'Update blocked', error: 'Last pull failed' } as const;
  const policyText = { auto: 'Pull automatically', notify: 'Check and notify only', frozen: 'Frozen' } as const;
  const short = (sha: string | null | undefined) => (sha ? sha.slice(0, 12) : '—');
  const when = (iso: string | null | undefined) => (iso ? new Date(iso).toLocaleString() : 'never');
</script>

<section aria-labelledby="pcd-git-title">
  <h3 id="pcd-git-title">Repository of {db.name}</h3>
  <dl class="facts">
    <dt>Repository</dt><dd><code>{db.repoUrl ?? '—'}</code> · {db.branch}</dd>
    <dt>Health</dt>
    <dd><span class="pill" data-tone={db.health === 'ok' ? undefined : 'warn'}>{healthText[db.health]}</span>
      {#if db.lastError}<span class="subtle"> {db.lastError}</span>{/if}</dd>
    <dt>Pinned commit</dt><dd><code>{short(db.pinnedCommit)}</code>{#if db.schemaVersion}<span class="subtle"> · schema {db.schemaVersion}</span>{/if}</dd>
    <dt>Profilarr</dt>
    <dd>{#if db.profilarrCompatible}Compatible{:else}<span class="pill" data-tone="warn">Not Profilarr-compatible</span>
      <span class="subtle"> uses the bonnyread extension schema {db.extensionVersion}</span>{/if}</dd>
    <dt>Branch head</dt>
    <dd><code>{short(db.remoteHead)}</code> <span class="subtle">checked {when(db.checkedAt)}</span>
      {#if db.remoteHead && db.pinnedCommit && db.remoteHead !== db.pinnedCommit}<span class="pill" data-tone="warn">update available</span>{/if}</dd>
    <dt>Updates</dt><dd>{policyText[db.updatePolicy]} · every {db.checkIntervalMin} min</dd>
    <dt>Priority</dt><dd>{db.priority ?? '—'}</dd>
    <dt>Access token</dt><dd>{db.hasAccessToken ? 'Stored' : 'None (anonymous access)'}</dd>
    <dt>Publishing identity</dt><dd>{db.gitAuthorName ? `${db.gitAuthorName} <${db.gitAuthorEmail ?? ''}>` : 'Server default'}</dd>
  </dl>

  {#if canUpdate}
    <div class="profile-actions">
      <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.check(db.id)}>Check for updates</button>
      <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.pull(db.id)}>Pull now</button>
      <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.loadPreview(db.id)}>Preview update</button>
      <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.refresh(db.id)}>Refresh</button>
      {#if !editing}<button class="button secondary" type="button" disabled={busy} onclick={startEdit}>Edit settings</button>{/if}
    </div>
    <form class="pcd-pin" aria-label="Pin a commit" onsubmit={pin}>
      <label>Pin commit <input required pattern="[0-9a-f]{40}" placeholder="40-character commit hash" bind:value={commit} /></label>
      <button class="button secondary" type="submit" disabled={busy}>Pull this commit</button>
    </form>
    {#if editing}
      <form class="pcd-link" aria-label={`Settings of ${db.name}`} onsubmit={save}>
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
        <label>Priority <input type="number" min="1" bind:value={priority} /></label>
        <label>New access token <input type="password" autocomplete="off" maxlength="1024" disabled={clearToken} placeholder={db.hasAccessToken ? 'Leave empty to keep the stored token' : 'Only for private repositories'} bind:value={accessToken} /></label>
        {#if db.hasAccessToken}<label class="inline"><input type="checkbox" bind:checked={clearToken} /> Remove the stored token</label>{/if}
        <label>Git author name <input maxlength="255" bind:value={authorName} /></label>
        <label>Git author e-mail <input type="email" maxlength="255" bind:value={authorEmail} /></label>
        <div class="profile-actions">
          <button class="button" type="submit" disabled={busy}>Save settings</button>
          <button class="button secondary" type="button" onclick={() => (editing = false)}>Cancel</button>
        </div>
      </form>
    {/if}
  {/if}

  {#if pcd.preview}
    {@const p = pcd.preview}
    <section class="pcd-preview" aria-label="Update preview">
      <h4>Update preview <code>{short(p.fromCommit)}</code> → <code>{short(p.commit)}</code></h4>
      {#if p.status === 'queued'}
        <p class="subtle">Building… <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.loadPreview(db.id, p.commit ?? undefined)}>Check again</button></p>
      {:else if p.error}
        <p class="subtle" role="alert">{p.blocked ? 'This update would be blocked: ' : ''}{p.error}</p>
      {:else}
        <p class="subtle">Built {when(p.builtAt)} · {p.added} added, {p.changed} changed, {p.removed} removed, {p.detached} detached, {p.conflicts.length} new conflicts</p>
        {#if p.changes.length}
          <ul class="records">
            {#each p.changes as change (change.entityId)}
              <li class="record">
                <div class="record-top"><strong>{change.name}</strong>
                  <span class="subtle">{change.kind.replaceAll('_', ' ')} · {change.change}{change.oldName ? ` · was ${change.oldName}` : ''}</span></div>
                {#if change.fields.length}
                  <ul class="subtle">{#each change.fields as field (field.path)}<li><code>{field.path}</code>: {JSON.stringify(field.before) ?? '—'} → {JSON.stringify(field.after) ?? '—'}</li>{/each}</ul>
                {/if}
              </li>
            {/each}
          </ul>
          {#if p.truncated}<p class="subtle">Only the first 500 changes are shown.</p>{/if}
        {:else}
          <p class="empty">No entity changes.</p>
        {/if}
        {#if p.conflicts.length}
          <h5>New conflicts</h5>
          <ul class="subtle">{#each p.conflicts as c, i (i)}<li>{c.name} <code>{c.path}</code> ({c.layer}){c.reason ? `: ${c.reason}` : ''}</li>{/each}</ul>
        {/if}
        {#if p.profiles.length}
          <h5>Covered slots</h5>
          <ul class="subtle">{#each p.profiles as slot (slot.profileId)}
            <li>{slot.name} ({slot.mediaKind}): {slot.slots} slots, {slot.becomeMet} would meet the cutoff, {slot.becomeUnmet} would fall below it</li>
          {/each}</ul>
        {/if}
      {/if}
    </section>
  {/if}

  {#if pcd.canManage}
    {#if db.kind === 'git' && db.writable && db.profilarrCompatible}
      {#if confirmingExtension === db.id}
        <section aria-labelledby="pcd-extension-title">
          <h4 id="pcd-extension-title">Add the extension schema to {db.name}?</h4>
          <p>Adding the extension schema makes this database not Profilarr-compatible: Profilarr users of this repository can no longer apply it. The change is pushed to the repository as a commit.</p>
          {#if !db.hasAccessToken}<p class="subtle">An access token that can write to the repository is needed.</p>{/if}
          <div class="profile-actions">
            <button class="button" type="button" disabled={busy} onclick={addExtension}>Add and push</button>
            <button class="button secondary" type="button" onclick={() => (confirmingExtension = undefined)}>Cancel</button>
          </div>
        </section>
      {:else}
        <div class="profile-actions">
          <button class="button secondary" type="button" disabled={busy} onclick={() => (confirmingExtension = db.id)}>Add extension schema</button>
        </div>
      {/if}
    {/if}
    <div class="profile-actions">
      <button class="button secondary" type="button" disabled={busy}
        onclick={() => confirm(`Unlink “${db.name}”? Its entities are deleted.`) && pcd.unlink(db.id)}>Unlink database</button>
    </div>
    {#if pcd.unlinkBlocked?.databaseId === db.id}
      <p class="subtle" role="alert">{pcd.unlinkBlocked.detail}</p>
      <button class="button" type="button" disabled={busy} onclick={() => pcd.unlink(db.id, true)}>Move in-use profiles to Local and unlink</button>
    {/if}
  {/if}

  <h4>Pulls</h4>
  {#if pcd.pulls.length}
    <ul class="records">
      {#each pcd.pulls as pull (pull.id)}
        <li class="record">
          <div class="record-top">
            <strong>{pull.status.replaceAll('_', ' ')}</strong>
            <span class="subtle">{pull.trigger} · {when(pull.startedAt)} · <code>{short(pull.fromCommit)}</code> → <code>{short(pull.toCommit)}</code></span>
          </div>
          {#if pull.status === 'applied'}
            <p class="subtle">{pull.added} added, {pull.changed} changed, {pull.removed} removed, {pull.detached} detached, {pull.conflicts} conflicts</p>
          {/if}
          {#if pull.error}<p class="subtle">{pull.file ? `${pull.file}: ` : ''}{pull.error}</p>{/if}
          {#if pull.renames.length}
            <p class="subtle">Renamed: {pull.renames.map((r) => `${r.oldName} → ${r.newName}`).join(', ')}</p>
          {/if}
          {#if pull.notices.length}
            <ul class="subtle">{#each pull.notices as notice, i (i)}<li>{notice}</li>{/each}</ul>
          {/if}
        </li>
      {/each}
    </ul>
    {#if pcd.pullsCursor}
      <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.morePulls()}>More pulls</button>
    {/if}
  {:else}
    <p class="empty">No pulls yet.</p>
  {/if}
</section>
