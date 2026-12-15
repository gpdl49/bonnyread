<script lang="ts">
  import CodeField from './CodeField.svelte';
  import RecoveryCodes from './RecoveryCodes.svelte';
  import TotpSetup from './TotpSetup.svelte';
  import { focusOnMount, proofOf, type Security } from './security.svelte';

  let { security }: { security: Security } = $props();
  let mode = $state<'idle' | 'disable' | 'regenerate'>('idle');
  let code = $state('');
  let recovery = $state(false);
  const busy = $derived(Boolean(security.busy));
  const principal = $derived(security.principal);

  function open(next: typeof mode) {
    mode = next;
    code = '';
    recovery = false;
  }

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    const value = code;
    code = '';
    const done = mode === 'disable'
      ? await security.disable(proofOf(value, recovery))
      : await security.regenerate(value.trim());
    if (done) open('idle');
  }
</script>

<div class="security-part">
  <h3>Two-step verification</h3>
  {#if principal}
    <dl class="facts">
      <dt>Status</dt><dd>{principal.totp.enrolled ? 'Enrolled' : 'Not enrolled'}</dd>
      <dt>Required for this account</dt><dd>{principal.totp.required ? 'Required' : 'Not required'}</dd>
      <dt>Server</dt><dd>{principal.loopbackOnly ? 'Loopback only' : 'Reachable from other devices'}</dd>
      {#if principal.totp.enrolled}
        <dt>Recovery codes</dt><dd>{principal.totp.recoveryCodesRemaining} remaining</dd>
      {/if}
    </dl>
  {:else}
    <p>{security.busy === 'load' ? 'Loading your sign-in security…' : 'Sign-in security is not available.'}</p>
  {/if}

  {#if security.recoveryCodes.length}
    <RecoveryCodes codes={security.recoveryCodes} level={4} onDone={() => security.dismissCodes()} />
  {:else if security.enrolment}
    <TotpSetup {security} enrolment={security.enrolment} onCancel={() => security.cancelEnrolment()} />
  {:else if mode !== 'idle'}
    <form class="security-form" onsubmit={submit}>
      <h4 tabindex="-1" {@attach focusOnMount}>
        {mode === 'disable' ? 'Turn off two-step verification' : 'Replace recovery codes'}
      </h4>
      <p>{mode === 'disable' ? 'Confirm with a current code or a recovery code.' :
        'Confirm with a current code. Your earlier recovery codes stop working.'}</p>
      <CodeField id="totp-manage-code" bind:value={code} bind:recovery allowRecovery={mode === 'disable'} disabled={busy} />
      <div class="form-actions">
        {#if mode === 'disable'}
          <button class="button danger" disabled={busy}>{security.busy === 'disable' ? 'Turning off…' : 'Turn off'}</button>
        {:else}
          <button class="button primary" disabled={busy}>{security.busy === 'regenerate' ? 'Replacing…' : 'Replace codes'}</button>
        {/if}
        <button type="button" class="button secondary" disabled={busy} onclick={() => open('idle')}>Cancel</button>
      </div>
    </form>
  {:else if principal && !principal.totp.enrolled}
    <div class="form-actions">
      <button class="button primary" disabled={busy} onclick={() => security.startEnrolment()}>
        {security.busy === 'enrol' ? 'Preparing…' : 'Set up two-step verification'}
      </button>
    </div>
  {:else if principal}
    <div class="form-actions">
      <button class="button secondary" disabled={busy} onclick={() => open('regenerate')}>Replace recovery codes</button>
      <button class="button danger" disabled={busy || principal.totp.required} onclick={() => open('disable')}
        aria-describedby={principal.totp.required ? 'totp-required-note' : undefined}>
        Turn off two-step verification
      </button>
    </div>
    {#if principal.totp.required}
      <p id="totp-required-note">
        Two-step verification is required for Owners and Admins on a server reachable from other devices,
        so it cannot be turned off.
      </p>
    {/if}
  {/if}
</div>
