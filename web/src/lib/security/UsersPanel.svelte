<script lang="ts">
  import type { Schema } from '$lib/api';
  import { assignableRoles, can, isOwner, roleLabels, type Role } from './permissions';
  import { focusOnMount, type Security } from './security.svelte';
  import './security.css';

  let { security }: { security: Security } = $props();
  const users = $derived(security.users);
  const principal = $derived(security.principal);
  const visible = $derived(can(principal, 'user:read'));
  const canCreate = $derived(can(principal, 'user:create'));
  const canUpdate = $derived(can(principal, 'user:update'));
  const roles = $derived(assignableRoles(principal));
  const busy = $derived(Boolean(users.busy));
  const passwordTarget = $derived(users.items.find((user) => user.id === users.passwordFor));

  const blank = { username: '', password: '', role: 'member' as Role };
  let draft = $state({ ...blank });
  let roleDrafts = $state<Record<string, Role>>({});
  let newPassword = $state('');

  function time(value: string | null) {
    return value ? new Date(value).toLocaleString() : 'Never';
  }

  const isSelf = (user: Schema['User']) => user.id === principal?.user.id;
  // Only an Owner manages Owners; the server enforces the same rule.
  const manageable = (user: Schema['User']) => user.role !== 'owner' || isOwner(principal);
  const canChangeRole = (user: Schema['User']) => user.kind === 'human' && manageable(user) && roles.includes(user.role);
  const canSetPassword = (user: Schema['User']) => user.kind === 'human' && manageable(user) && !isSelf(user);
  const canToggle = (user: Schema['User']) => manageable(user) && !isSelf(user);
  const chosenRole = (user: Schema['User']) => roleDrafts[user.id] ?? user.role;

  async function saveRole(user: Schema['User']) {
    if (await users.setRole(user, chosenRole(user))) delete roleDrafts[user.id];
  }

  function openPassword(user: Schema['User']) {
    newPassword = '';
    users.passwordFor = user.id;
  }
</script>

