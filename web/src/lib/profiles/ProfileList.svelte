<script lang="ts">
  import type { Profiles } from './profiles.svelte';
  import { languageLabel, signed } from './labels';

  let { profiles, allowed }: { profiles: Profiles; allowed: (permission: string) => boolean } = $props();
  const busy = $derived(Boolean(profiles.busy));
  const editing = $derived(Boolean(profiles.profileDraft || profiles.formatDraft));
</script>

<section id="quality-profiles" class="panel" aria-labelledby="quality-profiles-title">
  <header class="panel-head">
    <h2 id="quality-profiles-title">Quality profiles</h2>
    {#if allowed('profile:create')}
      <button class="button primary" type="button" disabled={busy || editing || !profiles.qualities.length}
        onclick={() => profiles.startCreateProfile()}>New quality profile</button>
    {/if}
  </header>
  {#if profiles.profiles.length}
    <ul class="records">
      {#each profiles.profiles as profile (profile.id)}
        {@const key = `profile:${profile.id}`}
        <li class="record profile" data-profile={profile.id}>
          <div class="record-top">
            <strong>{profile.name}</strong>
            {#each profile.slots as slot (slot)}<span class="pill" data-tone="good">Slot {slot}</span>{/each}
            <span class="subtle">Version {profile.version}</span>
          </div>
          {#if profile.description}<p class="detail">{profile.description}</p>{/if}
          <dl class="facts">
            <dt>Allowed</dt>
            <dd>{profiles.allowedItems(profile.items).map((item) => item.name).join(', ') || 'None'}</dd>
            <dt>Cutoff</dt><dd>{profile.cutoff}</dd>
            <dt>Upgrades</dt>
            <dd>{profile.upgradesAllowed
              ? `Until score ${profile.upgradeUntilScore}, in steps of ${profile.upgradeScoreIncrement}`
              : 'Off'}</dd>
            <dt>Minimum score</dt><dd>{profile.minFormatScore}</dd>
            <dt>Language</dt><dd>{languageLabel(profile.language)}</dd>
            {#if profile.formatScores.length}
              <dt>Format scores</dt>
              <dd>
                <ul class="score-list">
                  {#each profile.formatScores as entry (entry.formatId)}
                    <li>{profiles.formatName(entry.formatId)} <code>{signed(entry.score)}</code></li>
                  {/each}
                </ul>
              </dd>
            {/if}
          </dl>
          {#if profile.origin !== 'local'}
            <p class="subtle" data-origin={profile.origin}>From a linked profile database{profile.origin === 'detached' ? ' (removed upstream, kept as a detached copy)' : ''}. Change it under Profile databases.</p>
          {/if}
          <div class="profile-actions">
            {#if allowed('profile:update') && profile.origin === 'local'}
              <button class="button secondary" type="button" disabled={busy || editing}
                onclick={() => profiles.startEditProfile(profile)}>
                Edit<span class="visually-hidden"> {profile.name}</span>
              </button>
            {/if}
            {#if allowed('profile:create')}
              <button class="button secondary" type="button" disabled={busy || editing}
                onclick={() => profiles.startCreateProfile(profile)}>
                Copy<span class="visually-hidden"> {profile.name}</span>
              </button>
            {/if}
            {#if allowed('profile:delete') && profile.origin === 'local'}
              {#if profiles.confirming === key}
                <span class="confirm-text">Delete {profile.name}? This cannot be undone.</span>
                <button class="button danger" type="button" disabled={busy} onclick={() => profiles.deleteProfile(profile)}>
                  Confirm delete<span class="visually-hidden"> {profile.name}</span>
                </button>
                <button class="button secondary" type="button" onclick={() => profiles.cancelDelete()}>Keep profile</button>
              {:else}
                <button class="button danger" type="button" disabled={busy} onclick={() => profiles.requestDelete(key)}>
                  Delete<span class="visually-hidden"> {profile.name}</span>
                </button>
              {/if}
            {/if}
          </div>
          {#if profiles.deleteError?.key === key}
            <p class="inline-error" role="alert">{profiles.deleteError.message}</p>
          {/if}
        </li>
      {/each}
    </ul>
  {:else}
    <p class="empty" role="status">{profiles.state === 'loading' ? 'Loading quality profiles…' : 'No quality profiles yet.'}</p>
  {/if}
</section>
