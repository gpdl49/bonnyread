<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { APIError, createAPI, describe, read, type Schema } from '$lib/api';

  type Kind = 'naming' | 'media' | 'sizes';
  type Preset = { kind: Kind; id: number; name: string; mediaKind: string };

  let { manage, unauthenticated, applied }: {
    manage: boolean;
    unauthenticated: () => void;
    // Settings changed, so panels that show them reload.
    applied: () => void;
  } = $props();

  const api = createAPI(base);
  const groups: { kind: Kind; title: string; effect: (mediaKind: string) => string }[] = [
    { kind: 'naming', title: 'Naming', effect: (mediaKind) =>
      `This copies the formats into a naming scheme and selects it for the ${mediaKind === 'tv' ? 'TV' : 'movie'} library.` },
    { kind: 'media', title: 'Media settings', effect: (mediaKind) =>
      `This replaces the propers and repacks policy of ${mediaKind === 'tv' ? 'TV' : 'movies'}.` },
    { kind: 'sizes', title: 'Quality sizes', effect: () =>
      'This replaces the listed quality sizes, which movies and TV share.' }
  ];

  let presets = $state<Preset[]>([]);
  let confirming = $state('');
  let loading = $state(true);
  let busy = $state(false);
  let error = $state('');
  let notice = $state('');
  let skipped = $state<Schema['PresetSkippedField'][]>([]);

  const key = (preset: Preset) => `${preset.kind}:${preset.id}`;
  const label = (preset: Preset) => `${preset.name} (${preset.mediaKind === 'tv' ? 'TV' : 'movie'})`;

  function showError(cause: unknown) {
    if (cause instanceof APIError && cause.status === 401) unauthenticated();
    else if (cause instanceof APIError && cause.status === 501) error = 'Presets are unavailable.';
    else error = describe(cause);
  }

  onMount(() => {
    void Promise.all([
      read(api.GET('/api/v1/naming-presets')),
      read(api.GET('/api/v1/media-settings-presets')),
      read(api.GET('/api/v1/quality-size-presets'))
    ])
      .then(([naming, media, sizes]) => {
        const rows = (kind: Kind, items: { id: number; name: string; mediaKind: string }[]) =>
          items.map(({ id, name, mediaKind }) => ({ kind, id, name, mediaKind }));
        presets = [...rows('naming', naming.items), ...rows('media', media.items), ...rows('sizes', sizes.items)];
      })
      .catch(showError)
      .finally(() => { loading = false; });
  });

  function send(preset: Preset) {
    const params = { path: { presetId: preset.id } };
    if (preset.kind === 'naming') return read(api.POST('/api/v1/naming-presets/{presetId}/apply', { params }));
    if (preset.kind === 'media') return read(api.POST('/api/v1/media-settings-presets/{presetId}/apply', { params }));
    return read(api.POST('/api/v1/quality-size-presets/{presetId}/apply', { params }));
  }

  async function apply(preset: Preset) {
    if (busy) return;
    busy = true;
    error = notice = '';
    skipped = [];
    try {
      const result = await send(preset);
      skipped = result.skipped;
      notice = `Applied ${label(preset)} to settings.`;
      confirming = '';
      applied();
    } catch (cause) {
      showError(cause);
    } finally {
      busy = false;
    }
  }
</script>

<section class="panel" aria-labelledby="presets-title">
  <header class="panel-head"><h2 id="presets-title">Database presets</h2></header>
  <p class="subtle">Applying a preset copies it into your settings once. Later database updates do not change them.</p>
  {#if error}<p class="banner error" role="alert">{error}</p>{/if}
  {#if notice}<p class="banner" role="status">{notice}</p>{/if}
  {#if skipped.length}
    <ul class="subtle" aria-label="Not copied">
      {#each skipped as item (item.field)}<li><code>{item.field}</code>: {item.reason}</li>{/each}
    </ul>
  {/if}
  {#if loading}
    <p class="empty" role="status">Loading presets…</p>
  {:else if !presets.length}
    <p class="empty">No presets. Linked profile databases provide them.</p>
  {:else}
    {#each groups as group (group.kind)}
      {@const items = presets.filter((preset) => preset.kind === group.kind)}
      {#if items.length}
        <h3>{group.title}</h3>
        <ul class="presets">
          {#each items as preset (key(preset))}
            <li>
              <span>{label(preset)}</span>
              {#if manage}
                {#if confirming === key(preset)}
                  <div class="pcd-confirm" role="group" aria-label={`Confirm applying ${group.title.toLowerCase()} ${label(preset)}`}>
                    <p class="confirm-text">{group.effect(preset.mediaKind)}</p>
                    <button class="button primary" disabled={busy} onclick={() => apply(preset)}>Apply</button>
                    <button class="button secondary" disabled={busy} onclick={() => { confirming = ''; }}>Cancel</button>
                  </div>
                {:else}
                  <button class="button secondary" disabled={busy} onclick={() => { confirming = key(preset); }}>
                    Apply to settings<span class="visually-hidden">: {group.title.toLowerCase()} {label(preset)}</span>
                  </button>
                {/if}
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    {/each}
  {/if}
</section>

<style>
  h3 { margin: 12px 0 4px; font-size: .9rem; }
  .presets { list-style: none; margin: 0; padding: 0; }
  .presets li { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px; padding: 6px 0; border-top: 1px solid var(--line); }
  .presets .pcd-confirm { flex-basis: 100%; }
  .subtle { margin: 0; }
</style>
