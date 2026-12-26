<script lang="ts">
  import type { RequestBook } from './requests.svelte';

  // The TV slots this principal may request, default first (listMyRequestSlots).
  // With `fixed`, the slot already chosen is named but cannot change here.
  let { book, fixed = false, onchange }: { book: RequestBook; fixed?: boolean; onchange?: () => void } = $props();

  const slots = $derived(book.tvSlots ?? []);
  const slot = $derived(book.tvSlot);

  function describe(choice: { name: string; default: boolean; autoApprove: boolean }) {
    return `${choice.name}${choice.default ? ' (default)' : ''}${choice.autoApprove ? '' : ' · needs approval'}`;
  }
</script>

{#if slot && (fixed || slots.length === 1)}
  <p class="detail">TV slot: {describe(slot)}</p>
{:else if slot}
  <label>TV slot
    <select value={slot.id} onchange={(event) => { book.chosenTVSlot = event.currentTarget.value; onchange?.(); }}>
      {#each slots as choice (choice.id)}
        <option value={choice.id}>{describe(choice)}</option>
      {/each}
    </select>
  </label>
{:else if book.tvSlots}
  <p class="detail">You cannot request TV series in any slot.</p>
{/if}
