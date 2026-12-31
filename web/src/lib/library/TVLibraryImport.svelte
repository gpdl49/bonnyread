<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();

  const api = createAPI(base);
  let proposals = $state<Schema['TVLibraryImportProposal'][]>([]);
  let loaded = $state(false);
  let busy = $state('');
  let error = $state('');
  let notice = $state('');
  let queries = $state<Record<string, string>>({});
  let candidates = $state<Record<string, Schema['TVMetadataCandidate'][]>>({});
  let results = $state<Record<string, Schema['TVLibraryImportResult']>>({});

  const canAdopt = $derived(can(principal, 'library:create'));
  const key = (proposal: Schema['TVLibraryImportProposal']) => `${proposal.rootId}/${proposal.folder}`;
  const matchLabels: Record<Schema['TVLibraryImportProposal']['match'], string> = {
    external_id: 'Series id found',
    title_only: 'Title only — confirm the series',
    ambiguous: 'Conflicting ids — choose the series',
    unmatched: 'No match — search for the series'
  };

  async function refresh() {
    const body = await read(api.GET('/api/v1/tv/library-import/proposals'));
    proposals = body.proposals;
    for (const proposal of proposals) queries[key(proposal)] ??= proposal.title;
    loaded = true;
  }

  onMount(() => {
    void refresh().catch((cause: unknown) => { error = describe(cause); });
  });

  async function search(proposal: Schema['TVLibraryImportProposal']) {
    const id = key(proposal);
    busy = id;
    error = '';
    try {
      const body = await read(api.GET('/api/v1/metadata/tv/search', { params: { query: { q: queries[id] ?? proposal.title } } }));
      candidates[id] = body.results;
    } catch (cause) {
      error = describe(cause);
    } finally {
      busy = '';
    }
  }

  async function adopt(proposal: Schema['TVLibraryImportProposal'], metadataId: string) {
    const id = key(proposal);
    busy = id;
    error = '';
    notice = '';
    try {
      const result = await read(api.POST('/api/v1/tv/library-import', {
        body: { rootId: proposal.rootId, folder: proposal.folder, metadataId }
      }));
      results[id] = result;
      notice = `Adopted ${result.adopted.length} file(s) in ${proposal.folder}; ${result.unmatched.length} left unmapped.`;
    } catch (cause) {
      error = describe(cause);
    } finally {
      busy = '';
    }
  }
</script>

<section id="tv-library-import" class="panel" aria-labelledby="tv-library-import-title">
  <header class="panel-head">
    <h2 id="tv-library-import-title">TV library import</h2>
  </header>
  <p class="detail">Folders a TV root scan found outside every series. Adopting a folder keeps every file where it is; renaming to the naming scheme is a separate rename plan.</p>
  {#if error}<p class="error" role="alert">{error}</p>{/if}
  {#if notice}<p class="notice" role="status">{notice}</p>{/if}
  {#if proposals.length}
    <ul class="records" aria-label="TV library import proposals">
      {#each proposals as proposal (key(proposal))}
        {@const id = key(proposal)}
        <li class="record">
          <div class="record-top">
            <strong class="file-path">{proposal.folder}</strong>
            <span class="pill">{matchLabels[proposal.match]}</span>
          </div>
          <p class="detail">{proposal.title}{proposal.year ? ` (${proposal.year})` : ''} · {proposal.videoFiles} video file(s){proposal.issues?.length ? ` · ${proposal.issues.join(', ')}` : ''}</p>
          {#if results[id]}
            <p class="detail">Adopted: {results[id].adopted.map((file) => file.episodes || file.path).join(', ') || 'none'}</p>
            {#if results[id].unmatched.length}<p class="detail">Left unmapped: {results[id].unmatched.map((file) => file.path).join(', ')}</p>{/if}
          {:else if canAdopt}
            <div class="actions">
              {#if proposal.match === 'external_id' && proposal.metadataId}
                {@const action = busy === id ? 'Adopting…' : `Adopt as ${proposal.metadataId}`}
                <button class="button" type="button" disabled={busy !== ''} aria-label={`${action}: ${proposal.folder}`}
                  onclick={() => adopt(proposal, proposal.metadataId ?? '')}>
                  {action}
                </button>
              {/if}
              <form class="lookup" onsubmit={(event) => { event.preventDefault(); void search(proposal); }}>
                <input aria-label={`Series title for ${proposal.folder}`} bind:value={queries[id]} />
                <button class="button secondary" type="submit" disabled={busy !== ''}>Search</button>
              </form>
            </div>
            {#if candidates[id]?.length}
              <ul class="records" aria-label={`Series matches for ${proposal.folder}`}>
                {#each candidates[id] as candidate (candidate.metadataId)}
                  <li class="record">
                    <span>{candidate.title}{candidate.year ? ` (${candidate.year})` : ''}</span>
                    <button class="button secondary" type="button" disabled={busy !== ''}
                      aria-label={`Adopt ${proposal.folder} as ${candidate.title}`} onclick={() => adopt(proposal, candidate.metadataId)}>Adopt</button>
                  </li>
                {/each}
              </ul>
            {/if}
          {/if}
        </li>
      {/each}
    </ul>
  {:else if loaded}
    <p class="empty">No unmapped TV folders. Rescan the TV root to look for existing series.</p>
  {/if}
</section>
