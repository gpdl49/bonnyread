<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { APIError, createAPI, describe, read, request, type Schema } from '$lib/api';

  type Plugin = Schema['PluginVersion'];
  type TrustKey = Schema['PluginTrustKey'];

  // Bumped by the dashboard on plugin.changed from any node (PLT-152).
  let { revision = 0 }: { revision?: number } = $props();
  const api = createAPI(base);
  const policies = {
    none: 'BONNYREAD_PLUGINS_ALLOW=none: third-party plug-ins cannot run.',
    signed: 'BONNYREAD_PLUGINS_ALLOW=signed: third-party plug-ins need a signature from a trust key.',
    any: 'BONNYREAD_PLUGINS_ALLOW=any: unsigned or untrusted packages can be accepted explicitly.'
  } satisfies Record<Schema['PluginList']['policy'], string>;

  let policy = $state<Schema['PluginList']['policy']>();
  let plugins = $state<Plugin[]>([]);
  let keys = $state<TrustKey[]>([]);
  let files = $state<FileList>();
  let fileInput = $state<HTMLInputElement>();
  let allowUnsigned = $state(false);
  let name = $state('');
  let publicKey = $state('');
  // Id of the version or trust key whose deletion awaits confirmation.
  let confirming = $state('');
  // Entered limit_from_setting values, keyed by version id and setting.
  let quotaValues = $state<Record<string, Record<string, number | undefined>>>({});
  let busy = $state(false);
  let error = $state('');
  let status = $state('');

  onMount(() => { void run(refresh); });

  let seenRevision = 0;
  $effect(() => {
    if (revision === seenRevision) return;
    seenRevision = revision;
    // A stream event must not interrupt an action in progress.
    if (!busy) void refresh().catch((cause) => { error = describe(cause); });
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

  async function refresh() {
    const [list, trustKeys] = await Promise.all([
      read(api.GET('/api/v1/plugins')),
      read(api.GET('/api/v1/plugin-trust-keys'))
    ]);
    policy = list.policy;
    plugins = list.plugins;
    keys = trustKeys;
  }

  async function install() {
    const archive = files?.[0];
    if (!archive) return;
    const query = policy === 'any' && allowUnsigned ? '?allowUnsigned=true' : '';
    const response = await fetch(`${base}/api/v1/plugins${query}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/octet-stream' },
      body: archive
    });
    if (!response.ok) throw new APIError(response.status, await response.json() as Schema['Problem']);
    const result = await response.json() as Schema['PluginInstallResult'];
    files = undefined;
    if (fileInput) fileInput.value = '';
    allowUnsigned = false;
    await refresh();
    status = `${result.plugin.pluginId} ${result.plugin.version} ${result.held ? 'is held for approval.' : 'installed.'}`;
  }

  async function change(plugin: Plugin, action: 'approve' | 'enable' | 'disable') {
    const params = { path: { pluginVersionId: plugin.id } };
    if (action === 'approve') {
      const entered = quotaValues[plugin.id] ?? {};
      const quotaSettings: Record<string, number> = {};
      for (const { setting } of plugin.quotaSettings ?? []) {
        const value = entered[setting];
        if (value !== undefined) quotaSettings[setting] = value;
      }
      await read(api.POST('/api/v1/plugins/{pluginVersionId}/approve', { params, body: { quotaSettings } }));
    } else if (action === 'enable') {
      await read(api.POST('/api/v1/plugins/{pluginVersionId}/enable', { params }));
    } else {
      await read(api.POST('/api/v1/plugins/{pluginVersionId}/disable', { params }));
    }
    await refresh();
    status = `${plugin.pluginId} ${plugin.version} ${action}d.`;
  }

  async function removePlugin(plugin: Plugin) {
    await request(api.DELETE('/api/v1/plugins/{pluginVersionId}', { params: { path: { pluginVersionId: plugin.id } } }));
    confirming = '';
    await refresh();
    status = 'Plug-in deleted.';
  }

  async function addKey() {
    await read(api.POST('/api/v1/plugin-trust-keys', { body: { name, publicKey } }));
    name = '';
    publicKey = '';
    await refresh();
    status = 'Trust key added.';
  }

  async function removeKey(key: TrustKey) {
    await request(api.DELETE('/api/v1/plugin-trust-keys/{trustKeyId}', { params: { path: { trustKeyId: key.id } } }));
    confirming = '';
    await refresh();
    status = 'Trust key deleted.';
  }

  const held = (plugin: Plugin) => Boolean(plugin.pending) || !plugin.approved;

  function quotaValue(plugin: Plugin, setting: string) {
    return quotaValues[plugin.id]?.[setting];
  }

  function setQuotaValue(plugin: Plugin, setting: string, raw: string) {
    const value = Number.parseInt(raw, 10);
    quotaValues[plugin.id] = { ...quotaValues[plugin.id], [setting]: value > 0 ? value : undefined };
  }

  function stateLabel(plugin: Plugin) {
    if (held(plugin)) return 'Held for approval';
    if (plugin.enabled) return 'Enabled';
    return plugin.disabledReason === 'auto' ? 'Auto-disabled' : 'Disabled';
  }
</script>

<section id="plugins" class="panel" aria-labelledby="plugins-title">
  <div class="panel-head">
    <h2 id="plugins-title">Plug-ins</h2>
  </div>
  {#if error}<p class="banner error" role="alert">{error}</p>{/if}
  {#if status}<p class="banner" role="status">{status}</p>{/if}

  <div class="controls">
    {#if policy}<p class="subtle">{policies[policy]}</p>{/if}
    <label>Plug-in package <input type="file" accept=".bnyplug" bind:this={fileInput} bind:files /></label>
    <label class="check"><input type="checkbox" bind:checked={allowUnsigned} disabled={policy !== 'any' || busy} /> Allow unsigned</label>
    <button class="button secondary" disabled={busy || !files?.length} onclick={() => run(install)}>Install</button>
  </div>

  {#if plugins.length}
    <!-- The table scrolls horizontally; keyboard users need focus to scroll it (WCAG 2.1.1, axe scrollable-region-focusable). -->
    <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
    <div class="preview-table" role="region" aria-label="Plug-in versions" tabindex="0">
      <table>
        <thead>
          <tr>
            <th scope="col">Plug-in</th>
            <th scope="col">Version</th>
            <th scope="col">Kind</th>
            <th scope="col">Signature</th>
            <th scope="col">State</th>
            <th scope="col">Hosts</th>
            <th scope="col">Capabilities</th>
            <th scope="col">Actions</th>
          </tr>
        </thead>
        <tbody>
          {#each plugins as plugin (plugin.id)}
            {@const label = `${plugin.pluginId} ${plugin.version}`}
            <tr>
              <th scope="row">{plugin.pluginId}</th>
              <td>{plugin.version}</td>
              <td>{plugin.kind.replaceAll('_', ' ')}</td>
              <td>{plugin.unverified ? 'Unverified' : plugin.signed ? 'Signed' : plugin.source === 'builtin' ? 'Built in' : 'Unsigned'}</td>
              <td>
                <span class="pill" data-tone={stateLabel(plugin) === 'Enabled' ? 'good' : stateLabel(plugin) === 'Disabled' ? 'neutral' : 'warn'}>{stateLabel(plugin)}</span>
              </td>
              <td>{plugin.hosts.join(', ') || 'None'}</td>
              <td>{plugin.capabilities.join(', ') || 'None'}</td>
              <td>
                <div class="actions">
                  {#if held(plugin)}
                    <button class="button primary" disabled={busy} onclick={() => run(() => change(plugin, 'approve'))}>Approve<span class="visually-hidden"> {label}</span></button>
                  {/if}
                  {#if plugin.approved && !plugin.enabled}
                    <button class="button secondary" disabled={busy} onclick={() => run(() => change(plugin, 'enable'))}>Enable<span class="visually-hidden"> {label}</span></button>
                  {/if}
                  {#if plugin.enabled}
                    <button class="button secondary" disabled={busy} onclick={() => run(() => change(plugin, 'disable'))}>Disable<span class="visually-hidden"> {label}</span></button>
                  {/if}
                  {#if plugin.source !== 'builtin'}
                    {#if confirming === plugin.id}
                      <button class="button secondary" disabled={busy} onclick={() => run(() => removePlugin(plugin))}>Confirm deletion<span class="visually-hidden"> of {label}</span></button>
                      <button class="button secondary" disabled={busy} onclick={() => confirming = ''}>Cancel</button>
                    {:else}
                      <button class="button secondary" disabled={busy} onclick={() => confirming = plugin.id}>Delete<span class="visually-hidden"> {label}</span></button>
                    {/if}
                  {/if}
                </div>
              </td>
            </tr>
            {#if held(plugin)}
              <tr>
                <td colspan="8">
                  {#if plugin.privateNetworks || plugin.pending?.privateNetworksWarning}
                    <p class="private-warning"><strong>Warning:</strong> {label} requests access to private networks.</p>
                  {/if}
                  {#if plugin.quotaSettings?.length}
                    <fieldset class="quotas">
                      <legend>Quota limits for {label}</legend>
                      {#each plugin.quotaSettings as quota (quota.setting)}
                        <label>{quota.quota} per {quota.per}
                          <input type="number" min="1" step="1" inputmode="numeric" placeholder={quota.value ? String(quota.value) : ''}
                            value={quotaValue(plugin, quota.setting) ?? ''}
                            oninput={(event) => setQuotaValue(plugin, quota.setting, event.currentTarget.value)} />
                        </label>
                      {/each}
                    </fieldset>
                  {/if}
                  {#if plugin.pending}
                    <ul aria-label={`Pending changes for ${label}`}>
                      {#each plugin.pending.changes as item (`${item.reason}:${item.field}:${item.name ?? ''}`)}
                        <li>{item.reason.replaceAll('_', ' ')}: <code>{item.field}</code>{item.name ? ` ${item.name}` : ''}</li>
                      {/each}
                    </ul>
                  {/if}
                </td>
              </tr>
            {:else if plugin.privateNetworks}
              <tr>
                <td colspan="8"><p class="private-warning"><strong>Warning:</strong> {label} requests access to private networks.</p></td>
              </tr>
            {/if}
          {/each}
        </tbody>
      </table>
    </div>
  {:else if policy}
    <p class="empty">No plug-ins installed.</p>
  {/if}

  <div class="controls">
    <h3>Trust keys</h3>
    <p class="subtle">Packages signed by these minisign public keys are accepted as verified.</p>
  </div>
  {#if keys.length}
    <ul class="records" aria-label="Trust keys">
      {#each keys as key (key.id)}
        <li class="record key">
          <div>
            <strong>{key.name}</strong>
            <div class="subtle">Key ID {key.keyId} · Added {new Date(key.addedAt).toLocaleString()}</div>
          </div>
          <div class="actions">
            {#if confirming === key.id}
              <button class="button secondary" disabled={busy} onclick={() => run(() => removeKey(key))}>Confirm deletion<span class="visually-hidden"> of {key.name}</span></button>
              <button class="button secondary" disabled={busy} onclick={() => confirming = ''}>Cancel</button>
            {:else}
              <button class="button secondary" disabled={busy} onclick={() => confirming = key.id}>Delete<span class="visually-hidden"> {key.name}</span></button>
            {/if}
          </div>
        </li>
      {/each}
    </ul>
  {:else if policy}
    <p class="empty">No trust keys added.</p>
  {/if}

  <form class="controls" aria-label="Add trust key" onsubmit={(event) => { event.preventDefault(); void run(addKey); }}>
    <label>Key name <input bind:value={name} required maxlength="100" /></label>
    <label>Public key <textarea bind:value={publicKey} required rows="3" spellcheck="false"></textarea></label>
    <button class="button secondary" type="submit" disabled={busy}>Add trust key</button>
  </form>
</section>

<style>
  .controls { display: grid; gap: 0.6rem; justify-items: start; padding: 0 18px 18px; min-width: 0; }
  .controls p, .controls h3 { margin: 0; }
  .controls label { width: 100%; max-width: 36rem; }
  .controls .check { display: flex; align-items: center; gap: 0.5rem; }
  .check input[type='checkbox'] { width: auto; min-height: auto; }
  input[type='file'] { max-width: 100%; }
  textarea { display: block; width: 100%; border: 1px solid #b9c8c3; border-radius: 6px; padding: 8px 10px; font-family: ui-monospace, monospace; color: #1c292d; background: white; }
  .actions { display: flex; flex-wrap: wrap; gap: 0.5rem; }
  .key { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 0.75rem; }
  .quotas { display: flex; flex-wrap: wrap; gap: 0.75rem; margin: 0 0 0.6rem; border: 1px solid #b9c8c3; border-radius: 6px; padding: 8px 10px; }
  .quotas label { display: grid; gap: 0.25rem; }
  .private-warning { margin: 0; padding: 8px 10px; border: 2px solid #a3431f; border-radius: 6px; background: #fff0e8; color: #772f18; }
</style>
