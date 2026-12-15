<script lang="ts">
  import type { ProfileDraft, Profiles } from './profiles.svelte';

  let { profiles, draft }: { profiles: Profiles; draft: ProfileDraft } = $props();
  const busy = $derived(Boolean(profiles.busy));
  const creating = $derived(draft.id === undefined);
  // Displayed best first; the draft keeps the API's worst-first order.
  const rows = $derived([...draft.items].reverse());
  const allowedItems = $derived(profiles.allowedItems(draft.items));
</script>

<section id="profile-editor" class="panel" aria-labelledby="profile-editor-title">
  <header class="panel-head">
    <h2 id="profile-editor-title">{creating ? 'New quality profile' : 'Edit quality profile'}</h2>
  </header>
  <form class="panel-body" onsubmit={(event) => { event.preventDefault(); void profiles.saveProfile(); }}>
    <label for="profile-name">Name</label>
    <input id="profile-name" bind:value={draft.name} required maxlength="128" />
    <label for="profile-description">Description <span class="subtle">(optional)</span></label>
    <input id="profile-description" bind:value={draft.description} maxlength="500" />

    <fieldset>
      <legend>Qualities, best first</legend>
      <p class="subtle">Releases of an allowed quality are accepted; higher qualities rank first.</p>
      <ol class="quality-items">
        {#each rows as item, index (item.name)}
          <li>
            <label class="check">
              <input type="checkbox" checked={item.allowed} disabled={busy}
                onchange={(event) => profiles.toggleItem(item.name, event.currentTarget.checked)} />
              <span><span class="visually-hidden">Allow </span>{item.name}</span>
              {#if item.qualities.length > 1}<span class="subtle">({item.qualities.join(', ')})</span>{/if}
            </label>
            <span class="move">
              <button class="button secondary" type="button" disabled={busy || index === 0}
                onclick={() => profiles.moveItem(item.name, 'better')}>
                Raise<span class="visually-hidden"> {item.name}</span>
              </button>
              <button class="button secondary" type="button" disabled={busy || index === rows.length - 1}
                onclick={() => profiles.moveItem(item.name, 'worse')}>
                Lower<span class="visually-hidden"> {item.name}</span>
              </button>
            </span>
          </li>
        {/each}
      </ol>
    </fieldset>

    <label for="profile-cutoff">Cutoff</label>
    <select id="profile-cutoff" bind:value={draft.cutoff} disabled={!allowedItems.length}>
      {#if !allowedItems.length}<option value="">Allow a quality first</option>{/if}
      {#each allowedItems as item (item.name)}<option value={item.name}>{item.name}</option>{/each}
    </select>

    <label class="check">
      <input type="checkbox" bind:checked={draft.upgradesAllowed} /> Upgrades allowed
    </label>
    <div class="number-fields">
      <div>
        <label for="profile-min-score">Minimum format score</label>
        <input id="profile-min-score" type="number" step="1" bind:value={draft.minFormatScore} required />
      </div>
      <div>
        <label for="profile-until-score">Upgrade until score</label>
        <input id="profile-until-score" type="number" step="1" bind:value={draft.upgradeUntilScore} required />
      </div>
      <div>
        <label for="profile-increment">Upgrade score increment</label>
        <input id="profile-increment" type="number" step="1" min="1" bind:value={draft.upgradeScoreIncrement} required />
      </div>
    </div>
    <label for="profile-language">Language</label>
    <input id="profile-language" bind:value={draft.language} placeholder="any" aria-describedby="profile-language-hint"
      maxlength="16" />
    <p id="profile-language-hint" class="subtle">Leave empty or enter <code>any</code>, <code>original</code> or an ISO 639 code such as <code>en</code>.</p>

    <fieldset>
      <legend>Custom format scores</legend>
      {#if profiles.formats.length}
        <div class="number-fields">
          {#each profiles.formats as format (format.id)}
            <div>
              <label for={`profile-score-${format.id}`}><span class="visually-hidden">Score for </span>{format.name}</label>
              <input id={`profile-score-${format.id}`} type="number" step="1" bind:value={draft.scores[format.id]} />
            </div>
          {/each}
        </div>
      {:else}
        <p class="subtle">No custom formats yet.</p>
      {/if}
    </fieldset>

    {#if profiles.profileError}
      <p class="inline-error" role="alert">{profiles.profileError}</p>
    {/if}
    <div class="form-actions">
      <button class="button primary" disabled={busy}>{creating ? 'Create quality profile' : 'Save quality profile'}</button>
      <button class="button secondary" type="button" disabled={busy} onclick={() => profiles.cancelProfile()}>Cancel</button>
    </div>
  </form>
</section>
