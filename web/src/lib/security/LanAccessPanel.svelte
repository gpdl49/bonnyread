<script lang="ts">
  import { base } from '$app/paths';
  import { APIError, createAPI, describe, read, type Schema } from '$lib/api';
  import { can, isOwner } from './permissions';
  import './security.css';

  let { principal, onchange }: { principal: Schema['Principal'] | undefined; onchange?: () => void } = $props();
  const api = createAPI(base);
  const endpoint = '/api/v1/system/lan-access';
  const totpMessage = 'Set up two-step verification before allowing access from other devices.';

  let settings = $state<Schema['LanAccess']>();
  let wanted = $state(false);
  let fetched = $state(false);
  let busy = $state(false);
  let error = $state('');
  let status = $state('');
  let totpRefused = $state(false);
  const visible = $derived(can(principal, 'system:read'));
  const owner = $derived(isOwner(principal));
  const totpMissing = $derived(owner && !settings?.enabled && (principal?.totp.enrolled === false || totpRefused));
  const fingerprint = $derived(settings?.certFingerprint?.match(/.{2}/g)?.join(':') ?? '');

  $effect(() => {
    if (!visible) {
      fetched = false;
      settings = undefined;
      error = '';
      status = '';
      return;
    }
    if (fetched) return;
    fetched = true;
    void run(load);
  });

  // Finishing TOTP enrolment clears an earlier totp_required refusal.
  $effect(() => {
    if (principal?.totp.enrolled) totpRefused = false;
  });

  function problemMessage(cause: unknown) {
    if (cause instanceof APIError) {
      if (cause.problem?.code === 'forbidden') return 'Only an Owner can change access from other devices.';
      if (cause.problem?.code === 'totp_required') return totpMessage;
      if (cause.problem?.code === 'conflict') {
        return cause.problem.detail ||
          'Access from other devices could not be changed. The port may be in use, or this deployment configures the listener.';
      }
    }
    return describe(cause);
  }

  async function run(work: () => Promise<void>) {
    if (busy) return;
    busy = true;
    error = '';
    status = '';
    try { await work(); }
    catch (cause) {
      totpRefused = cause instanceof APIError && cause.problem?.code === 'totp_required';
      // The totp_required refusal is shown beside the toggle, with the way to fix it.
      if (!totpRefused) error = problemMessage(cause);
      wanted = settings?.enabled ?? false;
    }
    finally { busy = false; }
  }

  function show(next: Schema['LanAccess']) {
    settings = next;
    wanted = next.enabled;
  }

  async function load() {
    show(await read(api.GET(endpoint)));
  }

  async function save() {
    totpRefused = false;
    show(await read(api.PUT(endpoint, { body: { enabled: wanted } })));
    status = settings?.enabled ? 'Other devices can now connect.' : 'Access from other devices is off.';
    onchange?.();
  }
</script>

{#if visible}
  <section id="lan-access" class="panel" aria-labelledby="lan-access-title">
    <h2 id="lan-access-title">Access from other devices</h2>
    <p class="panel-intro">
      Let phones, tablets and computers on your network connect to this server over HTTPS with a self-signed
      certificate.
    </p>
    <div class="lan-body">
      {#if error}<p class="banner error" role="alert">{error}</p>{/if}
      {#if status}<p class="banner" role="status">{status}</p>{/if}
      {#if !settings}
        {#if busy}
          <p class="field-hint">Loading access settings…</p>
        {:else}
          <button class="button secondary" type="button" onclick={() => void run(load)}>Try again</button>
        {/if}
      {:else}
        {#if !settings.available}
          <p class="field-hint">The deployment configures how this server listens, so it cannot be changed here.</p>
        {:else}
          <form class="lan-form" aria-label="Access from other devices" onsubmit={(event) => {
            event.preventDefault();
            void run(save);
          }}>
            <label class="check">
              <input type="checkbox" bind:checked={wanted} disabled={!owner || busy || totpMissing} />
              Allow access from other devices
            </label>
            {#if !owner}
              <p class="field-hint">Only an Owner can change this.</p>
            {:else}
              {#if totpMissing}
                <p class="field-error" role={totpRefused ? 'alert' : undefined}>
                  {totpMessage} <a href="#security">Go to two-step verification</a>.
                </p>
              {/if}
              <button class="button primary" type="submit" disabled={busy || totpMissing || wanted === settings.enabled}>
                {busy ? 'Saving…' : 'Save access setting'}
              </button>
            {/if}
          </form>
        {/if}

        {#if settings.enabled}
          <h3>Addresses</h3>
          <ul class="urls">
            {#each settings.urls as url (url)}<li><a href={url}>{url}</a></li>{/each}
          </ul>
          {#if fingerprint}
            <h3>Certificate fingerprint</h3>
            <code class="mono fingerprint">{fingerprint}</code>
            <p class="field-hint">
              Compare this fingerprint when another device connects; browsers will warn about the self-signed
              certificate.
            </p>
          {/if}
          <h3>Network discovery</h3>
          {#if settings.advertising}
            <p class="field-hint">This server is advertised on the local network (mDNS).</p>
          {:else}
            <p class="field-hint">
              This server is not advertised on the local network (mDNS).
              {#if settings.advertiseError}{settings.advertiseError}{/if}
            </p>
          {/if}
          <p class="field-hint">
            Admins without two-step verification will be asked to set it up at next sign-in.
          </p>
        {/if}

        {#if settings.available}
          <p class="field-hint">
            On Windows, the desktop app asks for administrator approval to add the firewall rule named
            “{settings.firewallRuleName}”.
          </p>
        {/if}
      {/if}
    </div>
  </section>
{/if}

<style>
  .lan-body, .lan-form { display: grid; gap: 0.75rem; min-width: 0; justify-items: start; }
  .lan-body { max-width: 40rem; padding: 0 18px 18px; }
  .lan-body p, .lan-body h3 { margin: 0; }
  .lan-body h3 { font-size: .9rem; }
  .lan-form .check { display: flex; align-items: flex-start; gap: 0.5rem; margin: 0; font-weight: 620; }
  .lan-form .check input { width: auto; min-height: auto; margin-top: 0.2rem; }
  .field-hint { color: var(--muted); font-size: 0.82rem; line-height: 1.5; }
  .urls { margin: 0; padding-left: 1.1em; min-width: 0; overflow-wrap: anywhere; font-size: .84rem; }
  .fingerprint { max-width: 100%; overflow-wrap: anywhere; }
</style>
