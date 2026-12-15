<script lang="ts">
  import CodeField from './CodeField.svelte';
  import { focusOnMount, proofOf, type SignIn } from './security.svelte';
  import './security.css';

  let { signIn }: { signIn: SignIn } = $props();
  let code = $state('');
  let recovery = $state(false);
</script>

<h1 tabindex="-1" {@attach focusOnMount}>Two-step verification</h1>
<p>{recovery ? 'Enter one of your saved recovery codes. Each code works once.' :
  'Enter the code from your authenticator app to finish signing in.'}</p>
{#if signIn.error}
  <p class="banner error" role="alert">{signIn.error}</p>
{/if}
<form onsubmit={(event) => {
  event.preventDefault();
  const proof = proofOf(code, recovery);
  code = '';
  void signIn.verify(proof);
}}>
  <CodeField id="login-code" bind:value={code} bind:recovery allowRecovery disabled={signIn.busy} />
  <button class="button primary" disabled={signIn.busy}>{signIn.busy ? 'Verifying…' : 'Verify'}</button>
</form>
<button class="button secondary" disabled={signIn.busy} onclick={() => signIn.reset()}>Start over</button>
