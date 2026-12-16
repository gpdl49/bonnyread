<script lang="ts">
  import type { Security } from './security.svelte';

  let { security }: { security: Security } = $props();
  const change = $derived(security.password);
  let current = $state('');
  let next = $state('');
  let confirm = $state('');
  let mismatch = $state('');
  const busy = $derived(Boolean(change.busy));
  const error = $derived(mismatch || change.error);
  const newPasswordError = $derived(change.passwordError);

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    mismatch = '';
    change.error = '';
    change.notice = '';
    if (next !== confirm) {
      mismatch = 'The new passwords do not match.';
      return;
    }
    const value = current;
    const chosen = next;
    current = '';
    if (await change.change(value, chosen)) {
      next = '';
      confirm = '';
    } else if (change.passwordError) {
      next = chosen;
      current = value;
    }
  }
</script>

<div class="security-part">
  <form class="security-form" aria-labelledby="password-title" onsubmit={submit}>
    <h3 id="password-title">Change password</h3>
    {#if error}
      <p class="security-message error" role="alert">{error}</p>
    {:else if change.notice}
      <p class="security-message" role="status">{change.notice}</p>
    {/if}
    <label for="password-current">Current password</label>
    <input id="password-current" type="password" bind:value={current} autocomplete="current-password" maxlength="1024"
      required disabled={busy} />
    <label for="password-new">New password</label>
    <input id="password-new" type="password" bind:value={next} autocomplete="new-password" minlength="12" maxlength="1024"
      required disabled={busy} aria-describedby={newPasswordError ? 'password-new-error password-new-hint' : 'password-new-hint'}
      aria-invalid={newPasswordError ? 'true' : undefined} />
    {#if newPasswordError}
      <p id="password-new-error" class="field-error" role="alert">{newPasswordError}</p>
    {/if}
    <small id="password-new-hint" class="field-hint">
      12 to 1024 characters. Changing it signs out your other sessions and stops your API keys.
    </small>
    <label for="password-confirm">Confirm new password</label>
    <input id="password-confirm" type="password" bind:value={confirm} autocomplete="new-password" minlength="12"
      maxlength="1024" required disabled={busy} />
    <div class="form-actions">
      <button class="button primary" disabled={busy}>{busy ? 'Changing…' : 'Change password'}</button>
    </div>
  </form>
</div>
