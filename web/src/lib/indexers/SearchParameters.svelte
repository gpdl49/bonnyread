<script lang="ts">
  import type { Schema } from '$lib/api';

  let { reported, overrides = $bindable() }: {
    reported: Schema['IndexerCapabilities']['modes'] | undefined;
    overrides: Schema['IndexerSearchParameters'];
  } = $props();

  const modes = [
    { id: 'movie', label: 'Movie search', parameters: ['q', 'year', 'imdbid', 'tmdbid'] },
    { id: 'tv', label: 'TV search', parameters: ['q', 'season', 'ep', 'tvdbid'] },
    { id: 'search', label: 'Generic search', parameters: ['q'] }
  ] as const;
</script>

<details>
  <summary>Search parameters</summary>
  {#if !reported}
    <p class="subtle">Run Test connection to see the tracker’s reported parameters.</p>
  {/if}
  {#each modes as { id, label, parameters } (id)}
    {@const chosen = overrides[id] as string[] | undefined}
    <fieldset>
      <legend>{label}</legend>
      <p class="subtle" id="indexer-{id}-reported">
        Reported parameters: {reported?.[id]?.join(', ') || (reported ? 'None' : 'Unavailable')}
      </p>
      <label>
        <input type="checkbox" checked={chosen !== undefined} aria-describedby="indexer-{id}-reported"
          onchange={(event) => {
            overrides = { ...overrides, [id]: event.currentTarget.checked
              ? parameters.filter((parameter) => reported?.[id]?.includes(parameter))
              : undefined };
          }} />
        Override {label.toLowerCase()} parameters
      </label>
      {#if chosen}
        <div class="parameters">
          {#each parameters as parameter (parameter)}
            <label>
              <input type="checkbox" checked={chosen.includes(parameter)}
                onchange={(event) => {
                  overrides = { ...overrides, [id]: event.currentTarget.checked
                    ? [...chosen, parameter] : chosen.filter((value) => value !== parameter) };
                }} />
              {parameter}
            </label>
          {/each}
        </div>
      {/if}
    </fieldset>
  {/each}
  <button class="button secondary" type="button"
    disabled={!Object.values(overrides).some((value) => value !== undefined)}
    onclick={() => { overrides = {}; }}>Reset to reported parameters</button>
</details>

<style>
  fieldset { min-inline-size: 0; margin-block: 0.5rem; overflow-wrap: anywhere; }
  p { margin-block: 0 0.4rem; }
  label { display: inline-flex; align-items: center; gap: 0.4rem; }
  .parameters { display: flex; flex-wrap: wrap; gap: 0.5rem 1rem; margin-block-start: 0.5rem; }
</style>
