<script lang="ts">
  import { base } from '$app/paths';
  import { onDestroy } from 'svelte';
  import { can } from './permissions';
  import { capWithin, DevicePairing, readOnlyCap } from './pairing.svelte';
  import type { Security } from './security.svelte';

  let { security }: { security: Security } = $props();
  const pairing = new DevicePairing(base);
  let readOnly = $state(false);
  let now = $state(Date.now());
  const timer = setInterval(() => { now = Date.now(); }, 1000);
  const remaining = $derived(pairing.pairing ? Math.max(0, Date.parse(pairing.pairing.expiresAt) - now) : 0);
  const expired = $derived(Boolean(pairing.pairing) && remaining === 0);

  onDestroy(() => {
    clearInterval(timer);
    pairing.clear();
  });

  function start(event: SubmitEvent) {
    event.preventDefault();
    const cap = readOnly ? capWithin(readOnlyCap, (permission) => can(security.principal, permission)) : undefined;
    if (cap?.length === 0) {
      pairing.error = 'Your account has no read permissions to give a read-only device.';
      return;
    }
    void pairing.create(cap);
  }

  function countdown(ms: number) {
    const seconds = Math.ceil(ms / 1000);
    return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`;
  }
</script>

<div class="security-part">
  <form class="security-form" aria-labelledby="pairing-title" onsubmit={start}>
    <h3 id="pairing-title">Pair a device</h3>
    <p class="field-hint">Enter the code in the Bonnyread app on another computer. It works once, for 10 minutes.</p>
    {#if pairing.error}
      <p class="security-message error" role="alert">{pairing.error}</p>
    {/if}
    <label class="check"><input type="checkbox" bind:checked={readOnly} disabled={pairing.busy} /> Read-only device</label>
    <div class="form-actions">
      <button class="button primary" disabled={pairing.busy}>{pairing.busy ? 'Creating…' : pairing.pairing ? 'New code' : 'Show pairing code'}</button>
    </div>
    {#if pairing.pairing}
      <div class="pairing-code" role="status" aria-live="polite">
        {#if expired}
          <p>The code expired. Create a new one.</p>
        {:else}
          <p>Pairing code <strong class="code" aria-label={`Pairing code ${pairing.pairing.code.split('').join(' ')}`}>{pairing.pairing.code}</strong></p>
          <p class="field-hint">Expires in {countdown(remaining)}{pairing.pairing.cap ? ' · read-only' : ''}.</p>
          <details>
            <summary>Pairing link</summary>
            <code class="pairing-link">{pairing.pairing.link}</code>
          </details>
        {/if}
      </div>
    {/if}
  </form>
</div>
