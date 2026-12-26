<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';
  import { attributions, logoAssets } from './attribution';

  /**
   * "About data sources" (MET-094, RDM-026). The credits are shown to every
   * user; administrators with system:read also see each source's key origin
   * and health (MET-096).
   */
  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  let sources = $state<Schema['MetadataSourceInfo'][]>();
  let error = $state('');
  const healthLabels: Record<Schema['MetadataSourceInfo']['health'], string> = {
    ok: 'Working', degraded: 'Credential rejected', disabled: 'No credential'
  };
  const originLabels: Record<Schema['MetadataCredentialOrigin'], string> = {
    user: 'Administrator key', project: 'Project key', none: 'None'
  };

  onMount(() => {
    if (!can(principal, 'system:read')) return;
    read(api.GET('/api/v1/metadata/sources'))
      .then((body) => { sources = body.sources; })
      .catch((cause) => { error = describe(cause); });
  });
</script>

<section id="about-sources" class="panel" aria-labelledby="about-sources-title">
  <div class="panel-head">
    <h2 id="about-sources-title">Data sources</h2>
  </div>
  <p>Bonnyread gets movie and TV metadata and images from these services.</p>
  <ul class="credits">
    <li>
      <a href={attributions.tmdb.url} rel="noopener noreferrer" target="_blank">
        <img src={attributions.tmdb.logo} alt="TMDB" width="160" height="21" />
      </a>
      <p>{attributions.tmdb.notice}</p>
    </li>
    <li>
      <a href={attributions.tvdb.url} rel="noopener noreferrer" target="_blank">{attributions.tvdb.name}</a>
      <p>{attributions.tvdb.notice}</p>
    </li>
  </ul>
  {#if error}
    <p class="error" role="alert">{error}</p>
  {:else if sources}
    <h3>Source status</h3>
    <table>
      <thead><tr><th scope="col">Source</th><th scope="col">Key</th><th scope="col">Health</th></tr></thead>
      <tbody>
        {#each sources as source (source.source)}
          <tr>
            <td>
              {#if source.attribution.logoAsset && logoAssets[source.attribution.logoAsset]}
                <img src={logoAssets[source.attribution.logoAsset]} alt="" width="80" height="11" />
              {/if}
              <a href={source.attribution.url} rel="noopener noreferrer" target="_blank">{source.attribution.name}</a>
            </td>
            <td>{originLabels[source.keyOrigin]}</td>
            <td>{healthLabels[source.health]}</td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
</section>

<style>
  .credits {
    list-style: none;
    padding: 0;
    display: grid;
    gap: 1rem;
  }
  .credits p {
    margin: 0.25rem 0 0;
  }
</style>
