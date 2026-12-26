<script lang="ts">
  import type { Profiles } from './profiles.svelte';

  let { profiles, allowed }: { profiles: Profiles; allowed: (permission: string) => boolean } = $props();
  const busy = $derived(Boolean(profiles.busy));
  const editable = $derived(allowed('profile:update'));
</script>

<section id="tv-slot-profiles" class="panel" aria-labelledby="tv-slot-profiles-title">
  <header class="panel-head"><h2 id="tv-slot-profiles-title">TV slot profiles</h2></header>
  <form class="panel-body" onsubmit={(event) => { event.preventDefault(); void profiles.saveTVSlots(); }}>
    <p>New series placements in a TV slot use its profile. Linking a profile also moves the slot's existing series to it.</p>
    {#if profiles.tvSlots.length}
      <div class="slot-fields">
        {#each profiles.tvSlots as link (link.slotDefinitionId)}
          <div>
            <label for={`tv-slot-profile-${link.slotDefinitionId}`}><span class="visually-hidden">TV profile for </span>{link.slot}</label>
            <select id={`tv-slot-profile-${link.slotDefinitionId}`} bind:value={profiles.tvSelection[link.slotDefinitionId]} disabled={busy || !editable}>
              {#if !link.profileId}<option value={0}>Built-in TV profile</option>{/if}
              {#each profiles.tvProfiles as profile (profile.id)}<option value={profile.id}>{profile.name}</option>{/each}
            </select>
          </div>
        {/each}
      </div>
    {:else}
      <p class="empty">No TV slots yet. Configure the TV library to create one.</p>
    {/if}
    {#if profiles.tvError}<p class="inline-error" role="alert">{profiles.tvError}</p>{/if}
    {#if editable && profiles.tvSlots.length}
      <div class="form-actions">
        <button class="button primary" disabled={busy || !profiles.tvDirty}>Save TV slot links</button>
        <button class="button secondary" type="button" disabled={busy || !profiles.tvDirty} onclick={() => profiles.resetTVSlots()}>
          Undo changes
        </button>
      </div>
    {/if}
  </form>
</section>
