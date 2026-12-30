<script lang="ts">
  import { base } from '$app/paths';
  import { createAPI, describe, read, type Schema } from '$lib/api';
  import { formatGroupRules } from './oidc';
  import { isOwner, roleLabels } from './permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  const endpoint = '/api/v1/auth/forward-auth';
  const roles: Schema['ForwardAuthRole'][] = ['manager', 'member', 'requester', 'viewer'];

  let settings = $state<Schema['ForwardAuthSettings']>();
  let enabled = $state(false);
  let userHeader = $state('Remote-User');
  let groupsHeader = $state('Remote-Groups');
  let matchByUsername = $state(false);
  let jit = $state(false);
  let defaultRole = $state<'' | Schema['ForwardAuthRole']>('');
  let rules = $state('');
  let fetched = $state(false);
  let busy = $state(false);
  let error = $state('');
  let status = $state('');
  const visible = $derived(isOwner(principal));

  $effect(() => {
    if (!visible) {
      fetched = false;
      settings = undefined;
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

  function apply(next: Schema['ForwardAuthSettings']) {
    settings = next;
    enabled = next.enabled;
    userHeader = next.userHeader;
    groupsHeader = next.groupsHeader;
    matchByUsername = next.matchByUsername;
    jit = next.jit;
    defaultRole = next.defaultRole ?? '';
    rules = formatGroupRules(next.groupRules);
  }

  async function load() {
    apply(await read(api.GET(endpoint)));
  }

  function parseRules(text: string): Schema['ForwardAuthGroupRule'][] {
    return text.split('\n').map((line) => line.trim()).filter(Boolean).map((line, index) => {
      const at = line.lastIndexOf('=');
      const role = line.slice(at + 1).trim().toLowerCase() as Schema['ForwardAuthRole'];
      const claimValue = line.slice(0, at).trim();
      if (at < 1 || !claimValue || !roles.includes(role)) {
        throw new Error(`Rule ${index + 1}: write “group = role”, where role is ${roles.join(', ')}.`);
      }
      return { claimValue, role };
    });
  }

  async function save() {
    const body: Schema['ForwardAuthSettingsInput'] = {
      enabled, userHeader: userHeader.trim(), groupsHeader: groupsHeader.trim(), matchByUsername, jit,
      emailHeader: settings?.emailHeader ?? 'Remote-Email', nameHeader: settings?.nameHeader ?? 'Remote-Name',
      groupRules: parseRules(rules), ...(defaultRole ? { defaultRole } : {})
    };
    apply(await read(api.PUT(endpoint, { body })));
    status = 'Forward-auth settings saved.';
  }
</script>

{#if visible && settings}
  <section id="forward-auth" class="panel" aria-labelledby="forward-auth-title">
    <h2 id="forward-auth-title">Reverse-proxy sign-in</h2>
    <p class="panel-intro">
      Forward-auth trusts the user headers set by an authenticating reverse proxy such as Authelia or Authentik. It is
      off by default and only works from the proxies listed in <code>BONNYREAD_TRUSTED_PROXIES</code>
      {settings.trustedProxies.length ? `(${settings.trustedProxies.join(', ')})` : '(none set, so it cannot be enabled)'}.
      It never signs in an Owner, and its rules cannot grant Owner or Admin.
    </p>
    {#if error}<p class="banner error" role="alert">{error}</p>{/if}
    {#if status}<p class="banner" role="status">{status}</p>{/if}
    <form class="forward-form" aria-label="Forward-auth settings" onsubmit={(event) => {
      event.preventDefault();
      void run(save);
    }}>
      <label class="check"><input type="checkbox" bind:checked={enabled} disabled={busy || !settings.trustedProxies.length} /> Enable forward-auth</label>
      <label for="forward-user">User header</label>
      <input id="forward-user" bind:value={userHeader} pattern="[A-Za-z0-9-]{'{'}1,128{'}'}" required disabled={busy} />
      <label for="forward-groups">Groups header (comma-separated)</label>
      <input id="forward-groups" bind:value={groupsHeader} pattern="[A-Za-z0-9-]{'{'}0,128{'}'}" disabled={busy} />
      <label class="check"><input type="checkbox" bind:checked={matchByUsername} disabled={busy} /> Match existing users by username</label>
      <label class="check"><input type="checkbox" bind:checked={jit} disabled={busy} /> Create unknown users</label>
      <label for="forward-rules">Group rules, one “group = role” per line</label>
      <textarea id="forward-rules" bind:value={rules} rows="3" disabled={busy}></textarea>
      <label for="forward-default">Default role</label>
      <select id="forward-default" bind:value={defaultRole} disabled={busy}>
        <option value="">None (refuse)</option>
        {#each roles as role (role)}<option value={role}>{roleLabels[role]}</option>{/each}
      </select>
      <button class="button primary" type="submit" disabled={busy}>{busy ? 'Saving…' : 'Save forward-auth settings'}</button>
    </form>
  </section>
{/if}

<style>
  .forward-form { display: grid; gap: 0.5rem; max-width: 40rem; padding: 0 18px 18px; }
  .forward-form .check { display: flex; align-items: center; gap: 0.5rem; }
  .forward-form .check input { width: auto; min-height: auto; }
</style>
