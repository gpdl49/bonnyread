<script lang="ts">
  import type { Profiles } from './profiles.svelte';
  import { movieSlots } from './labels';

  let { profiles, allowed }: { profiles: Profiles; allowed: (permission: string) => boolean } = $props();
  const busy = $derived(Boolean(profiles.busy));
  const editable = $derived(allowed('profile:update'));
</script>

<section id="slot-profiles" class="panel" aria-labelledby="slot-profiles-title">
  <header class="panel-head"><h2 id="slot-profiles-title">Slot profiles</h2></header>
  <form class="panel-body" onsubmit={(event) => { event.preventDefault(); void profiles.saveSlots(); }}>
    <p>Each movie slot evaluates releases with one quality profile.</p>
    <div class="slot-fields">
      {#each movieSlots as slot (slot)}
        <div>
          <label for={`slot-profile-${slot}`}><span class="visually-hidden">Profile for </span>{slot}</label>
          <select id={`slot-profile-${slot}`} bind:value={profiles.slotSelection[slot]} disabled={busy || !editable}>
            {#if !profiles.linkedProfile(slot)}<option value={0}>Not linked</option>{/if}
            {#each profiles.profiles as profile (profile.id)}<option value={profile.id}>{profile.name}</option>{/each}
          </select>
        </div>
      {/each}
    </div>
    {#if profiles.slotError}<p class="inline-error" role="alert">{profiles.slotError}</p>{/if}
    {#if editable}
      <div class="form-actions">
        <button class="button primary" disabled={busy || !profiles.slotsDirty}>Save slot links</button>
        <button class="button secondary" type="button" disabled={busy || !profiles.slotsDirty} onclick={() => profiles.resetSlots()}>
          Undo changes
        </button>
      </div>
    {/if}
  </form>
</section>
