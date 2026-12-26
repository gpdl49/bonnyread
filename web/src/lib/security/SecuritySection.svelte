<script lang="ts">
  import { onMount } from 'svelte';
  import ApiKeys from './ApiKeys.svelte';
  import DevicePairing from './DevicePairing.svelte';
  import PasswordPanel from './PasswordPanel.svelte';
  import TotpPanel from './TotpPanel.svelte';
  import type { Security } from './security.svelte';
  import './security.css';

  let { security }: { security: Security } = $props();

  // Secrets and recovery codes are dropped with the section (sign-out or session end).
  onMount(() => {
    void security.load();
    return () => security.clear();
  });
</script>

<section id="security" class="panel security" aria-labelledby="security-title">
  <header class="panel-head"><h2 id="security-title">Security</h2></header>
  {#if security.error}
    <p class="security-message error" role="alert">{security.error}</p>
  {:else if security.notice}
    <p class="security-message" role="status">{security.notice}</p>
  {/if}
  <TotpPanel {security} />
  {#if security.principal?.user.kind === 'human' && security.principal.credentialKind === 'session'}
    <PasswordPanel {security} />
    <DevicePairing {security} />
  {/if}
  <ApiKeys {security} />
</section>
