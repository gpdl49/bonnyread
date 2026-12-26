<script lang="ts">
  import { base } from '$app/paths';
  import { createAPI, describe, read, request, type Schema } from '$lib/api';
  import { mediaServerKindLabels, signInPolicyLabels } from './mediaServer';
  import { isOwner, roleLabels } from './permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  const roles: Schema['AssignableRole'][] = ['admin', 'manager', 'member', 'requester', 'viewer'];
  const kinds: Schema['MediaServerKind'][] = ['plex', 'jellyfin', 'emby'];
  const policies: Schema['MediaServerSignInPolicy'][] = ['off', 'existing_users', 'anyone_with_access'];
  const scopeKinds: Schema['ScopeKind'][] = ['movie', 'tv'];

  type Draft = {
    id: string; kind: Schema['MediaServerKind']; name: string; url: string; machineIdentifier: string;
    signInPolicy: Schema['MediaServerSignInPolicy']; defaultRole: Schema['AssignableRole'];
    kinds: Schema['ScopeKind'][]; caCertificates: string;
  };
  const blank = (): Draft => ({
    id: '', kind: 'plex', name: '', url: '', machineIdentifier: '', signInPolicy: 'off', defaultRole: 'requester',
    kinds: [], caCertificates: ''
  });

  let servers = $state<Schema['MediaServer'][]>([]);
  let draft = $state<Draft>();
  let fetched = $state(false);
  let busy = $state(false);
  let error = $state('');
  let status = $state('');
  const visible = $derived(isOwner(principal));

  $effect(() => {
    if (!visible) {
      fetched = false;
      servers = [];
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
    servers = (await read(api.GET('/api/v1/media-servers'))).items;
  }

  function edit(server: Schema['MediaServer']) {
    draft = {
      id: server.id, kind: server.kind, name: server.name, url: server.url, machineIdentifier: server.machineIdentifier ?? '',
      signInPolicy: server.signInPolicy, defaultRole: server.defaultRole, kinds: [...(server.defaultScope.kinds ?? [])],
      caCertificates: server.caCertificates ?? ''
    };
  }

  function input(d: Draft): Schema['MediaServerInput'] {
    return {
      kind: d.kind, name: d.name.trim(), url: d.url.trim(), signInPolicy: d.signInPolicy, defaultRole: d.defaultRole,
      defaultScope: { kinds: d.kinds },
      ...(d.kind === 'plex' && d.machineIdentifier.trim() ? { machineIdentifier: d.machineIdentifier.trim() } : {}),
      ...(d.caCertificates.trim() ? { caCertificates: d.caCertificates.trim() } : {})
    };
  }

  async function save() {
    if (!draft) return;
    const body = input(draft);
    const saved = draft.id
      ? await read(api.PUT('/api/v1/media-servers/{serverId}', { params: { path: { serverId: draft.id } }, body }))
      : await read(api.POST('/api/v1/media-servers', { body }));
    draft = undefined;
    await load();
    status = `Saved ${saved.name}.`;
  }

  async function remove(server: Schema['MediaServer']) {
    if (!confirm(`Delete ${server.name}? People who signed in with it can no longer do so, and their sessions from it end. Their accounts and roles stay.`)) return;
    await request(api.DELETE('/api/v1/media-servers/{serverId}', { params: { path: { serverId: server.id } } }));
    await load();
    status = `Deleted ${server.name}.`;
  }

  function toggleKind(kind: Schema['ScopeKind'], on: boolean) {
    if (!draft) return;
    draft.kinds = on ? [...draft.kinds, kind] : draft.kinds.filter((k) => k !== kind);
  }
</script>

{#if visible}
  <section id="media-servers" class="panel" aria-labelledby="media-servers-title">
    <header class="panel-head">
      <h2 id="media-servers-title">Media-server sign-in</h2>
      {#if !draft}<button class="button secondary" disabled={busy} onclick={() => { draft = blank(); }}>Add server</button>{/if}
    </header>
    <p class="panel-intro">
      People with access to your Plex, Jellyfin or Emby server can sign in with that account. With “existing users
      only”, they must first link the account to their user. New users get one role from the server's default role
      and media kinds; changing the default later does not change existing users. The default role can never be Owner.
    </p>
    {#if error}<p class="banner error" role="alert">{error}</p>{/if}
    {#if status}<p class="banner" role="status">{status}</p>{/if}
    {#if draft}
      <form class="media-admin-form" aria-label={draft.id ? 'Edit media server' : 'Add media server'} onsubmit={(event) => {
        event.preventDefault();
        void run(save);
      }}>
        <label for="ms-kind">Kind</label>
        <select id="ms-kind" bind:value={draft.kind} disabled={busy || !!draft.id}>
          {#each kinds as kind (kind)}<option value={kind}>{mediaServerKindLabels[kind]}</option>{/each}
        </select>
        <label for="ms-name">Name</label>
        <input id="ms-name" bind:value={draft.name} maxlength="128" required disabled={busy} />
        <label for="ms-url">Server URL</label>
        <input id="ms-url" type="url" bind:value={draft.url} maxlength="512" required disabled={busy} placeholder="http://192.168.1.10:8096" />
        {#if draft.kind === 'plex'}
          <label for="ms-machine">Machine identifier (optional; read from the server when empty)</label>
          <input id="ms-machine" bind:value={draft.machineIdentifier} maxlength="128" disabled={busy} />
        {/if}
        <label for="ms-policy">Who may sign in</label>
        <select id="ms-policy" bind:value={draft.signInPolicy} disabled={busy}>
          {#each policies as policy (policy)}<option value={policy}>{signInPolicyLabels[policy]}</option>{/each}
        </select>
        <label for="ms-role">Default role for new users</label>
        <select id="ms-role" bind:value={draft.defaultRole} disabled={busy}>
          {#each roles as role (role)}<option value={role}>{roleLabels[role]}</option>{/each}
        </select>
        <fieldset class="kinds">
          <legend>Media kinds (none ticked means all except adult)</legend>
          {#each scopeKinds as kind (kind)}
            <label class="check"><input type="checkbox" checked={draft.kinds.includes(kind)} disabled={busy}
              onchange={(event) => toggleKind(kind, event.currentTarget.checked)} /> {kind === 'tv' ? 'TV' : 'Movies'}</label>
          {/each}
        </fieldset>
        <label for="ms-ca">CA certificates (PEM, optional)</label>
        <textarea id="ms-ca" bind:value={draft.caCertificates} rows="3" disabled={busy}></textarea>
        <div class="actions">
          <button class="button primary" type="submit" disabled={busy}>{busy ? 'Saving…' : 'Save server'}</button>
          <button class="button secondary" type="button" disabled={busy} onclick={() => { draft = undefined; }}>Cancel</button>
        </div>
      </form>
    {:else if servers.length}
      <ul class="media-list">
        {#each servers as server (server.id)}
          <li>
            <div>
              <strong>{server.name}</strong> <small>{mediaServerKindLabels[server.kind]}</small>
              <p class="field-hint">{server.url} · {signInPolicyLabels[server.signInPolicy]} · default {roleLabels[server.defaultRole]}</p>
            </div>
            <div class="actions">
              <button class="button secondary" disabled={busy} onclick={() => edit(server)}>Edit</button>
              <button class="button secondary" disabled={busy} onclick={() => void run(() => remove(server))}>Delete</button>
            </div>
          </li>
        {/each}
      </ul>
    {:else if fetched && !busy}
      <p class="empty">No media servers configured.</p>
    {/if}
  </section>
{/if}

<style>
  .media-admin-form { display: grid; gap: 0.5rem; max-width: 40rem; padding: 0 18px 18px; }
  .media-admin-form .check { display: flex; align-items: center; gap: 0.5rem; }
  .media-admin-form .check input { width: auto; min-height: auto; }
  .kinds { border: 0; padding: 0; margin: 0; display: flex; gap: 1rem; flex-wrap: wrap; }
  .media-list { list-style: none; margin: 0; padding: 0 18px 18px; display: grid; gap: 0.75rem; }
  .media-list li { display: flex; justify-content: space-between; gap: 1rem; align-items: flex-start; }
  .actions { display: flex; gap: 0.5rem; }
  .field-hint { margin: 0.2rem 0 0; color: var(--muted); font-size: 0.82rem; line-height: 1.5; overflow-wrap: anywhere; }
</style>