{#if visible}
  <section id="users" class="panel security admin-panel" aria-labelledby="users-title">
    <header class="panel-head"><h2 id="users-title">Users</h2></header>
    {#if users.error}
      <p class="security-message error" role="alert">{users.error}</p>
    {:else if users.notice}
      <p class="security-message" role="status">{users.notice}</p>
    {/if}

    {#if users.items.length}
      <!-- The table scrolls horizontally; keyboard users need focus to scroll it (WCAG 2.1.1, axe scrollable-region-focusable). -->
      <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
      <div class="data-table" role="region" aria-label="User accounts" tabindex="0">
        <table>
          <caption class="visually-hidden">User accounts, by username</caption>
          <thead>
            <tr>
              <th scope="col">Username</th>
              <th scope="col">Role</th>
              <th scope="col">Status</th>
              <th scope="col">Last sign-in</th>
              <th scope="col">Created</th>
              {#if canUpdate}<th scope="col">Actions</th>{/if}
            </tr>
          </thead>
          <tbody>
            {#each users.items as user (user.id)}
              <tr data-user={user.id}>
                <th scope="row">{isSelf(user) ? `${user.username} (you)` : user.username}</th>
                <td>{roleLabels[user.role]}</td>
                <td><span class="pill" data-tone={user.disabled ? 'warn' : 'good'}>{user.disabled ? 'Disabled' : 'Active'}</span></td>
                <td>{time(user.lastLoginAt)}</td>
                <td>{time(user.createdAt)}</td>
                {#if canUpdate}
                  <td>
                    <div class="row-actions">
                      {#if canChangeRole(user)}
                        <label class="visually-hidden" for="role-{user.id}">Role for {user.username}</label>
                        <select id="role-{user.id}" class="inline-select" value={chosenRole(user)} disabled={busy}
                          onchange={(event) => { roleDrafts[user.id] = event.currentTarget.value as Role; }}>
                          {#each roles as role (role)}<option value={role}>{roleLabels[role]}</option>{/each}
                        </select>
                        <button class="button secondary" disabled={busy || chosenRole(user) === user.role}
                          onclick={() => saveRole(user)}>
                          Save role<span class="visually-hidden"> for {user.username}</span>
                        </button>
                      {/if}
                      {#if canSetPassword(user)}
                        <button class="button secondary" disabled={busy} onclick={() => openPassword(user)}>
                          Set password<span class="visually-hidden"> for {user.username}</span>
                        </button>
                      {/if}
                      {#if canToggle(user)}
                        {@const action = user.disabled ? 'enable' : 'disable'}
                        {#if users.confirming?.id === user.id && users.confirming.action === action}
                          <span class="confirm-text">
                            {action === 'disable' ? `Disable ${user.username}? Their sessions and API keys stop working immediately.` :
                              `Enable ${user.username}? They can sign in again.`}
                          </span>
                          <button class="button {action === 'disable' ? 'danger' : 'primary'}" disabled={busy}
                            onclick={() => users.setDisabled(user, action === 'disable')}>
                            Confirm {action}<span class="visually-hidden"> {user.username}</span>
                          </button>
                          <button class="button secondary" onclick={() => { users.confirming = undefined; }}>
                            Cancel<span class="visually-hidden"> {action} {user.username}</span>
                          </button>
                        {:else}
                          <button class="button {action === 'disable' ? 'danger' : 'secondary'}" disabled={busy}
                            onclick={() => { users.confirming = { id: user.id, action }; }}>
                            {action === 'disable' ? 'Disable' : 'Enable'}<span class="visually-hidden"> {user.username}</span>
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
      <p class="empty">{users.loaded ? 'No users.' : 'Loading users…'}</p>
    {/if}

    {#if canUpdate && passwordTarget}
      <div class="security-part">
        <form class="security-form" aria-labelledby="set-password-title" onsubmit={async (event) => {
          event.preventDefault();
          const value = newPassword;
          newPassword = '';
          await users.setPassword(passwordTarget, value);
        }}>
          <h3 id="set-password-title" tabindex="-1" {@attach focusOnMount}>Set a password for {passwordTarget.username}</h3>
          <p>Their sessions and API keys stop working. Tell them the new password another way.</p>
          <label for="set-password">New password</label>
          <input id="set-password" type="password" bind:value={newPassword} autocomplete="new-password" minlength="12"
            maxlength="1024" required disabled={busy} aria-describedby="set-password-hint" />
          <small id="set-password-hint" class="field-hint">12 to 1024 characters.</small>
          <div class="form-actions">
            <button class="button primary" disabled={busy}>{users.busy.startsWith('password:') ? 'Setting…' : 'Set password'}</button>
            <button type="button" class="button secondary" disabled={busy} onclick={() => { users.passwordFor = ''; }}>Cancel</button>
          </div>
        </form>
      </div>
    {/if}

    {#if canCreate}
      <div class="security-part">
        <form class="security-form" aria-labelledby="create-user-title" onsubmit={async (event) => {
          event.preventDefault();
          const input = { ...draft, username: draft.username.trim() };
          draft.password = '';
          if (await users.create(input)) draft = { ...blank };
        }}>
          <h3 id="create-user-title">Create a user</h3>
          <label for="new-user-name">Username</label>
          <input id="new-user-name" bind:value={draft.username} autocomplete="off" minlength="1" maxlength="64" required
            disabled={busy} />
          <label for="new-user-password">Initial password</label>
          <input id="new-user-password" type="password" bind:value={draft.password} autocomplete="new-password"
            minlength="12" maxlength="1024" required disabled={busy} aria-describedby="new-user-password-hint" />
          <small id="new-user-password-hint" class="field-hint">12 to 1024 characters. Tell the user another way.</small>
          <label for="new-user-role">Role</label>
          <select id="new-user-role" bind:value={draft.role} disabled={busy}>
            {#each roles as role (role)}<option value={role}>{roleLabels[role]}</option>{/each}
          </select>
          <div class="form-actions">
            <button class="button primary" disabled={busy}>{users.busy === 'create' ? 'Creating…' : 'Create user'}</button>
          </div>
        </form>
      </div>
    {/if}
  </section>
{/if}
