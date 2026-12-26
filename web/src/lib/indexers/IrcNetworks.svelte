<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, readPages, request, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();

  const api = createAPI(base);

  type ChannelRow = { name: string; indexerId: string; key: string; clearKey: boolean; keySet: boolean; announcers: string; enabled: boolean };

  let rows = $state<Schema['IrcNetwork'][]>([]);
  let definitions = $state<Schema['IrcDefinition'][]>([]);
  let indexers = $state<Schema['Indexer'][]>([]);
  let selected = $state<Schema['IrcNetwork']>();
  let editing = $state(false);
  let confirming = $state(false);
  let tag = $state('');
  let error = $state('');
  let notice = $state('');
  let busy = $state(false);
  let loaded = $state(false);

  let name = $state('');
  let server = $state('');
  let port = $state(6697);
  let tls = $state(true);
  let tlsPin = $state('');
  let nick = $state('');
  let authMechanism = $state<Schema['IrcAuthMechanism']>('none');
  let authAccount = $state('');
  let authPassword = $state('');
  let pass = $state('');
  let inviteCommand = $state('');
  let clearSecrets = $state<Record<'pass' | 'authPassword' | 'inviteCommand', boolean>>({ pass: false, authPassword: false, inviteCommand: false });
  let bouncerAddr = $state('');
  let enabled = $state(true);
  let channels = $state<ChannelRow[]>([]);
  let template = $state('');

  // Announce injection for definition debugging (ACQ-145).
  let injectFor = $state('');
  let injectLines = $state('');
  let injectDry = $state(true);
  let injected = $state<Schema['IrcAnnounceResult']>();

  onMount(() => { void run(refresh); });

  async function refresh() {
    const [networks, defs, list] = await Promise.all([
      read(api.GET('/api/v1/irc/networks')),
      read(api.GET('/api/v1/irc/definitions')),
      readPages((cursor) => read(api.GET('/api/v1/indexers', { params: { query: { cursor } } })))
    ]);
    rows = networks.items;
    definitions = defs.items;
    indexers = list;
    loaded = true;
  }

  async function run(work: () => Promise<void>) {
    if (busy) return;
    busy = true;
    error = '';
    notice = '';
    try { await work(); }
    catch (cause) { error = describe(cause); }
    finally { busy = false; }
  }

  function indexerName(id: string) {
    return indexers.find((row) => row.id === id)?.name ?? id;
  }

  function open(row?: Schema['IrcNetwork'], etag = '') {
    selected = row;
    tag = etag;
    name = row?.name ?? '';
    server = row?.server ?? '';
    port = row?.port ?? 6697;
    tls = row?.tls ?? true;
    tlsPin = row?.tlsPin ?? '';
    nick = row?.nick ?? '';
    authMechanism = row?.authMechanism ?? 'none';
    authAccount = row?.authAccount ?? '';
    bouncerAddr = row?.bouncerAddr ?? '';
    enabled = row?.enabled ?? true;
    authPassword = pass = inviteCommand = '';
    clearSecrets = { pass: false, authPassword: false, inviteCommand: false };
    channels = (row?.channels ?? []).map((channel) => ({
      name: channel.name, indexerId: channel.indexerId, key: '', clearKey: false, keySet: channel.keySet,
      announcers: (channel.announcers ?? []).join(', '), enabled: channel.enabled
    }));
    template = '';
    editing = true;
    confirming = false;
  }

  // Fill the server and channels from an IRC definition.
  function applyTemplate() {
    const definition = definitions.find((row) => row.id === template);
    if (!definition) return;
    name ||= definition.network;
    server = definition.server;
    port = definition.port;
    tls = definition.tls;
    if (definition.authMechanism === 'sasl' || definition.authMechanism === 'nickserv') authMechanism = definition.authMechanism;
    const indexer = indexers.find((row) => row.ircDefinitionId === definition.id);
    for (const channel of definition.channels) {
      if (!channels.some((row) => row.name.toLowerCase() === channel.name.toLowerCase())) {
        channels = [...channels, { name: channel.name, indexerId: indexer?.id ?? '', key: '', clearKey: false, keySet: false, announcers: '', enabled: true }];
      }
    }
  }

  async function edit(id: string) {
    const result = await api.GET('/api/v1/irc/networks/{networkId}', { params: { path: { networkId: id } } });
    const row = await read(Promise.resolve(result));
    open(row, result.response.headers.get('ETag') ?? '');
  }

  function secret(field: 'pass' | 'authPassword' | 'inviteCommand', value: string) {
    if (clearSecrets[field]) return { [field]: null };
    return value ? { [field]: value } : {};
  }

  async function save() {
    if (channels.some((channel) => !channel.indexerId)) throw new Error('Choose an indexer for every channel.');
    const body = {
      name, server, port, tls, tlsPin, nick, authMechanism, authAccount, bouncerAddr, enabled,
      ...secret('pass', pass), ...secret('authPassword', authPassword), ...secret('inviteCommand', inviteCommand),
      channels: channels.map((channel) => ({
        name: channel.name.trim(), indexerId: channel.indexerId, enabled: channel.enabled,
        announcers: channel.announcers.split(',').map((value) => value.trim()).filter(Boolean),
        ...(channel.clearKey ? { key: null } : channel.key ? { key: channel.key } : {})
      }))
    };
    if (selected) {
      await read(api.PATCH('/api/v1/irc/networks/{networkId}', {
        body, headers: { 'Content-Type': 'application/merge-patch+json' },
        params: { path: { networkId: selected.id }, header: { 'If-Match': tag } }
      }));
    } else {
      await read(api.POST('/api/v1/irc/networks', { body }));
    }
    authPassword = pass = inviteCommand = '';
    editing = false;
    await refresh();
    notice = 'IRC network saved.';
  }

  async function remove() {
    if (!selected) return;
    await request(api.DELETE('/api/v1/irc/networks/{networkId}', {
      params: { path: { networkId: selected.id }, header: { 'If-Match': tag } }
    }));
    confirming = false;
    selected = undefined;
    await refresh();
    notice = 'IRC network deleted.';
  }

  async function inject() {
    const lines = injectLines.split('\n').map((line) => line.trim()).filter(Boolean);
    if (!injectFor || !lines.length) throw new Error('Choose an indexer and paste announce lines.');
    injected = await read(api.POST('/api/v1/indexers/{indexerId}/announce', {
      params: { path: { indexerId: injectFor } }, body: { lines, dryRun: injectDry }
    }));
  }
