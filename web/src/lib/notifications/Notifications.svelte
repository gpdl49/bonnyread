<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, readPages, request, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  const scriptOwner = $derived(principal?.assignments?.some((assignment) =>
    assignment.role === 'owner' && assignment.adult && assignment.kinds.length === 0 &&
    assignment.libraryGroupIds.length === 0 && assignment.ownership === null
  ) ?? false);
  const labels = { webhook: 'Webhook', script: 'Custom script', alertmanager: 'Alertmanager' };
  const severities = ['info', 'warning', 'error'] as const;
  const failureLabels: Record<string, string> = {
    receiver_rejected: 'The receiver rejected the delivery.',
    receiver_unreachable: 'The receiver could not be reached.',
    receiver_gone: 'The receiver returned HTTP 410. Update the URL and re-enable the connection.',
    target_unavailable: 'The connection or its subscription is unavailable.',
    delivery_expired: 'The delivery expired during retry.',
    scripts_disabled: 'Scripts are disabled on this server.',
    script_unavailable: 'The script executable is unavailable.',
    script_failed: 'The script exited unsuccessfully.',
    script_timed_out: 'The script exceeded its time limit.',
    target_url_invalid: 'The receiver URL is invalid.'
  };
  const path = '/api/v1/notification-targets/{targetId}' as const;
  const deliveriesPath = '/api/v1/notification-targets/{targetId}/deliveries' as const;

  type Filter = NonNullable<Schema['NotificationSubscription']['filter']>;
  type SubscriptionDraft = {
    key: string; pattern: string; kinds: string; tags: string; slots: string; severity: string; ownOnly: boolean;
  };

  let targets = $state<Schema['NotificationTarget'][]>([]);
  let catalog = $state<Schema['NotificationEventType'][]>([]);
  let deliveries = $state<Schema['NotificationDelivery'][]>([]);
  let selected = $state<Schema['NotificationTarget']>();
  let history = $state<Schema['NotificationTarget']>();
  let confirmation = $state<Schema['NotificationTarget']>();
  let editing = $state(false);
  let loaded = $state(false);
  let busy = $state(false);
  let error = $state('');
  let notice = $state('');
  let name = $state('');
  let driver = $state<Schema['NotificationDriver']>('webhook');
  let enabled = $state(true);
  let personal = $state(false);
  let urls = $state('');
  let signing = $state<'keep' | 'generated' | 'shared' | 'off'>('generated');
  let secret = $state('');
  let scriptPath = $state('');
  let argumentsText = $state('');
  let clearArguments = $state(false);
  let timeout = $state(60);
  let severity = $state<Schema['NotificationSeverity']>('warning');
  let subscriptions = $state<SubscriptionDraft[]>([]);
  const showEditor = $derived(editing && (driver !== 'script' || scriptOwner));

  onMount(() => {
    void run(async () => {
      const [events] = await Promise.all([read(api.GET('/api/v1/notification-event-types')), refresh()]);
      catalog = events.items;
    });
  });

  async function refresh() {
    targets = await readPages((cursor) => read(api.GET('/api/v1/notification-targets', { params: { query: { cursor } } })));
    loaded = true;
  }

  async function run(work: () => Promise<void>) {
    if (busy) return;
    busy = true;
    notice = '';
    error = '';
    try { await work(); }
    catch (cause) { error = describe(cause); }
    finally { busy = false; }
  }

  function subscription(value?: Schema['NotificationSubscription']): SubscriptionDraft {
    return {
      key: crypto.randomUUID(), pattern: value?.eventPattern ?? '',
      kinds: value?.filter?.mediaKinds?.join(', ') ?? '',
      tags: value?.filter?.tags?.join(', ') ?? '', slots: value?.filter?.slots?.join(', ') ?? '',
      severity: value?.filter?.minSeverity ?? '', ownOnly: value?.filter?.ownOnly ?? false
    };
  }

  function open(target?: Schema['NotificationTarget']) {
    selected = target;
    name = target?.name ?? '';
    driver = target?.driver ?? 'webhook';
    enabled = target?.enabled ?? true;
    personal = Boolean(target?.ownerUserId);
    urls = '';
    signing = target ? 'keep' : 'generated';
    secret = '';
    scriptPath = target?.scriptPath ?? '';
    argumentsText = '';
    clearArguments = false;
    timeout = target?.scriptTimeoutSeconds ?? 60;
    severity = target?.minimumSeverity ?? 'warning';
    subscriptions = target?.subscriptions.map(subscription) ?? [];
    editing = true;
  }

  function closeEditor() {
    secret = '';
    urls = '';
    argumentsText = '';
    editing = false;
  }

  function split(value: string, separator = ',') {
    return [...new Set(value.split(separator).map((part) => part.trim()).filter(Boolean))];
  }

  function settings(): Schema['NotificationTargetUpdate'] {
    const body: Schema['NotificationTargetUpdate'] = { name, enabled };
    if (driver !== 'script' && urls.trim()) body.urls = split(urls, '\n');
    if (driver === 'webhook') {
      if (signing === 'shared') body.signingSecret = secret;
      if (signing === 'off') body.signingSecret = null;
    } else if (driver === 'script') {
      body.scriptPath = scriptPath;
      body.scriptTimeoutSeconds = timeout;
      if (argumentsText || clearArguments) body.scriptArguments = clearArguments ? [] : argumentsText.split('\n');
    } else {
      body.minimumSeverity = severity;
    }
    if (driver !== 'alertmanager') {
      body.subscriptions = subscriptions.map((sub) => {
        const filter: Filter = {};
        if (sub.kinds) filter.mediaKinds = split(sub.kinds) as NonNullable<Filter['mediaKinds']>;
        if (sub.slots) filter.slots = split(sub.slots);
        if (sub.tags) filter.tags = split(sub.tags);
        if (sub.severity) filter.minSeverity = sub.severity as Filter['minSeverity'];
        if (sub.ownOnly) filter.ownOnly = true;
        return { eventPattern: sub.pattern.trim(), filter };
      });
    }
    return body;
  }

  async function save() {
    const body = settings();
    if (selected) {
      await read(api.PATCH(path, {
        body, headers: { 'Content-Type': 'application/merge-patch+json' },
        params: { path: { targetId: selected.id }, header: { 'If-Match': `"${selected.version}"` } }
      }));
    } else {
      await read(api.POST('/api/v1/notification-targets', {
        params: { header: { 'Idempotency-Key': crypto.randomUUID() } },
        body: { ...body, name, driver, ...(personal && driver !== 'alertmanager' ? { ownerUserId: principal?.user.id } : {}) }
      }));
    }
    closeEditor();
    await refresh();
    notice = 'Notification connection saved.';
  }

  async function remove(target: Schema['NotificationTarget']) {
    await request(api.DELETE(path, {
      params: { path: { targetId: target.id }, header: { 'If-Match': `"${target.version}"` } }
    }));
    confirmation = undefined;
    if (history?.id === target.id) history = undefined;
    await refresh();
    notice = 'Notification connection deleted.';
  }

  async function showHistory(target: Schema['NotificationTarget']) {
    deliveries = await readPages((cursor) => read(api.GET(deliveriesPath, {
      params: { path: { targetId: target.id }, query: { cursor } }
    })));
    history = target;
  }

  async function sendTest(target: Schema['NotificationTarget']) {
    const result = await read(api.POST('/api/v1/notification-targets/{targetId}/test', {
      params: { path: { targetId: target.id }, header: { 'Idempotency-Key': crypto.randomUUID() } }
    }));
    await showHistory(target);
    await refresh();
    if (result.status === 'sent') notice = 'Test notification sent.';
    else error = result.error ? failureLabels[result.error] ?? 'Test notification failed.' : 'Test notification failed.';
  }
