<script lang="ts">
  import type { Schema } from '$lib/api';
  import { focusOnMount, type KeyDraft, type Security } from './security.svelte';

  let { security }: { security: Security } = $props();
  const blank: KeyDraft = { name: '', preset: '', permissions: '', serviceAccount: false, neverExpires: false, expiresOn: '' };
  let draft = $state<KeyDraft>({ ...blank });
  const busy = $derived(Boolean(security.busy));

  const presetLabels = {
    metrics: 'Metrics (metrics:read)',
    automation: 'Automation (library, activity and requests)'
  };

  function time(value: string | null) {
    return value ? new Date(value).toLocaleString() : 'Never';
  }

  // IAM-053: warn about a key that expires within two weeks or has expired.
  const warnDays = 14;
  const day = 86_400_000;
  function expiry(key: Schema['ApiKey']) {
    if (key.revokedAt || !key.expiresAt) return { expired: false, warning: '' };
    const left = new Date(key.expiresAt).getTime() - Date.now();
    if (left <= 0) return { expired: true, warning: 'Expired' };
    const days = Math.ceil(left / day);
    return { expired: false, warning: days <= warnDays ? `Expires in ${days} day${days === 1 ? '' : 's'}` : '' };
  }

  function select(event: FocusEvent) {
    (event.currentTarget as HTMLInputElement).select();
  }
</script>

<div class="security-part">
  <h3>API keys</h3>
  <p>Keys let apps call the API without your password. Send a key as <code>Authorization: Bearer</code> or
    <code>X-Api-Key</code>.</p>

  {#if security.created}
    <div class="new-secret">
      <h4>Copy your new API key</h4>
      <p>This is the only time the key for {security.created.name} is shown. Copy it now: it cannot be retrieved later.</p>
      {#if security.created.serviceAccount}
        <p class="field-hint" data-testid="service-account-scope">
          The service account {security.created.serviceAccount} has no scope yet, so this key can do nothing. Give it a
          Service account assignment under Users, Assignments.
        </p>
      {/if}
      <label for="api-key-secret">API key secret</label>
      <input id="api-key-secret" class="mono" value={security.created.secret} readonly onfocus={select}
        {@attach focusOnMount} />
      <div class="form-actions">
        <button class="button primary" onclick={() => security.dismissSecret()}>Done</button>
      </div>
    </div>
  {/if}

  {#if security.keys.length}
    <ul class="records" aria-label="API keys">
      {#each security.keys as key (key.id)}
        {@const expires = expiry(key)}
        <li class="record" data-key={key.id}>
          <div class="record-top">
            <strong>{key.name}</strong>
            {#if key.revokedAt}
              <span class="pill" data-tone="warn">Revoked</span>
            {:else if expires.expired}
              <span class="pill" data-tone="warn">Expired</span>
            {:else}
              <span class="pill" data-tone="good">Active</span>
              {#if expires.warning}<span class="pill" data-tone="warn">{expires.warning}</span>{/if}
            {/if}
            <span class="subtle">Starts with <code>{key.hint}</code></span>
          </div>
          <dl class="facts">
            <dt>Owner</dt><dd>{key.owner.username}{key.owner.kind === 'service' ? ' (service account)' : ''}</dd>
            <dt>Permissions</dt><dd>{#each key.permissions as permission, index (permission)}{index ? ', ' : ''}<code>{permission}</code>{/each}</dd>
            <dt>Created</dt><dd>{time(key.createdAt)}</dd>
            <dt>Last used</dt><dd>{time(key.lastUsedAt)}</dd>
            <dt>Expires</dt><dd>{time(key.expiresAt)}</dd>
            {#if key.revokedAt}<dt>Revoked</dt><dd>{time(key.revokedAt)}</dd>{/if}
          </dl>
          {#if !key.revokedAt}
            <div class="form-actions key-actions">
              {#if security.confirmingRevoke === key.id}
                <span class="confirm-text">Revoke {key.name}? Apps using it stop working immediately.</span>
                <button class="button danger" disabled={busy} onclick={() => security.revoke(key)}>
                  Confirm revoke<span class="visually-hidden"> {key.name}</span>
                </button>
                <button class="button secondary" onclick={() => { security.confirmingRevoke = ''; }}>Keep key</button>
              {:else}
                <button class="button danger" disabled={busy} onclick={() => { security.confirmingRevoke = key.id; }}>
                  Revoke<span class="visually-hidden"> {key.name}</span>
                </button>
              {/if}
            </div>
          {/if}
        </li>
      {/each}
    </ul>
  {:else}
    <p>{security.busy === 'load' ? 'Loading API keys…' : 'No API keys yet.'}</p>
  {/if}

  <form class="security-form" onsubmit={async (event) => {
    event.preventDefault();
    if (await security.createKey(draft)) draft = { ...blank };
  }}>
    <h4>Create an API key</h4>
    <label for="key-name">Key name</label>
    <input id="key-name" bind:value={draft.name} maxlength="64" required disabled={busy} />
    <label for="key-preset">Preset</label>
    <select id="key-preset" bind:value={draft.preset} disabled={busy}
      onchange={() => { draft.serviceAccount = Boolean(draft.preset); }}>
      <option value="">None: choose permissions</option>
      {#each Object.entries(presetLabels) as [value, label] (value)}
        <option {value}>{label}</option>
      {/each}
    </select>
    {#if !draft.preset}
      <label for="key-permissions">Permissions</label>
      <input id="key-permissions" bind:value={draft.permissions} required disabled={busy} class="mono"
        aria-describedby="key-permissions-hint" />
      <small id="key-permissions-hint" class="field-hint">
        Separate permissions with spaces or commas, for example <code>library:read</code>. They must be
        permissions you have.
      </small>
    {/if}
    <label class="check">
      <input type="checkbox" bind:checked={draft.serviceAccount} disabled={busy} aria-describedby="key-service-hint" />
      Service account
    </label>
    <small id="key-service-hint" class="field-hint">
      The key belongs to a new service account with only these permissions instead of to you. The account starts with
      no scope: the key can do nothing until a Service account assignment is added under Users.
    </small>
    {#if draft.serviceAccount}
      <label class="check">
        <input type="checkbox" bind:checked={draft.neverExpires} disabled={busy} />
        Never expires
      </label>
    {/if}
    {#if !(draft.serviceAccount && draft.neverExpires)}
      <label for="key-expires">Expires on (optional)</label>
      <input id="key-expires" type="date" bind:value={draft.expiresOn} disabled={busy} aria-describedby="key-expires-hint" />
      <small id="key-expires-hint" class="field-hint">Keys you own expire after one year unless you choose a date.</small>
    {/if}
    <div class="form-actions">
      <button class="button primary" disabled={busy}>{security.busy === 'create-key' ? 'Creating…' : 'Create key'}</button>
    </div>
  </form>
</div>
