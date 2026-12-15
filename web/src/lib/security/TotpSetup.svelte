<script lang="ts">
  import type { Schema } from '$lib/api';
  import CodeField from './CodeField.svelte';
  import { focusOnMount, type Security } from './security.svelte';

  let { security, enrolment, focus = true, onCancel }: {
    security: Security;
    enrolment: Schema['TotpEnrolment'];
    focus?: boolean;
    onCancel?: () => void;
  } = $props();
  let code = $state('');
  const busy = $derived(Boolean(security.busy));

  function select(event: FocusEvent) {
    (event.currentTarget as HTMLInputElement).select();
  }
</script>

<div class="totp-setup">
  <p>
    Add Bonnyread to your authenticator app with the setup key or the setup URI
    ({enrolment.algorithm}, {enrolment.digits} digits, {enrolment.period}-second period), then enter the code it shows.
  </p>
  <label for="totp-secret">Setup key</label>
  <input id="totp-secret" class="mono" value={enrolment.secret} readonly onfocus={select} {@attach focus && focusOnMount} />
  <label for="totp-uri">Setup URI</label>
  <input id="totp-uri" class="mono" value={enrolment.otpauthUri} readonly onfocus={select} />
  <form onsubmit={async (event) => {
    event.preventDefault();
    const value = code.trim();
    code = '';
    await security.confirmEnrolment(value);
  }}>
    <CodeField id="totp-confirm-code" bind:value={code} disabled={busy} />
    <div class="form-actions">
      <button class="button primary" disabled={busy}>{security.busy === 'confirm' ? 'Confirming…' : 'Confirm setup'}</button>
      {#if onCancel}
        <button type="button" class="button secondary" disabled={busy} onclick={onCancel}>Cancel setup</button>
      {/if}
    </div>
  </form>
</div>