</script>

<section id="notifications" class="panel" aria-labelledby="notifications-title" aria-busy={busy}>
  <header class="panel-head">
    <h2 id="notifications-title">Notifications</h2>
    {#if can(principal, 'notification:create') && !showEditor}
      <button type="button" class="button secondary" onclick={() => open()} disabled={busy}>Add notification</button>
    {/if}
  </header>

  {#if error}<p role="alert" class="alert">{error}</p>{/if}
  {#if notice}<p role="status">{notice}</p>{/if}

  {#if showEditor}
    <form class="notification-form" onsubmit={(event) => { event.preventDefault(); void run(save); }}>
      <div class="fields">
        <label>Name <input bind:value={name} required maxlength="100" /></label>
        <label>Connection type
          <select bind:value={driver} disabled={Boolean(selected)}>
            {#each Object.entries(labels) as [value, label] (value)}
              {#if value !== 'script' || scriptOwner}<option {value}>{label}</option>{/if}
            {/each}
          </select>
        </label>
      </div>

      {#if driver === 'webhook'}
        <label>Webhook URL
          <input type="url" bind:value={urls} placeholder={selected?.urlsSet ? 'Leave blank to keep the saved URL' : 'https://receiver.example/events'}
            required={!selected?.urlsSet} autocomplete="off" />
        </label>
        <label>Webhook signing
          <select bind:value={signing}>
            {#if selected}<option value="keep">Keep current setting</option>{:else}
              <option value="generated">Generate a signing secret</option>
            {/if}
            <option value="shared">Use a shared secret</option>
            <option value="off">Disable signing</option>
          </select>
        </label>
        {#if signing === 'shared'}
          <label>Signing secret <input type="password" bind:value={secret} minlength="32" maxlength="1024" required autocomplete="new-password" /></label>
        {/if}
        {#if signing === 'generated'}
          <small>To verify signatures on the receiver, enter the same shared secret in both systems.</small>
        {/if}
      {:else if driver === 'alertmanager'}
        <label>Alertmanager URLs (one per line)
          <textarea bind:value={urls} rows="3" required={!selected?.urlsSet}
            placeholder={selected?.urlsSet ? 'Leave blank to keep the saved URLs' : 'https://alerts.example'}></textarea>
        </label>
        <label>Minimum severity
          <select bind:value={severity}>
            {#each severities as level (level)}<option value={level}>{level}</option>{/each}
          </select>
        </label>
      {:else}
        <label>Executable path <input bind:value={scriptPath} required placeholder="/absolute/path/on/server" /></label>
        <label>Arguments (one per line)
          <textarea bind:value={argumentsText} rows="3" disabled={clearArguments}
            placeholder={selected?.scriptArgumentsSet ? 'Leave blank to keep the saved arguments' : ''}></textarea>
        </label>
        {#if selected?.scriptArgumentsSet}
          <label class="check"><input type="checkbox" bind:checked={clearArguments} /> Clear saved arguments</label>
        {/if}
        <label>Timeout in seconds <input type="number" bind:value={timeout} min="1" max="60" required /></label>
      {/if}

      <label class="check"><input type="checkbox" bind:checked={enabled} /> Enabled</label>
      {#if driver !== 'alertmanager'}
        {#if !selected}
          <label class="check"><input type="checkbox" bind:checked={personal} /> Use my permissions for delivery</label>
        {/if}
        <fieldset>
          <legend>Event subscriptions</legend>
          <datalist id="notification-event-catalog">
            {#each catalog as event (event.id)}<option value={event.id}>{event.description}</option>{/each}
          </datalist>
          {#each subscriptions as sub, index (sub.key)}
            <div class="subscription">
              <label>Event pattern
                <input bind:value={sub.pattern} list="notification-event-catalog" placeholder="file.imported or download.*" required />
              </label>
              <details>
                <summary>Subscription filters</summary>
                <div class="fields">
                  <label>Media kinds <input bind:value={sub.kinds} placeholder="movie" /></label>
                  <label>Tags <input bind:value={sub.tags} placeholder="Comma-separated tags" /></label>
                  <label>Slots <input bind:value={sub.slots} placeholder="Comma-separated slots" /></label>
                  <label>Minimum event severity
                    <select bind:value={sub.severity}>
                      <option value="">Any</option>
                      {#each severities as level (level)}<option value={level}>{level}</option>{/each}
                    </select>
                  </label>
                </div>
                {#if personal}
                  <label class="check"><input type="checkbox" bind:checked={sub.ownOnly} /> My events only</label>
                {/if}
              </details>
              <button type="button" class="button secondary" onclick={() => subscriptions.splice(index, 1)}>Remove subscription</button>
            </div>
          {/each}
          <button type="button" class="button secondary" onclick={() => subscriptions.push(subscription())} disabled={subscriptions.length >= 50}>Add subscription</button>
        </fieldset>
      {/if}

      <div class="actions">
        <button type="submit" class="button" disabled={busy}>Save notification</button>
        <button type="button" class="button secondary" onclick={closeEditor} disabled={busy}>Cancel</button>
      </div>
    </form>
  {/if}

  {#if confirmation && (confirmation.driver !== 'script' || scriptOwner)}
    <div class="notification-form">
      <p>Delete {confirmation.name} and its delivery history?</p>
      <div class="actions">
        <button type="button" class="button secondary" disabled={busy} onclick={() => {
          const target = confirmation;
          if (target) void run(() => remove(target));
        }}>Delete notification</button>
        <button type="button" class="button secondary" disabled={busy} onclick={() => { confirmation = undefined; }}>Cancel deletion</button>
      </div>
    </div>
  {/if}

  {#if targets.length}
    <ul class="notification-list">
      {#each targets as target (target.id)}
        {@const canChangeTarget = target.driver !== 'script' || scriptOwner}
        <li class="record">
          <div>
            <strong>{target.name}</strong>
            <p class="subtle">{labels[target.driver]} · {target.enabled ? 'Enabled' : 'Disabled'}
              {#if target.ownerUserId} · User-owned{/if}
            </p>
            {#if target.lastError && failureLabels[target.lastError]}
              <p>{failureLabels[target.lastError]}</p>
            {/if}
          </div>
          <div class="actions">
            {#if canChangeTarget && can(principal, 'notification:update')}
              <button type="button" class="button secondary" disabled={busy} onclick={() => open(target)}>Edit</button>
            {/if}
            {#if canChangeTarget && can(principal, 'notification:execute')}
              <button type="button" class="button secondary" disabled={busy} onclick={() => void run(() => sendTest(target))}>Send test</button>
            {/if}
            <button type="button" class="button secondary" disabled={busy} onclick={() => void run(() => showHistory(target))}>Delivery history</button>
            {#if canChangeTarget && can(principal, 'notification:delete')}
              <button type="button" class="button secondary" disabled={busy} onclick={() => { confirmation = target; }}>Delete</button>
            {/if}
          </div>
        </li>
      {/each}
    </ul>
  {:else if loaded}
    <p class="empty">No notification connections.</p>
  {/if}

  {#if history}
    <div class="notification-history">
      <header class="panel-head">
        <h3>Deliveries for {history.name}</h3>
        <button type="button" class="button secondary" onclick={() => { history = undefined; }}>Close history</button>
      </header>
      {#if deliveries.length}
        <ul class="notification-list">
          {#each deliveries as delivery (delivery.id)}
            <li class="delivery">
              <strong>{delivery.eventType}</strong>
              <span>{delivery.status}{delivery.httpStatus ? ` · HTTP ${delivery.httpStatus}` : ''}</span>
              <time datetime={delivery.updatedAt}>{new Date(delivery.updatedAt).toLocaleString()}</time>
              {#if delivery.error && failureLabels[delivery.error]}<p>{failureLabels[delivery.error]}</p>{/if}
              {#if delivery.output}<pre>{delivery.output}</pre>{/if}
            </li>
          {/each}
        </ul>
      {:else}
        <p class="empty">No deliveries.</p>
      {/if}
    </div>
  {/if}
</section>

<style>
  .notification-form, .notification-history { margin-block: 1rem; }
  .notification-form, .fields, .subscription { display: grid; gap: .75rem; }
  .fields { grid-template-columns: repeat(auto-fit, minmax(min(100%, 13rem), 1fr)); }
  label { display: grid; gap: .25rem; min-width: 0; }
  input:not([type=checkbox]), select, textarea { width: 100%; box-sizing: border-box; }
  .check { display: flex; align-items: center; gap: .5rem; }
  .actions { display: flex; flex-wrap: wrap; gap: .5rem; }
  fieldset { display: grid; gap: .75rem; min-width: 0; }
  fieldset > button, .subscription > button { justify-self: start; }
  .subscription { padding-block: .5rem; }
  .notification-list { padding: 0; margin: .75rem 0; list-style: none; display: grid; gap: .75rem; }
  .notification-list .record { display: flex; flex-wrap: wrap; gap: .75rem; justify-content: space-between; }
  .notification-list p { margin: .25rem 0; }
  .delivery { display: grid; gap: .25rem; }
  .delivery time { font-size: .875rem; }
  pre { white-space: pre-wrap; overflow-wrap: anywhere; }
</style>
