<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { OwnerSetup, takeSetupSecret } from '$lib/security/setup.svelte';
  import '../dashboard.css';

  // Headless first-Owner setup (API-100): the server prints /setup#t=<secret>.
  const setup = new OwnerSetup(base);
  let username = $state('');
  let password = $state('');
  let confirm = $state('');
  let mismatch = $state('');

  onMount(() => {
    void setup.claim(takeSetupSecret(location, history));
  });

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    mismatch = '';
    if (password !== confirm) {
      mismatch = 'The passwords do not match.';
      return;
    }
    if (await setup.complete(username.trim(), password)) {
      password = '';
      confirm = '';
      // The dashboard picks up the new session, or asks for TOTP enrolment.
      location.assign(`${base}/`);
    }
  }
</script>

<main class="auth">
  <div class="auth-card">
    <div class="brand">
      <span class="brand-mark" aria-hidden="true"><i></i><i></i><i></i><i></i><i></i><i></i></span>
      <span class="wordmark">Bonnyread</span>
    </div>
    <h1>Create the Owner</h1>
    {#if setup.step === 'claiming'}
      <p role="status">Checking the setup link…</p>
    {:else if setup.step === 'failed'}
      <p class="banner error" role="alert">{setup.error}</p>
      <a class="button secondary" href={`${base}/`}>Go to sign-in</a>
    {:else if setup.step === 'done'}
      <p role="status">{setup.totpRequired ? 'Owner created. Set up two-step verification next…' : 'Owner created. Opening Bonnyread…'}</p>
    {:else}
      <p>This account manages the server. The setup link stops working once the Owner exists.</p>
      {#if mismatch || setup.error}
        <p class="banner error" role="alert">{mismatch || setup.error}</p>
      {/if}
      <form onsubmit={submit}>
        <label for="setup-username">Username</label>
        <input id="setup-username" bind:value={username} autocomplete="username" maxlength="64" required disabled={setup.busy} />
        <label for="setup-password">Password</label>
        <input id="setup-password" type="password" bind:value={password} autocomplete="new-password" minlength="12"
          maxlength="1024" required disabled={setup.busy} aria-invalid={setup.passwordError ? 'true' : undefined}
          aria-describedby={setup.passwordError ? 'setup-password-error setup-password-hint' : 'setup-password-hint'} />
        {#if setup.passwordError}
          <p id="setup-password-error" class="field-error" role="alert">{setup.passwordError}</p>
        {/if}
        <small id="setup-password-hint" class="field-hint">12 to 1024 characters.</small>
        <label for="setup-confirm">Confirm password</label>
        <input id="setup-confirm" type="password" bind:value={confirm} autocomplete="new-password" minlength="12"
          maxlength="1024" required disabled={setup.busy} />
        <button class="button primary" disabled={setup.busy}>{setup.busy ? 'Creating…' : 'Create Owner'}</button>
      </form>
    {/if}
  </div>
</main>