</script>

<section id="irc-networks" class="panel" aria-labelledby="irc-networks-title">
  <header class="panel-head">
    <h2 id="irc-networks-title">IRC networks</h2>
    {#if can(principal, 'indexer:create')}
      <button class="button secondary" type="button" disabled={busy || editing || confirming} onclick={() => open()}>Add IRC network</button>
    {/if}
  </header>

  {#if error}<p class="banner error" role="alert">{error}</p>{/if}
  {#if notice}<p class="banner" role="status">{notice}</p>{/if}

  {#if editing}
    <form class="irc-form" onsubmit={(event) => { event.preventDefault(); void run(save); }}>
      {#if !selected && definitions.length}
        <label>Start from definition
          <select bind:value={template} onchange={applyTemplate}>
            <option value="">None</option>
            {#each definitions as definition (definition.id)}<option value={definition.id}>{definition.name} ({definition.network})</option>{/each}
          </select>
        </label>
      {/if}
      <label>Name <input bind:value={name} required maxlength="120" /></label>
      <label>Server <input bind:value={server} required maxlength="253" /></label>
      <label>Port <input type="number" min="1" max="65535" bind:value={port} required /></label>
      <label class="check"><input type="checkbox" bind:checked={tls} /> TLS</label>
      {#if tls}
        <label>Certificate pin (optional SHA-256 of the public key) <input bind:value={tlsPin} maxlength="128" /></label>
      {/if}
      <label>Nick <input bind:value={nick} required maxlength="30" /></label>
      <label>Server password <input type="password" autocomplete="new-password" bind:value={pass} disabled={clearSecrets.pass} /></label>
      {#if selected?.passSet}<label class="check"><input type="checkbox" bind:checked={clearSecrets.pass} /> Clear server password</label>{/if}
      <label>Authentication
        <select bind:value={authMechanism}>
          <option value="none">None</option>
          <option value="sasl">SASL</option>
          <option value="nickserv">NickServ</option>
        </select>
      </label>
      {#if authMechanism !== 'none'}
        <label>Account <input bind:value={authAccount} maxlength="120" /></label>
        <label>Password <input type="password" autocomplete="new-password" bind:value={authPassword} disabled={clearSecrets.authPassword}
          required={!selected?.authPasswordSet} /></label>
      {/if}
      <label>Invite command <input type="password" autocomplete="new-password" bind:value={inviteCommand} disabled={clearSecrets.inviteCommand}
        placeholder="Bot message, for example: Invitebot invite KEY" /></label>
      {#if selected?.inviteCommandSet}<label class="check"><input type="checkbox" bind:checked={clearSecrets.inviteCommand} /> Clear invite command</label>{/if}
      <label>Bouncer (optional host:port) <input bind:value={bouncerAddr} maxlength="260" /></label>
      <label class="check"><input type="checkbox" bind:checked={enabled} /> Connect</label>
      <fieldset class="channels">
        <legend>Channels</legend>
        {#each channels as channel, index (index)}
          <div class="channel">
            <label>Channel <input bind:value={channel.name} required pattern="[#&!+][^\s,]+" /></label>
            <label>Indexer
              <select bind:value={channel.indexerId} required>
                <option value="">Choose</option>
                {#each indexers as indexer (indexer.id)}<option value={indexer.id}>{indexer.name}</option>{/each}
              </select>
            </label>
            <label>Channel key <input type="password" autocomplete="new-password" bind:value={channel.key} disabled={channel.clearKey} /></label>
            {#if channel.keySet}<label class="check"><input type="checkbox" bind:checked={channel.clearKey} /> Clear channel key</label>{/if}
            <label>Announcers (optional override) <input bind:value={channel.announcers} placeholder="Comma-separated nicks" /></label>
            <label class="check"><input type="checkbox" bind:checked={channel.enabled} /> Enabled</label>
            <button class="button secondary" type="button" onclick={() => { channels = channels.filter((_, other) => other !== index); }}>Remove channel</button>
          </div>
        {/each}
        <button class="button secondary" type="button" onclick={() => {
          channels = [...channels, { name: '', indexerId: '', key: '', clearKey: false, keySet: false, announcers: '', enabled: true }];
        }}>Add channel</button>
      </fieldset>
      <div class="actions">
        <button class="button primary" disabled={busy}>Save IRC network</button>
        <button class="button secondary" type="button" disabled={busy} onclick={() => { editing = false; }}>Cancel</button>
      </div>
    </form>
  {:else if confirming && selected}
    <p>Delete {selected.name} and its channels?</p>
    <div class="actions">
      <button class="button primary" type="button" disabled={busy} onclick={() => run(remove)}>Delete IRC network</button>
      <button class="button secondary" type="button" disabled={busy} onclick={() => { confirming = false; }}>Cancel</button>
    </div>
  {/if}

  {#if rows.length}
    <ul class="records">
      {#each rows as row (row.id)}
        <li class="record">
          <strong>{row.name}</strong>
          <p class="subtle">{row.server}:{row.port}{row.tls ? ' (TLS)' : ''} · {row.enabled ? (row.status.state || 'not connected') : 'off'}{row.status.holderNode ? ` on ${row.status.holderNode}` : ''}</p>
          {#if row.status.error}<p class="subtle">{row.status.error}</p>{/if}
          {#each row.channels as channel (channel.name + channel.indexerId)}
            <p class="subtle">{channel.name} → {indexerName(channel.indexerId)}{channel.state ? ` · ${channel.state}` : ''}{channel.enabled ? '' : ' (off)'}</p>
          {/each}
          <div class="actions">
            {#if can(principal, 'indexer:update')}
              <button class="button secondary" type="button" disabled={busy || confirming} onclick={() => run(() => edit(row.id))}>Edit</button>
            {/if}
            {#if can(principal, 'indexer:delete')}
              <button class="button secondary" type="button" disabled={busy || editing || confirming}
                onclick={() => run(async () => { await edit(row.id); editing = false; confirming = true; })}>Delete</button>
            {/if}
          </div>
        </li>
      {/each}
    </ul>
  {:else if loaded}
    <p class="empty">No IRC networks.</p>
  {/if}

  {#if can(principal, 'indexer:execute') && indexers.some((row) => row.ircDefinitionId)}
    <details>
      <summary>Test announce lines</summary>
      <form class="irc-form" onsubmit={(event) => { event.preventDefault(); void run(inject); }}>
        <label>Indexer
          <select bind:value={injectFor} required>
            <option value="">Choose</option>
            {#each indexers.filter((row) => row.ircDefinitionId) as indexer (indexer.id)}<option value={indexer.id}>{indexer.name}</option>{/each}
          </select>
        </label>
        <label>Announce lines <textarea rows="4" bind:value={injectLines} required></textarea></label>
        <label class="check"><input type="checkbox" bind:checked={injectDry} /> Parse only (do not store or evaluate)</label>
        <div class="actions"><button class="button secondary" disabled={busy}>Run announce lines</button></div>
      </form>
      {#if injected}
        <ul class="records" aria-label="Parsed announces">
          {#each injected.announces as announce (announce.key)}
            <li class="record">
              <strong>{announce.title}</strong>
              <p class="subtle">{announce.category ?? ''}{announce.size ? ` · ${announce.size} bytes` : ''}{announce.downloadFactor !== undefined ? ` · download ×${announce.downloadFactor}` : ''} · {announce.new ? 'new' : 'already seen or parse only'}</p>
            </li>
          {/each}
        </ul>
        {#if injected.incomplete}<p class="subtle">{injected.incomplete} line(s) produced no announce.</p>{/if}
      {/if}
    </details>
  {/if}
</section>

<style>
  .irc-form, label { display: grid; gap: 0.4rem; }
  .irc-form { gap: 0.8rem; margin-bottom: 1rem; }
  label.check { display: flex; align-items: center; }
  input:not([type='checkbox']), select, textarea { width: 100%; }
  .actions { display: flex; flex-wrap: wrap; gap: 0.5rem; }
  fieldset.channels { display: grid; gap: 0.8rem; }
  .channel { display: grid; gap: 0.4rem; }
</style>
