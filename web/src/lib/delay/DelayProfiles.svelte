<script lang="ts">
  import { onMount } from 'svelte';
  import { movieSlots } from '$lib/profiles/labels';
  import { Delays, duration } from './delay.svelte';
  import './delay.css';

  let { base, allowed, unauthenticated }: {
    base: string;
    allowed: (permission: string) => boolean;
    unauthenticated: () => void;
  } = $props();

  // svelte-ignore state_referenced_locally
  const delays = new Delays(base, () => unauthenticated());
  const busy = $derived(Boolean(delays.busy));
  const editable = $derived(allowed('profile:update'));

  onMount(() => {
    void delays.load();
  });

  function protocol(value: string) {
    return value === 'torrent' ? 'Torrent' : 'Usenet';
  }
</script>

{#if delays.state === 'ready'}
  <section id="delay-profiles" class="panel" aria-labelledby="delay-profiles-title">
    <header class="panel-head">
      <h2 id="delay-profiles-title">Delay profiles</h2>
      {#if allowed('profile:create')}
        <button class="button primary" type="button" disabled={busy || Boolean(delays.draft)} onclick={() => delays.startCreate()}>
          New delay profile
        </button>
      {/if}
    </header>
    <div class="panel-body">
      <p>Automatic search and RSS hold an accepted release for the slot's delay, so a better release can replace it.</p>
      {#if delays.error}<p class="inline-error" role="alert">{delays.error}</p>{/if}
      {#if delays.notice}<p class="subtle" role="status">{delays.notice}</p>{/if}
    </div>
    {#if delays.profiles.length}
      <ul class="records">
        {#each delays.profiles as profile (profile.id)}
          <li class="record delay-profile">
            <div class="record-top">
              <strong>{profile.name}</strong>
              {#each profile.slots as slot (slot)}<span class="pill" data-tone="good">Slot {slot}</span>{/each}
            </div>
            <dl class="facts">
              <dt>Usenet delay</dt><dd>{duration(profile.usenetDelaySeconds)}</dd>
              <dt>Torrent delay</dt><dd>{duration(profile.torrentDelaySeconds)}</dd>
              <dt>Preferred</dt><dd>{protocol(profile.preferredProtocol)}{profile.onlyProtocol ? ' only' : ''}</dd>
              <dt>Bypass</dt>
              <dd>{[
                profile.bypassIfHighestQuality ? 'highest allowed quality' : '',
                profile.bypassIfAboveScore ? `format score ≥ ${profile.bypassMinScore}` : ''
              ].filter(Boolean).join(', ') || 'None'}</dd>
            </dl>
            <div class="profile-actions">
              {#if editable}
                <button class="button secondary" type="button" disabled={busy || Boolean(delays.draft)} onclick={() => delays.startEdit(profile)}>
                  Edit<span class="visually-hidden"> {profile.name}</span>
                </button>
              {/if}
              {#if allowed('profile:delete')}
                {#if delays.confirming === profile.id}
                  <button class="button danger" type="button" disabled={busy} onclick={() => delays.remove(profile)}>
                    Confirm delete<span class="visually-hidden"> {profile.name}</span>
                  </button>
                  <button class="button secondary" type="button" disabled={busy} onclick={() => (delays.confirming = 0)}>Keep</button>
                {:else}
                  <button class="button secondary" type="button" disabled={busy} onclick={() => (delays.confirming = profile.id)}>
                    Delete<span class="visually-hidden"> {profile.name}</span>
                  </button>
                {/if}
              {/if}
            </div>
          </li>
        {/each}
      </ul>
    {:else}
      <p class="empty">No delay profiles. Accepted releases are grabbed at once.</p>
    {/if}
  </section>

  {#if delays.draft}
    {@const draft = delays.draft}
    <section id="delay-editor" class="panel" aria-labelledby="delay-editor-title">
      <header class="panel-head">
        <h2 id="delay-editor-title">{draft.id === undefined ? 'New delay profile' : 'Edit delay profile'}</h2>
      </header>
      <form class="panel-body" onsubmit={(event) => { event.preventDefault(); void delays.save(); }}>
        <label for="delay-name">Name</label>
        <input id="delay-name" bind:value={draft.name} required maxlength="128" />
        <label for="delay-protocol">Preferred protocol</label>
        <select id="delay-protocol" bind:value={draft.preferredProtocol}>
          <option value="usenet">Usenet</option>
          <option value="torrent">Torrent</option>
        </select>
        <label class="check"><input type="checkbox" bind:checked={draft.onlyProtocol} /> Only this protocol (reject releases of the other)</label>
        <div class="number-fields">
          <div>
            <label for="delay-usenet">Usenet delay (seconds)</label>
            <input id="delay-usenet" type="number" min="0" max="2592000" step="1" bind:value={draft.usenetDelaySeconds} required />
          </div>
          <div>
            <label for="delay-torrent">Torrent delay (seconds)</label>
            <input id="delay-torrent" type="number" min="0" max="2592000" step="1" bind:value={draft.torrentDelaySeconds} required />
          </div>
        </div>
        <label class="check">
          <input type="checkbox" bind:checked={draft.bypassIfHighestQuality} />
          Grab the highest allowed quality at once
        </label>
        <label class="check">
          <input type="checkbox" bind:checked={draft.bypassIfAboveScore} />
          Grab at once from a minimum format score
        </label>
        {#if draft.bypassIfAboveScore}
          <label for="delay-score">Minimum format score</label>
          <input id="delay-score" type="number" step="1" bind:value={draft.bypassMinScore} />
        {/if}
        {#if delays.draftError}<p class="inline-error" role="alert">{delays.draftError}</p>{/if}
        <div class="form-actions">
          <button class="button primary" disabled={busy}>{draft.id === undefined ? 'Create delay profile' : 'Save delay profile'}</button>
          <button class="button secondary" type="button" disabled={busy} onclick={() => delays.cancel()}>Cancel</button>
        </div>
      </form>
    </section>
  {/if}

  <section id="slot-delays" class="panel" aria-labelledby="slot-delays-title">
    <header class="panel-head"><h2 id="slot-delays-title">Slot delays</h2></header>
    <form class="panel-body" onsubmit={(event) => { event.preventDefault(); void delays.saveSlots(); }}>
      <p>Each movie slot can hold automatic grabs with one delay profile.</p>
      <div class="slot-fields">
        {#each movieSlots as slot (slot)}
          <div>
            <label for={`slot-delay-${slot}`}><span class="visually-hidden">Delay for </span>{slot}</label>
            <select id={`slot-delay-${slot}`} bind:value={delays.slotSelection[slot]} disabled={busy || !editable}>
              <option value={0}>No delay</option>
              {#each delays.profiles as profile (profile.id)}<option value={profile.id}>{profile.name}</option>{/each}
            </select>
          </div>
        {/each}
      </div>
      {#if editable}
        <div class="form-actions">
          <button class="button primary" disabled={busy || !delays.slotsDirty}>Save slot delays</button>
          <button class="button secondary" type="button" disabled={busy || !delays.slotsDirty} onclick={() => delays.resetSlots()}>
            Undo changes
          </button>
        </div>
      {/if}
    </form>
  </section>
{/if}
