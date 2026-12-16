<script lang="ts">
  import type { Schema } from '$lib/api';
  import {
    assignableRoles, assignmentSummary, can, isOwner, kindLabels, managesRole, roleLabels, scopeKinds, type Role,
    type ScopeKind
  } from './permissions';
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
  const assignmentTarget = $derived(users.items.find((user) => user.id === users.assignmentsFor));
  const groups = $derived(security.groups.items);
  const groupName = (id: string) => security.groups.name(id);

  const blank = { username: '', password: '', role: 'member' as Role };
  let draft = $state({ ...blank });
  let roleDrafts = $state<Record<string, Role>>({});
  let newPassword = $state('');
  const blankAssignment = (user?: Schema['User']) =>
    ({ role: (user?.kind === 'service' ? 'service' : 'viewer') as Role, kinds: [] as ScopeKind[], groups: [] as string[], adult: false });
  let assignment = $state(blankAssignment());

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
  const canAssign = (user: Schema['User']) => manageable(user);
  // A human user keeps one assignment; a service account may return to no scope (IAM-071).
  const canRemove = (user: Schema['User'], item: Schema['RoleAssignment']) =>
    canAssign(user) && item.source === 'manual' && managesRole(principal, item.role) &&
    (user.kind === 'service' || user.assignments.length > 1);
  // A service account holds only the Service role, within a scope.
  const rolesFor = (user: Schema['User']): Role[] => (user.kind === 'service' ? ['service'] : roles);

  async function saveRole(user: Schema['User']) {
    if (await users.setRole(user, chosenRole(user))) delete roleDrafts[user.id];
  }

  function openPassword(user: Schema['User']) {
    newPassword = '';
    users.passwordFor = user.id;
  }

  function openAssignments(user: Schema['User']) {
    assignment = blankAssignment(user);
    users.assignmentsFor = user.id;
  }

  /** Owner assignments cover everything; the server refuses a scoped one. */
  function assignmentInput(): Schema['RoleAssignmentInput'] {
    const { role, kinds, groups: libraryGroupIds, adult } = $state.snapshot(assignment);
    return role === 'owner' ? { role } : { role, kinds, libraryGroupIds, adult };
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
              <th scope="col">Assignments</th>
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
                <td>
                  {#if user.assignments.length}
                    <ul class="assignment-list">
                      {#each user.assignments as item (item.id)}<li>{assignmentSummary(item, groupName)}</li>{/each}
                    </ul>
                  {:else}
                    <span class="pill" data-tone="warn">No scope: no access</span>
                  {/if}
                </td>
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
                      {#if canAssign(user)}
                        <button class="button secondary" disabled={busy} onclick={() => openAssignments(user)}>
                          Assignments<span class="visually-hidden"> for {user.username}</span>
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
          const ok = await users.setPassword(passwordTarget, value);
          if (ok) newPassword = '';
        }}>
          <h3 id="set-password-title" tabindex="-1" {@attach focusOnMount}>Set a password for {passwordTarget.username}</h3>
          <p>Their sessions and API keys stop working. Tell them the new password another way.</p>
          <label for="set-password">New password</label>
          <input id="set-password" type="password" bind:value={newPassword} autocomplete="new-password" minlength="12"
            maxlength="1024" required disabled={busy}
            aria-describedby={users.passwordError ? 'set-password-error set-password-hint' : 'set-password-hint'}
            aria-invalid={users.passwordError ? 'true' : undefined} />
          {#if users.passwordError}
            <p id="set-password-error" class="field-error" role="alert">{users.passwordError}</p>
          {/if}
          <small id="set-password-hint" class="field-hint">12 to 1024 characters.</small>
          <div class="form-actions">
            <button class="button primary" disabled={busy}>{users.busy.startsWith('password:') ? 'Setting…' : 'Set password'}</button>
            <button type="button" class="button secondary" disabled={busy} onclick={() => { users.passwordFor = ''; }}>Cancel</button>
          </div>
        </form>
      </div>
    {/if}

    {#if canUpdate && assignmentTarget && canAssign(assignmentTarget)}
      {@const target = assignmentTarget}
      {#key target.id}
        <div class="security-part">
          <h3 id="assignments-title" tabindex="-1" {@attach focusOnMount}>Role assignments for {target.username}</h3>
          <p>
            Each assignment grants a role, limited to the chosen media kinds and library groups. {target.username}'s
            sessions and API keys keep working and get the new rights from their next request.
            {#if target.kind === 'human'}Save role in the table replaces every assignment with one unlimited assignment.{/if}
          </p>
          {#if target.kind === 'service'}
            <p>
              {target.username} is a service account. A Service account assignment gives it its key permissions within the
              chosen scope, which must lie within your own.
            </p>
          {/if}
          <ul class="assignments" aria-label="Assignments for {target.username}">
            {#each target.assignments as item (item.id)}
              {@const summary = assignmentSummary(item, groupName)}
              <li>
                <span>{summary}</span>
                {#if canRemove(target, item)}
                  <button class="button danger" disabled={busy} onclick={() => users.removeAssignment(target, item)}>
                    Remove<span class="visually-hidden"> {summary} from {target.username}</span>
                  </button>
                {/if}
              </li>
            {/each}
          </ul>
          {#if target.kind === 'service' && !target.assignments.length}
            <p>No assignments: {target.username} has no scope, so its API keys can do nothing until you add one.</p>
          {:else if target.kind === 'human' && target.assignments.length === 1}
            <p>A user keeps at least one assignment. To take away all access, disable the user.</p>
          {/if}

          <form class="security-form" aria-labelledby="add-assignment-title" onsubmit={async (event) => {
            event.preventDefault();
            if (await users.addAssignment(target, assignmentInput())) assignment = blankAssignment();
          }}>
            <h4 id="add-assignment-title">Add an assignment</h4>
            <label for="assignment-role">Role</label>
            <select id="assignment-role" bind:value={assignment.role} disabled={busy}>
              {#each rolesFor(target) as role (role)}<option value={role}>{roleLabels[role]}</option>{/each}
            </select>
            {#if assignment.role === 'owner'}
              <p>An Owner assignment covers every media kind, library group and adult content.</p>
            {:else}
              <fieldset aria-describedby="assignment-kinds-hint">
                <legend>Media kinds</legend>
                {#each scopeKinds as kind (kind)}
                  <label class="check">
                    <input type="checkbox" value={kind} bind:group={assignment.kinds} disabled={busy} />{kindLabels[kind]}
                  </label>
                {/each}
                <small id="assignment-kinds-hint" class="field-hint">None chosen: every media kind except adult content.</small>
              </fieldset>
              <fieldset aria-describedby="assignment-groups-hint">
                <legend>Library groups</legend>
                {#each groups as group (group.id)}
                  <label class="check">
                    <input type="checkbox" value={group.id} bind:group={assignment.groups} disabled={busy} />{group.name}
                  </label>
                {/each}
                <small id="assignment-groups-hint" class="field-hint">
                  {groups.length ? 'None chosen: every library group.' :
                    'There are no library groups to choose, so the assignment covers every library group.'}
                </small>
              </fieldset>
              <label class="check">
                <input type="checkbox" bind:checked={assignment.adult} disabled={busy} />Include adult content
              </label>
            {/if}
            <div class="form-actions">
              <button class="button primary" disabled={busy}>
                {users.busy.startsWith('assign:') ? 'Adding…' : 'Add assignment'}
              </button>
              <button type="button" class="button secondary" disabled={busy} onclick={() => { users.assignmentsFor = ''; }}>
                Close<span class="visually-hidden"> assignments for {target.username}</span>
              </button>
            </div>
          </form>
        </div>
      {/key}
    {/if}

    {#if canCreate}
      <div class="security-part">
        <form class="security-form" aria-labelledby="create-user-title" onsubmit={async (event) => {
          event.preventDefault();
          const input = { ...draft, username: draft.username.trim() };
          const password = input.password;
          if (await users.create(input)) draft = { ...blank };
          else if (users.passwordError) draft.password = password;
        }}>
          <h3 id="create-user-title">Create a user</h3>
          <label for="new-user-name">Username</label>
          <input id="new-user-name" bind:value={draft.username} autocomplete="off" minlength="1" maxlength="64" required
            disabled={busy} />
          <label for="new-user-password">Initial password</label>
          <input id="new-user-password" type="password" bind:value={draft.password} autocomplete="new-password"
            minlength="12" maxlength="1024" required disabled={busy}
            aria-describedby={users.passwordError ? 'new-user-password-error new-user-password-hint' : 'new-user-password-hint'}
            aria-invalid={users.passwordError ? 'true' : undefined} />
          {#if users.passwordError}
            <p id="new-user-password-error" class="field-error" role="alert">{users.passwordError}</p>
          {/if}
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
