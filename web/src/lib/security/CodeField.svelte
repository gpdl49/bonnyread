<script lang="ts">
  import { tick } from 'svelte';

  let {
    id,
    value = $bindable(''),
    recovery = $bindable(false),
    allowRecovery = false,
    disabled = false
  }: { id: string; value?: string; recovery?: boolean; allowRecovery?: boolean; disabled?: boolean } = $props();

  let input = $state<HTMLInputElement>();

  async function toggle() {
    recovery = !recovery;
    value = '';
    await tick();
    input?.focus();
  }
</script>

<div class="code-field">
  {#if recovery}
    <label for={id}>Recovery code</label>
    <input {id} bind:this={input} bind:value autocomplete="off" autocapitalize="off" spellcheck="false"
      maxlength="32" required {disabled} />
  {:else}
    <label for={id}>Authentication code</label>
    <input {id} bind:this={input} bind:value inputmode="numeric" autocomplete="one-time-code" pattern={'[0-9]{6}'}
      maxlength="6" required aria-describedby={`${id}-hint`} {disabled} />
    <small id={`${id}-hint`} class="field-hint">The 6-digit code from your authenticator app.</small>
  {/if}
  {#if allowRecovery}
    <button type="button" class="link-button" {disabled} onclick={toggle}>
      {recovery ? 'Use an authentication code' : 'Use a recovery code'}
    </button>
  {/if}
</div>
