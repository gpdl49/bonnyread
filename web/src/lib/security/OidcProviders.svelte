<script lang="ts">
  import { base } from '$app/paths';
  import { createAPI, describe, read, request, type Schema } from '$lib/api';
  import { formatGroupRules, parseGroupRules } from './oidc';
  import { isOwner, roleLabels } from './permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  const roles: Schema['AssignableRole'][] = ['admin', 'manager', 'member', 'requester', 'viewer'];

  type Draft = {
    id: string; slug: string; displayName: string; issuer: string; clientId: string; clientSecret: string;
    clearSecret: boolean; scopes: string; usernameClaim: string; groupsClaim: string; otherClaims: Pick<Schema['OidcClaimMap'], 'displayName' | 'email' | 'emailVerified'>; defaultRole: '' | Schema['AssignableRole'];
    jit: boolean; rules: string; caCertificates: string; hasClientSecret: boolean;
  };
  const blank = (): Draft => ({
    id: '', slug: '', displayName: '', issuer: '', clientId: '', clientSecret: '', clearSecret: false,
    scopes: 'openid profile email', usernameClaim: 'preferred_username', groupsClaim: 'groups',
    otherClaims: { displayName: 'name', email: 'email', emailVerified: 'email_verified' }, defaultRole: '',
    jit: true, rules: '', caCertificates: '', hasClientSecret: false
  });

  let providers = $state<Schema['OidcProvider'][]>([]);
  let draft = $state<Draft>();
  let fetched = $state(false);
  let busy = $state(false);
  let error = $state('');
  let status = $state('');
  const visible = $derived(isOwner(principal));

  $effect(() => {
    if (!visible) {
      fetched = false;
      providers = [];
      draft = undefined;
      return;
    }
    if (fetched) return;
    fetched = true;
    void run(load);
  });

  async function run(work: () => Promise<void>) {
    if (busy) return;
    busy = true;
    error = '';
    status = '';
    try { await work(); }
    catch (cause) { error = describe(cause); }
    finally { busy = false; }
  }

  async function load() {
    providers = (await read(api.GET('/api/v1/auth/oidc-providers'))).items;
  }

  function edit(provider: Schema['OidcProvider']) {
    draft = {
      ...blank(), id: provider.id, slug: provider.slug, displayName: provider.displayName, issuer: provider.issuer,
      clientId: provider.clientId, scopes: provider.scopes.join(' '), usernameClaim: provider.claims.username ?? '',
      groupsClaim: provider.claims.groups ?? '',
      otherClaims: { displayName: provider.claims.displayName, email: provider.claims.email, emailVerified: provider.claims.emailVerified },
      defaultRole: provider.defaultRole ?? '', jit: provider.jit,
      rules: formatGroupRules(provider.groupRules), caCertificates: provider.caCertificates ?? '',
      hasClientSecret: provider.hasClientSecret
    };
  }

  function input(d: Draft): Schema['OidcProviderInput'] {
    const body: Schema['OidcProviderInput'] = {
      slug: d.slug.trim(), displayName: d.displayName.trim(), issuer: d.issuer.trim(), clientId: d.clientId.trim(),
      scopes: d.scopes.split(/\s+/).filter(Boolean), jit: d.jit, groupRules: parseGroupRules(d.rules),
      claims: { ...d.otherClaims, username: d.usernameClaim.trim(), groups: d.groupsClaim.trim() },
      ...(d.caCertificates.trim() ? { caCertificates: d.caCertificates.trim() } : {}),
      ...(d.defaultRole ? { defaultRole: d.defaultRole } : {})
    };
    // An empty field keeps the stored secret on edit; "public client" clears it.
    if (d.clearSecret) body.clientSecret = null;
    else if (d.clientSecret) body.clientSecret = d.clientSecret;
    return body;
  }

  async function save() {
    if (!draft) return;
    const body = input(draft);
    const saved = draft.id
      ? await read(api.PUT('/api/v1/auth/oidc-providers/{providerId}', { params: { path: { providerId: draft.id } }, body }))
      : await read(api.POST('/api/v1/auth/oidc-providers', { body }));
    draft = undefined;
    await load();
    status = `Saved ${saved.displayName}. Register ${saved.redirectUri} as the redirect URI at the provider.`;
  }

  async function remove(provider: Schema['OidcProvider']) {
    if (!confirm(`Delete ${provider.displayName}? Users linked to it can no longer sign in with it, and the roles its groups gave them are removed.`)) return;
    await request(api.DELETE('/api/v1/auth/oidc-providers/{providerId}', { params: { path: { providerId: provider.id } } }));
    await load();
    status = `Deleted ${provider.displayName}.`;
  }
</script>

