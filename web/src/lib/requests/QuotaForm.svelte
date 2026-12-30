<script lang="ts">
  import { maxQuotaDays, type ConfiguredQuota, type QuotaSetting } from './policy.svelte';

  let { label, unit, initial, busy, saving, save, cancel }: {
    label: string;
    unit: string;
    initial: ConfiguredQuota;
    busy: boolean;
    saving: boolean;
    save: (setting: QuotaSetting) => Promise<boolean>;
    cancel: () => void;
  } = $props();

  const id = `quota-${Math.random().toString(36).slice(2, 10)}`;
  // The form starts from the configured setting, or a 7-day window.
  // svelte-ignore state_referenced_locally
  let unlimited = $state(initial ? initial.limit === null : false);
  // svelte-ignore state_referenced_locally
  let limit = $state<number | null>(initial?.limit ?? null);
  // svelte-ignore state_referenced_locally
  let days = $state<number | null>(initial?.days ?? 7);

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    if (days === null || (!unlimited && limit === null)) return;
    if (await save({ limit: unlimited ? null : limit, days })) cancel();
  }
</script>

<form class="lookup quota-form" aria-label={label} onsubmit={submit}>
  <label class="check"><input type="checkbox" bind:checked={unlimited} /> No limit</label>
  <div class="field-row">
    <label for="{id}-limit">Limit ({unit})</label>
    <input id="{id}-limit" type="number" min="0" step="1" required={!unlimited} disabled={unlimited} bind:value={limit} />
    <label for="{id}-days">Rolling window (days)</label>
    <input id="{id}-days" type="number" min="1" max={maxQuotaDays} step="1" required bind:value={days} />
  </div>
  <div class="field-row">
    <button class="button primary" disabled={busy}>{saving ? 'Saving…' : 'Save quota'}</button>
    <button type="button" class="button secondary" disabled={busy} onclick={cancel}>Cancel</button>
  </div>
</form>

<style>
  .quota-form { margin-top: 8px; display: grid; gap: 6px; }
  .check { display: flex; align-items: center; gap: 6px; }
  input[type='number'] { width: 8rem; }
</style>
