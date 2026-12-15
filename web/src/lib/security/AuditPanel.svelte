<script lang="ts">
  import type { Schema } from '$lib/api';
  import { can } from './permissions';
  import type { Security } from './security.svelte';
  import './security.css';

  let { security }: { security: Security } = $props();
  const audit = $derived(security.audit);
  const visible = $derived(can(security.principal, 'audit:read'));
  // Actor and target filters choose from the user list, which needs user:read.
  const people = $derived(can(security.principal, 'user:read') ? security.users.items : []);
  const names = $derived(new Map(people.map((user) => [user.id, user.username])));
  const busy = $derived(Boolean(audit.busy));

  const outcomes: Record<Schema['AuditOutcome'], string> = { ok: 'OK', denied: 'Denied', error: 'Error' };
  const outcomeTone: Record<Schema['AuditOutcome'], string> = { ok: 'good', denied: 'warn', error: 'warn' };

  function actor(event: Schema['AuditEvent']) {
    const { username, userId, system, credentialKind } = event.actor;
    const who = username ?? (userId && names.get(userId)) ?? userId ?? (system ? `System (${system})` : 'Unknown');
    return credentialKind === 'api_key' ? `${who} (API key)` : who;
  }

  function target(event: Schema['AuditEvent']) {
    if (!event.target) return '—';
    const { type, id, name } = event.target;
    const label = name ?? (id && names.get(id)) ?? id;
    return label ? `${type}: ${label}` : type;
  }
</script>

{#if visible}
  <section id="audit" class="panel security admin-panel" aria-labelledby="audit-title">
    <header class="panel-head"><h2 id="audit-title">Audit log</h2></header>
    {#if audit.error}
      <p class="security-message error" role="alert">{audit.error}</p>
    {/if}

    <form class="audit-filters" aria-label="Audit log filters" onsubmit={(event) => {
      event.preventDefault();
      void audit.apply();
    }}>
      <div class="filter">
        <label for="audit-action">Action</label>
        <input id="audit-action" bind:value={audit.draft.action} class="mono" placeholder="user.created" disabled={busy} />
      </div>
      {#if people.length}
        <div class="filter">
          <label for="audit-actor">User</label>
          <select id="audit-actor" bind:value={audit.draft.actor} disabled={busy}>
            <option value="">Anyone</option>
            {#each people as user (user.id)}<option value={user.id}>{user.username}</option>{/each}
          </select>
        </div>
        <div class="filter">
          <label for="audit-target">Target user</label>
          <select id="audit-target" bind:value={audit.draft.target} disabled={busy}>
            <option value="">Any target</option>
            {#each people as user (user.id)}<option value={user.id}>{user.username}</option>{/each}
          </select>
        </div>
      {/if}
      <div class="filter">
        <label for="audit-from">From</label>
        <input id="audit-from" type="datetime-local" bind:value={audit.draft.from} disabled={busy} />
      </div>
      <div class="filter">
        <label for="audit-to">To</label>
        <input id="audit-to" type="datetime-local" bind:value={audit.draft.to} disabled={busy} />
      </div>
      <div class="filter">
        <label for="audit-outcome">Outcome</label>
        <select id="audit-outcome" bind:value={audit.draft.outcome} disabled={busy}>
          <option value="">Any outcome</option>
          {#each Object.entries(outcomes) as [value, label] (value)}<option {value}>{label}</option>{/each}
        </select>
      </div>
      <div class="form-actions filter-actions">
        <button class="button primary" disabled={busy}>Apply</button>
      </div>
    </form>

    {#if audit.items.length}
      <!-- The table scrolls horizontally; keyboard users need focus to scroll it (WCAG 2.1.1, axe scrollable-region-focusable). -->
      <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
      <div class="data-table" role="region" aria-label="Audit events" tabindex="0">
        <table>
          <caption class="visually-hidden">Audit events, newest first, page {audit.page}</caption>
          <thead>
            <tr>
              <th scope="col">Time</th>
              <th scope="col">Actor</th>
              <th scope="col">Action</th>
              <th scope="col">Target</th>
              <th scope="col">Outcome</th>
              <th scope="col">IP address</th>
            </tr>
          </thead>
          <tbody>
            {#each audit.items as event (event.id)}
              <tr data-action={event.action}>
                <td><time datetime={event.at}>{new Date(event.at).toLocaleString()}</time></td>
                <td>{actor(event)}</td>
                <td><code>{event.action}</code></td>
                <td>{target(event)}</td>
                <td><span class="pill" data-tone={outcomeTone[event.outcome]}>{outcomes[event.outcome]}</span></td>
                <td class="mono">{event.ip ?? '—'}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {:else}
      <p class="empty" role="status">
        {audit.loaded ? 'No audit events match these filters.' : 'Loading the audit log…'}
      </p>
    {/if}

    <nav class="pager" aria-label="Audit log pages">
      <button class="button secondary" disabled={busy || audit.page === 1} onclick={() => audit.first()}>First page</button>
      <span class="subtle" aria-live="polite">Page {audit.page}</span>
      <button class="button secondary" disabled={busy || !audit.nextCursor} onclick={() => audit.next()}>Next page</button>
    </nav>
  </section>
{/if}
