<script lang="ts">
  import { base } from '$app/paths';
  import { createAPI, describe, read, type Schema } from '$lib/api';
  import { isOwner } from './permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  const endpoint = '/api/v1/settings/identity';

  let settings = $state<Schema['IdentitySettings']>();
  let online = $state(false);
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

  async function load() {
    settings = await read(api.GET(endpoint));
    online = settings.breachedPasswordOnlineCheck;
  }

  async function save() {
    settings = await read(api.PUT(endpoint, { body: { breachedPasswordOnlineCheck: online } }));
    online = settings.breachedPasswordOnlineCheck;
    status = 'Identity settings saved.';
  }
</script>

{#if visible}
  <section id="identity-settings" class="panel" aria-labelledby="identity-settings-title">
    <h2 id="identity-settings-title">Identity</h2>
    <p class="panel-intro">
      Password policy uses a bundled breached-password list on the server. You can optionally also check new and
      changed passwords against Have I Been Pwned using k-anonymity: only the first five hexadecimal characters of
      the password’s SHA-1 hash are sent. The online check is off by default, and if it fails only the bundled list
      applies.
    </p>
    {#if error}<p class="banner error" role="alert">{error}</p>{/if}
    {#if status}<p class="banner" role="status">{status}</p>{/if}
    {#if settings}
      <form class="identity-form" aria-label="Identity settings" onsubmit={(event) => {
        event.preventDefault();
        void run(save);
      }}>
        <label class="check">
          <input type="checkbox" bind:checked={online} disabled={busy} />
          Check new and changed passwords with Have I Been Pwned
        </label>
        <p class="field-hint">
          The bundled list still applies when this is off or when the online check cannot run.
          {#if settings.bundledBreachedPasswords != null}
            ({settings.bundledBreachedPasswords.toLocaleString()} entries bundled.)
          {/if}
        </p>
        <button class="button primary" type="submit" disabled={busy}>{busy ? 'Saving…' : 'Save identity settings'}</button>
      </form>
    {/if}
  </section>
{/if}

<style>
  .identity-form { display: grid; gap: 0.75rem; max-width: 40rem; padding: 0 18px 18px; }
  .identity-form .check { display: flex; align-items: flex-start; gap: 0.5rem; font-weight: 620; }
  .identity-form .check input { width: auto; min-height: auto; margin-top: 0.2rem; }
  .field-hint { margin: 0; color: var(--muted); font-size: 0.82rem; line-height: 1.5; }
</style>