{#if visible}
  <section id="oidc-providers" class="panel" aria-labelledby="oidc-providers-title">
    <header class="panel-head">
      <h2 id="oidc-providers-title">Single sign-on</h2>
      {#if !draft}<button class="button secondary" disabled={busy} onclick={() => { draft = blank(); }}>Add provider</button>{/if}
    </header>
    <p class="panel-intro">
      OpenID Connect providers let people sign in with an existing account. Group rules map provider groups to roles
      at every sign-in. A sign-in matching no rule uses the default role; with no default role it is refused.
      Rules can never grant Owner.
    </p>
    {#if error}<p class="banner error" role="alert">{error}</p>{/if}
    {#if status}<p class="banner" role="status">{status}</p>{/if}
    {#if draft}
      <form class="oidc-form" aria-label={draft.id ? 'Edit provider' : 'Add provider'} onsubmit={(event) => {
        event.preventDefault();
        void run(save);
      }}>
        <label for="oidc-name">Display name</label>
        <input id="oidc-name" bind:value={draft.displayName} maxlength="128" required disabled={busy} />
        <label for="oidc-slug">Slug</label>
        <input id="oidc-slug" bind:value={draft.slug} maxlength="64" pattern="[a-z0-9]([a-z0-9-]*[a-z0-9])?" required disabled={busy} />
        <label for="oidc-issuer">Issuer URL</label>
        <input id="oidc-issuer" type="url" bind:value={draft.issuer} maxlength="512" required disabled={busy} placeholder="https://auth.example.com/realms/home" />
        <label for="oidc-client">Client ID</label>
        <input id="oidc-client" bind:value={draft.clientId} maxlength="512" required disabled={busy} />
        <label for="oidc-secret">Client secret</label>
        <input id="oidc-secret" type="password" bind:value={draft.clientSecret} autocomplete="off" disabled={busy || draft.clearSecret}
          placeholder={draft.hasClientSecret ? 'Saved; leave empty to keep' : ''} />
        {#if draft.hasClientSecret}
          <label class="check"><input type="checkbox" bind:checked={draft.clearSecret} disabled={busy} /> Public client (remove the saved secret)</label>
        {/if}
        <label for="oidc-scopes">Scopes</label>
        <input id="oidc-scopes" bind:value={draft.scopes} disabled={busy} />
        <label for="oidc-username">Username claim</label>
        <input id="oidc-username" bind:value={draft.usernameClaim} required disabled={busy} />
        <label for="oidc-groups">Groups claim</label>
        <input id="oidc-groups" bind:value={draft.groupsClaim} disabled={busy} placeholder="groups or realm_access.roles" />
        <label for="oidc-rules">Group rules, one “group = role” per line</label>
        <textarea id="oidc-rules" bind:value={draft.rules} rows="4" disabled={busy}></textarea>
        <label for="oidc-default">Default role</label>
        <select id="oidc-default" bind:value={draft.defaultRole} disabled={busy}>
          <option value="">None (refuse sign-in)</option>
          {#each roles as role (role)}<option value={role}>{roleLabels[role]}</option>{/each}
        </select>
        <label class="check"><input type="checkbox" bind:checked={draft.jit} disabled={busy} /> Create accounts at first sign-in</label>
        <label for="oidc-ca">CA certificates (PEM, optional)</label>
        <textarea id="oidc-ca" bind:value={draft.caCertificates} rows="3" disabled={busy}></textarea>
        <div class="actions">
          <button class="button primary" type="submit" disabled={busy}>{busy ? 'Saving…' : 'Save provider'}</button>
          <button class="button secondary" type="button" disabled={busy} onclick={() => { draft = undefined; }}>Cancel</button>
        </div>
      </form>
    {:else if providers.length}
      <ul class="oidc-list">
        {#each providers as provider (provider.id)}
          <li>
            <div>
              <strong>{provider.displayName}</strong> <small>{provider.slug}</small>
              <p class="field-hint">{provider.issuer} · {provider.groupRules.length} group rules ·
                {provider.defaultRole ? `default ${roleLabels[provider.defaultRole]}` : 'no default role'}</p>
              <p class="field-hint">Redirect URI: <code>{provider.redirectUri}</code></p>
              {#if !provider.healthy}<p class="banner error">Unavailable: {provider.healthDetail}</p>{/if}
            </div>
            <div class="actions">
              <button class="button secondary" disabled={busy} onclick={() => edit(provider)}>Edit</button>
              <button class="button secondary" disabled={busy} onclick={() => void run(() => remove(provider))}>Delete</button>
            </div>
          </li>
        {/each}
      </ul>
    {:else if fetched && !busy}
      <p class="empty">No providers configured.</p>
    {/if}
  </section>
{/if}

<style>
  .oidc-form { display: grid; gap: 0.5rem; max-width: 40rem; padding: 0 18px 18px; }
  .oidc-form .check { display: flex; align-items: center; gap: 0.5rem; }
  .oidc-form .check input { width: auto; min-height: auto; }
  .oidc-list { list-style: none; margin: 0; padding: 0 18px 18px; display: grid; gap: 0.75rem; }
  .oidc-list li { display: flex; justify-content: space-between; gap: 1rem; align-items: flex-start; }
  .actions { display: flex; gap: 0.5rem; }
  .field-hint { margin: 0.2rem 0 0; color: var(--muted); font-size: 0.82rem; line-height: 1.5; overflow-wrap: anywhere; }
</style>
