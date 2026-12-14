<script lang="ts">
  import { onMount } from 'svelte';
  import RecoveryCodes from './RecoveryCodes.svelte';
  import TotpSetup from './TotpSetup.svelte';
  import { focusOnMount, type Security, type SignIn } from './security.svelte';
  import './security.css';

  let { security, signIn }: { security: Security; signIn: SignIn } = $props();
  const busy = $derived(Boolean(security.busy) || signIn.busy);

  onMount(() => {
    void security.startEnrolment();
    return () => security.clear();
  });
</script>

<h1 tabindex="-1" {@attach focusOnMount}>Set up two-step verification</h1>
<p>
  Two-step verification is required for this account because this server is reachable from other devices.
  Set it up to continue to the dashboard.
</p>
{#if security.error || signIn.error}
  <p class="banner error" role="alert">{security.error || signIn.error}</p>
{:else if security.notice}
  <p class="banner" role="status">{security.notice}</p>
{/if}
{#if security.recoveryCodes.length}
  <RecoveryCodes codes={security.recoveryCodes} level={2} onDone={() => {
    security.clear();
    void signIn.enrolled();
  }} />
{:else if security.enrolment}
  <TotpSetup {security} enrolment={security.enrolment} focus={false} />
{:else if security.busy === 'enrol'}
  <p role="status">Preparing a new setup key…</p>
{:else}
  <button class="button primary" disabled={busy} onclick={() => security.startEnrolment()}>Try again</button>
{/if}
<button class="button secondary" disabled={busy} onclick={() => signIn.logout()}>
  {signIn.busy ? 'Signing out…' : 'Sign out'}
</button>
