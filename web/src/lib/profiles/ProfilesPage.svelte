<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import type { Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';
  import { Profiles, unavailableMessage } from './profiles.svelte';
  import DelayProfiles from '$lib/delay/DelayProfiles.svelte';
  import BlocklistPanel from './BlocklistPanel.svelte';
  import FormatEditor from './FormatEditor.svelte';
  import FormatList from './FormatList.svelte';
  import ProfileEditor from './ProfileEditor.svelte';
  import ProfileDatabases from './ProfileDatabases.svelte';
  import ProfileList from './ProfileList.svelte';
  import QualitySizes from './QualitySizes.svelte';
  import SlotLinks from './SlotLinks.svelte';
  import TVSlotLinks from './TVSlotLinks.svelte';
  import PresetsPanel from './PresetsPanel.svelte';
  import './profiles.css';

  let { principal, unauthenticated, loadPrincipal }: {
    principal: Schema['Principal'] | undefined;
    unauthenticated: () => void;
    // The dashboard's security section drops the principal when it unmounts,
    // so the page reloads it before deciding which lists it may read.
    loadPrincipal: () => Promise<unknown>;
  } = $props();

  const allowed = (permission: string) => can(principal, permission);
  const profiles = new Profiles(base, () => unauthenticated(), allowed);
  // Applying a preset changes settings that other panels show.
  let applications = $state(0);

  onMount(() => {
    void loadPrincipal().then(() => profiles.load());
  });
</script>

{#if profiles.state === 'unavailable'}
  <section id="profiles-unavailable" class="panel" aria-labelledby="profiles-unavailable-title">
    <header class="panel-head"><h2 id="profiles-unavailable-title">Quality profiles</h2></header>
    <p class="empty" role="status">{unavailableMessage}</p>
  </section>
{:else}
  {#if profiles.error}
    <p class="banner error" role="alert">{profiles.error}</p>
  {:else if profiles.notice}
    <p class="banner" role="status">{profiles.notice}</p>
  {/if}
  {#if profiles.loadErrors.length}
    <div class="banner error" role="status">
      <strong>Some profile data could not be loaded.</strong>
      <ul>{#each profiles.loadErrors as error (error)}<li>{error}</li>{/each}</ul>
    </div>
  {/if}
  <div class="profiles-grid">
    <div class="column">
      <ProfileList {profiles} {allowed} />
      {#if profiles.profileDraft}
        <ProfileEditor {profiles} draft={profiles.profileDraft} />
      {/if}
    </div>
    <div class="column">
      <SlotLinks {profiles} {allowed} />
      <TVSlotLinks {profiles} {allowed} />
      <FormatList {profiles} {allowed} />
      {#if profiles.formatDraft}
        <FormatEditor {profiles} draft={profiles.formatDraft} />
      {/if}
    </div>
    <div class="wide delay-grid"><DelayProfiles {base} {allowed} unauthenticated={() => unauthenticated()} /></div>
    {#if allowed('profile:read')}
      <div class="wide">
        {#key applications}<QualitySizes editable={allowed('profile:update')} {unauthenticated} />{/key}
      </div>
      <div class="wide">
        <PresetsPanel manage={allowed('profile:manage')} {unauthenticated} applied={() => { applications += 1; }} />
      </div>
      <div class="wide"><ProfileDatabases {base} {allowed} {unauthenticated} /></div>
    {/if}
    {#if profiles.blocklistState !== 'hidden'}
      <div class="wide"><BlocklistPanel {profiles} {allowed} /></div>
    {/if}
  </div>
{/if}
