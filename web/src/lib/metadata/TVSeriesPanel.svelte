<script lang="ts">
  import { base } from '$app/paths';
  import { onMount, tick } from 'svelte';
  import { APIError, createAPI, describe, read, request, type Schema } from '$lib/api';
  import { canAccessTV, canAccessTVAcquisition } from '$lib/security/permissions';
  import TVDownloads from './TVDownloads.svelte';
  import TVEpisodeSearch from './TVEpisodeSearch.svelte';
  import TVPackReservations from './TVPackReservations.svelte';
  import TVSeasonSearch from './TVSeasonSearch.svelte';
  import { episodeLabel, supportsTVCommand } from './tv-acquisition';
  import { seasonSearchBlock, tvSeasonSearchPath } from './tv-season-search';
  import TVRequestForm from '$lib/requests/TVRequestForm.svelte';
  import TitleIssueReport from '$lib/issues/TitleIssueReport.svelte';
  import { RequestBook } from '$lib/requests/requests.svelte';
  import { discoverRequestSupport, mayRequest, requestAccess } from '$lib/requests/requests';
  import Provenance from './Provenance.svelte';

  let { principal, unauthenticated, loadPrincipal }: {
    principal: Schema['Principal'] | undefined;
    unauthenticated: () => void;
    loadPrincipal: () => Promise<unknown>;
  } = $props();

  type Candidate = Schema['TVMetadataCandidate'];
  type Series = Schema['TVSeries'];
  type Episode = Schema['TVEpisode'];
  const api = createAPI(base);
  const requests = new AbortController();
  let accessChecked = $state(false);
  let loaded = $state(false);
  let series = $state<Series[]>([]);
  let nextCursor = $state<string | null>(null);
  let title = $state('');
  let tvdbId = $state('');
  let matches = $state<Candidate[]>();
  let selection = $state<{ metadataId: string; message: string; candidates: Candidate[] }>();
  let resolvedIds = $state<Record<string, string>>({});
  let busy = $state<'' | 'list' | 'search' | 'add' | 'details' | 'refresh' | 'monitor' | 'wanted' | 'series-type' | 'search-again'>('');
  let catalogError = $state('');
  let actionError = $state('');
  let notice = $state('');
  let opened = $state<Pick<Series, 'id' | 'title'>>();
  let detailHeading = $state<HTMLHeadingElement>();
  let details = $state<Schema['TVSeriesDetails']>();
  let detailError = $state('');
  let detailNotice = $state('');
  let wanted = $state<Schema['TVWantedEpisode'][]>([]);
  let wantedCursor = $state<string | null>(null);
  let wantedLoaded = $state(false);
  let wantedError = $state('');
  let selectedEpisode = $state<{ id: string; label: string }>();
  let selectedSeason = $state<{ id: string; label: string }>();
  // Season search stays hidden unless the server advertises it.
  let seasonSearchSupported = $state(false);
  type SeriesTypeChoice = Schema['SetTVSeriesType']['seriesType'];
  let seriesTypeChoice = $state<SeriesTypeChoice>('standard');
  const daily = $derived(details?.seriesType.selected === 'daily');
  let queuedDownload = $state('');
  // Requests stay hidden unless the server advertises them (see $lib/requests).
  const requestBook = new RequestBook(base, () => principal?.user.id, () => unauthenticated());
  const showRequests = $derived(requestBook.access.create || requestBook.access.list);

  const canRead = $derived(canAccessTV(principal, 'library:read'));
  const canAdd = $derived(canAccessTV(principal, 'library:create'));
  const canUpdate = $derived(canAccessTV(principal, 'library:update'));
  const canSearch = $derived(canAccessTVAcquisition(principal, 'library:execute:search'));
  const canGrab = $derived(canAccessTVAcquisition(principal, 'library:execute:grab'));
  const canRetryImport = $derived(canAccessTVAcquisition(principal, 'library:execute:import'));
  const canReadDownloads = $derived(canAccessTVAcquisition(principal, 'activity:read'));

  $effect(() => {
    if (!canRead || !canSearch) {
      selectedEpisode = undefined;
      selectedSeason = undefined;
    }
    if (!canRead || !canReadDownloads) queuedDownload = '';
  });

  function coverage(episode: Episode) {
    if (!('coverage' in episode)) return '';
    if (episode.coverage === 'none') return 'No coverage';
    if (episode.coverage === 'partial') return 'Partial coverage';
    if (episode.coverage === 'complete') return 'Complete coverage';
    return '';
  }

  const seriesTypeLabels: Record<Schema['TVSeriesTypeState']['selected'], string> = {
    standard: 'Standard', daily: 'Daily', anime: 'Anime'
  };
  const suggestionOrigins: Record<NonNullable<Schema['TVSeriesTypeState']['suggestionOrigin']>, string> = {
    daily_heuristic: 'TheTVDB seasons are numbered by year and one has more than 100 episodes',
    daily_list: 'The scene-mapping dataset lists this series as daily'
  };

  function searchable(season: number, episode: Episode) {
    return season > 0 && episode.number > 0 && (!daily || Boolean(episode.airDate));
  }

  function selectSeason(series: Series, season: Schema['TVSeason']) {
    selectedEpisode = undefined;
    selectedSeason = { id: season.id, label: `${series.title} · ${season.title}` };
  }

  function selectEpisode(series: Series, season: number, episode: Episode) {
    selectedSeason = undefined;
    selectedEpisode = {
      id: episode.id,
      label: `${series.title} · ${episodeLabel(daily, season, episode)} · ${episode.title}`
    };
  }

  function showDetails(next: Schema['TVSeriesDetails']) {
    details = next;
    const selected = next.seriesType.selected;
    seriesTypeChoice = selected === 'daily' ? 'daily' : 'standard';
  }

  function failure(cause: unknown) {
    if (requests.signal.aborted) return '';
    if (cause instanceof APIError && cause.status === 401) {
      unauthenticated();
      return '';
    }
    return describe(cause);
  }

  onMount(() => {
    void loadPrincipal().then(async () => {
      if (requests.signal.aborted) return;
      accessChecked = true;
      if (canRead) {
        await list();
        await loadWanted();
        await loadRequests();
      }
    }, (cause: unknown) => { catalogError = failure(cause); });
    return () => {
      requests.abort();
      requestBook.dispose();
    };
  });

  async function loadRequests() {
    if (!mayRequest(principal)) return;
    const support = await discoverRequestSupport(base, requests.signal);
    if (requests.signal.aborted) return;
    if (support.state === 'unauthenticated') return unauthenticated();
    requestBook.access = requestAccess(support, principal);
    await requestBook.refreshAll();
  }

  async function list(cursor?: string) {
    if (busy || !canRead) return;
    busy = 'list';
    catalogError = '';
    try {
      const page = await read(api.GET('/api/v1/tv/series', {
        params: { query: { cursor } }, signal: requests.signal
      }));
      if (cursor) {
        const known = new Set(series.map((item) => item.id));
        series = [...series, ...page.items.filter((item) => !known.has(item.id))];
      } else {
        series = page.items;
      }
      nextCursor = page.nextCursor;
      loaded = true;
    } catch (cause) {
      catalogError = failure(cause);
    } finally {
      busy = '';
    }
  }

  async function search(event: SubmitEvent) {
    event.preventDefault();
    const q = title.trim();
    if (!q || busy || !canRead) return;
    busy = 'search';
    actionError = '';
    notice = '';
    selection = undefined;
    matches = undefined;
    try {
      matches = (await read(api.GET('/api/v1/metadata/tv/search', {
        params: { query: { q } }, signal: requests.signal
      }))).results;
    } catch (cause) {
      actionError = failure(cause);
    } finally {
      busy = '';
    }
  }

  async function add(metadataId: string) {
    if (busy || !canAdd) return;
    busy = 'add';
    actionError = '';
    notice = '';
    if (metadataId.startsWith('tmdb:')) selection = undefined;
    try {
      const item = await read(api.POST('/api/v1/tv/series', { body: { metadataId }, signal: requests.signal }));
      const existing = series.some(({ id }) => id === item.id);
      series = existing ? series.map((prior) => prior.id === item.id ? item : prior) : [item, ...series];
      resolvedIds[metadataId] = item.metadataId;
      if (selection) resolvedIds[selection.metadataId] = item.metadataId;
      selection = undefined;
      tvdbId = '';
      notice = existing ? `${item.title} is already in the TV library.` : `Added ${item.title} to the TV library.`;
    } catch (cause) {
      if (!requests.signal.aborted && cause instanceof APIError && cause.problem?.code === 'metadata_selection_required') {
        selection = { metadataId, message: cause.message, candidates: cause.problem.candidates ?? [] };
      } else {
        actionError = failure(cause);
      }
    } finally {
      busy = '';
    }
  }

  function inCatalog(metadataId: string) {
    return series.some((item) => item.metadataId === (resolvedIds[metadataId] ?? metadataId));
  }

  async function openSeries(item: Pick<Series, 'id' | 'title'>) {
    if (busy || !canRead) return;
    busy = 'details';
    opened = item;
    selectedEpisode = undefined;
    selectedSeason = undefined;
    queuedDownload = '';
    details = undefined;
    detailError = '';
    detailNotice = '';
    await tick();
    detailHeading?.focus();
    try {
      showDetails(await read(api.GET('/api/v1/tv/series/{seriesId}', {
        params: { path: { seriesId: item.id } }, signal: requests.signal
      })));
      if (canSearch && !seasonSearchSupported) {
        void supportsTVCommand(base, tvSeasonSearchPath, 'createTVSeasonSearch', requests.signal, unauthenticated)
          .then((supported) => { seasonSearchSupported = supported; });
      }
    } catch (cause) {
      detailError = failure(cause);
    } finally {
      busy = '';
    }
  }

  async function refreshSeries() {
    if (!opened || busy || !canUpdate) return;
    busy = 'refresh';
    detailError = '';
    detailNotice = '';
    try {
      showDetails(await read(api.POST('/api/v1/tv/series/{seriesId}/refresh', {
        params: { path: { seriesId: opened.id } }, signal: requests.signal
      })));
      const item = details!.series;
      opened = item;
      selectedEpisode = undefined;
      selectedSeason = undefined;
      series = series.map((prior) => prior.id === item.id ? item : prior);
      detailNotice = 'Series metadata refreshed.';
    } catch (cause) {
      detailError = failure(cause);
      return;
    } finally {
      busy = '';
    }
    await loadWanted();
  }

  async function saveSeriesType(event: SubmitEvent) {
    event.preventDefault();
    if (!details || busy || !canUpdate || seriesTypeChoice === details.seriesType.selected) return;
    busy = 'series-type';
    detailError = '';
    detailNotice = '';
    try {
      showDetails(await read(api.PUT('/api/v1/tv/series/{seriesId}/series-type', {
        params: { path: { seriesId: details.series.id } },
        body: { seriesType: seriesTypeChoice }, signal: requests.signal
      })));
      selectedEpisode = undefined;
      selectedSeason = undefined;
      detailNotice = `${seriesTypeLabels[details!.seriesType.selected]} numbering selected. Files already in the library keep their names.`;
    } catch (cause) {
      detailError = failure(cause);
      return;
    } finally {
      busy = '';
    }
    await loadWanted();
  }

  async function clearSearchHold(episode: Episode) {
    if (!details || busy || !canSearch || !episode.itemSlotId) return;
    const seriesId = details.series.id;
    busy = 'search-again';
    detailError = '';
    detailNotice = '';
    try {
      await request(api.POST('/api/v1/library/item-slots/{itemSlotId}/search-again', {
        params: { path: { itemSlotId: episode.itemSlotId } }, signal: requests.signal
      }));
      const updated = await read(api.GET('/api/v1/tv/series/{seriesId}', {
        params: { path: { seriesId } }, signal: requests.signal
      }));
      if (details?.series.id === seriesId) showDetails(updated);
      detailNotice = `Automatic search resumed for ${episode.title}.`;
    } catch (cause) {
      detailError = failure(cause);
      return;
    } finally {
      busy = '';
    }
    await loadWanted();
  }

  async function setMonitoring(episode: Episode) {
    if (!details || busy || !canUpdate || (!details.monitoringConfigured && !episode.monitored)) return;
    busy = 'monitor';
    detailError = '';
    detailNotice = '';
    try {
      const updated = await read(api.PUT('/api/v1/tv/series/{seriesId}/episodes/{episodeId}/monitoring', {
        params: { path: { seriesId: details.series.id, episodeId: episode.id } },
        body: { monitored: !episode.monitored }, signal: requests.signal
      }));
      details.seasons = details.seasons.map((season) => ({
        ...season,
        episodes: season.episodes.map((prior) => prior.id === updated.id ? updated : prior)
      }));
      if (selectedEpisode?.id === updated.id && !updated.wanted) selectedEpisode = undefined;
      detailNotice = updated.monitored ? `Monitoring ${updated.title}.` : `Stopped monitoring ${updated.title}.`;
    } catch (cause) {
      detailError = failure(cause);
      return;
    } finally {
      busy = '';
    }
    await loadWanted();
  }

  async function loadWanted(cursor?: string) {
    if (busy || !canRead || requests.signal.aborted) return;
    busy = 'wanted';
    wantedError = '';
    try {
      const page = await read(api.GET('/api/v1/tv/wanted', {
        params: { query: { cursor } }, signal: requests.signal
      }));
      if (cursor) {
        const known = new Set(wanted.map(({ episode }) => episode.id));
        wanted = [...wanted, ...page.items.filter(({ episode }) => !known.has(episode.id))];
      } else {
        wanted = page.items;
      }
      wantedCursor = page.nextCursor;
      wantedLoaded = true;
    } catch (cause) {
      wantedError = failure(cause);
    } finally {
      busy = '';
    }
  }
</script>

{#snippet candidates(results: Candidate[], label: string)}
  <ul class="records" aria-label={label}>
    {#each results as match (match.metadataId)}
      <li class="record release">
        <div>
          <strong>{match.title}</strong>
          {#if match.year}<p class="detail">{match.year}</p>{/if}
          {#if match.metadataId.startsWith('tvdb:')}<code>{match.metadataId}</code>{/if}
        </div>
        {#if inCatalog(match.metadataId)}
          <span class="pill" data-tone="good">In library</span>
        {:else if canAdd}
          <button type="button" class="button secondary" disabled={busy !== ''}
            aria-label={`Add ${match.title}${match.year ? ` (${match.year})` : ''}`}
            onclick={() => add(match.metadataId)}>Add series</button>
        {/if}
      </li>
    {/each}
  </ul>
{/snippet}

{#if !accessChecked || !canRead}
  {#if catalogError}<p class="banner error" role="alert">{catalogError}</p>
  {:else if accessChecked}<p class="banner error" role="alert">You do not have access to the TV library.</p>
  {:else}<p class="banner" role="status">Loading TV library…</p>{/if}
{:else}
  <div class="dashboard-grid">
    <section class="panel" aria-labelledby="tv-add-title">
      <header class="panel-head"><h2 id="tv-add-title">{canAdd ? 'Add TV series' : 'Find TV series'}</h2></header>
      <form class="lookup" onsubmit={search}>
        <label for="tv-title-query">Series title</label>
        <div class="field-row">
          <input id="tv-title-query" type="search" maxlength="200" required bind:value={title} />
          <button class="button primary" disabled={busy !== '' || !title.trim()}>Search TMDb</button>
        </div>
      </form>
      {#if busy === 'search'}<p class="empty" role="status">Searching TMDb…</p>{/if}
      {#if busy === 'add'}<p class="empty" role="status">Adding series…</p>{/if}
      {#if actionError}<p class="empty" role="alert">{actionError}</p>{/if}
      {#if notice}<p class="empty" role="status">{notice}</p>{/if}
      {#if selection}
        <p class="empty" role="alert">{selection.message}</p>
        {#if selection.candidates.length}{@render candidates(selection.candidates, 'TVDB matches')}{/if}
      {/if}
      {#if matches?.length}
        {@render candidates(matches, 'TMDb matches')}
      {:else if matches}
        <p class="empty" role="status">No TV series found.</p>
      {/if}
      {#if canAdd}
        <form class="lookup manual" onsubmit={(event) => {
          event.preventDefault();
          void add(`tvdb:${tvdbId}`);
        }}>
          <label for="tvdb-series-id">TVDB ID</label>
          <div class="field-row">
            <input id="tvdb-series-id" inputmode="numeric" pattern="[1-9][0-9]*" maxlength="19" required bind:value={tvdbId} />
            <button class="button secondary" disabled={busy !== '' || !/^[1-9][0-9]*$/.test(tvdbId)}>Add by TVDB ID</button>
          </div>
        </form>
      {/if}
    </section>

    <section class="panel" aria-labelledby="tv-series-title">
      <header class="panel-head">
        <h2 id="tv-series-title">TV series</h2>
        <button type="button" class="button secondary" disabled={busy !== ''} onclick={() => list()}>Reload TV series</button>
      </header>
      {#if catalogError}<p class="empty" role="alert">{catalogError}</p>{/if}
      {#if series.length}
        <ul class="records" aria-label="Catalogued TV series">
          {#each series as item (item.id)}
            <li class="record release">
              <div>
                <strong>{item.title}</strong>
                <p class="detail">{#if item.year}{item.year} · {/if}<code>{item.metadataId}</code></p>
              </div>
              <button type="button" class="button secondary" disabled={busy !== ''}
                aria-label={`Open ${item.title}`} onclick={() => openSeries(item)}>Open</button>
            </li>
          {/each}
        </ul>
        {#if nextCursor}
          <div class="empty">
            <button type="button" class="button secondary" disabled={busy !== ''}
              onclick={() => nextCursor && list(nextCursor)}>Load more TV series</button>
          </div>
        {/if}
      {:else if loaded}
        <p class="empty">No TV series have been added.</p>
      {:else if !catalogError}
        <p class="empty" role="status">Loading TV series…</p>
      {/if}
    </section>
  </div>

  {#if opened}
    <section class="panel lower-panel" aria-labelledby="tv-detail-title">
      <header class="panel-head">
        <h2 id="tv-detail-title" tabindex="-1" bind:this={detailHeading}>{opened.title}</h2>
        {#if canUpdate && details}
          <button type="button" class="button secondary" disabled={busy !== ''}
            onclick={refreshSeries}>Refresh metadata</button>
        {/if}
      </header>
      {#if busy === 'details'}<p class="empty" role="status">Loading seasons and episodes…</p>{/if}
      {#if busy === 'refresh'}<p class="empty" role="status">Refreshing series metadata…</p>{/if}
      {#if busy === 'monitor'}<p class="empty" role="status">Updating episode monitoring…</p>{/if}
      {#if busy === 'series-type'}<p class="empty" role="status">Saving series type…</p>{/if}
      {#if detailError}<p class="empty" role="alert">{detailError}</p>{/if}
      {#if detailNotice}<p class="empty" role="status">{detailNotice}</p>{/if}
      {#if details}
        {@const seriesType = details.seriesType}
        <section class="series-type" aria-labelledby="tv-series-type-title">
          <h3 id="tv-series-type-title">Series type</h3>
          <p class="detail">
            In use: <strong>{seriesTypeLabels[seriesType.selected]}</strong>.
            {#if seriesType.selected === 'daily'}Episodes are searched, matched and named by their local air date.
            {:else if seriesType.selected === 'standard'}Episodes are searched, matched and named by season and episode number.{/if}
          </p>
          <p class="detail">
            Suggested: <strong>{seriesTypeLabels[seriesType.suggested]}</strong>{seriesType.suggestionOrigin
              ? ` (${suggestionOrigins[seriesType.suggestionOrigin]})` : ''}.
            {#if seriesType.suggested !== seriesType.selected}A suggestion is only applied when you choose it.{/if}
          </p>
          {#if canUpdate}
            <form class="lookup" aria-label="Choose series type" onsubmit={saveSeriesType}>
              <fieldset>
                <legend>Numbering</legend>
                <label><input type="radio" name="tv-series-type" value="standard" bind:group={seriesTypeChoice} /> Standard</label>
                <label><input type="radio" name="tv-series-type" value="daily" bind:group={seriesTypeChoice} /> Daily</label>
              </fieldset>
              <div class="field-row">
                <button class="button secondary" disabled={busy !== '' || seriesTypeChoice === seriesType.selected}>Save series type</button>
              </div>
            </form>
          {/if}
        </section>
        {#if canUpdate && !details.monitoringConfigured}
          <p class="empty">Set <code>BONNYREAD_TV_LIBRARY_DIR</code> to a dedicated writable folder to monitor episodes.</p>
        {/if}
        {#each details.seasons as season (season.id)}
          {@const block = seasonSearchBlock(details, season, Date.now())}
          <section aria-labelledby={`tv-season-${season.id}`}>
            <div class="season-head">
              <h3 class="season-title" id={`tv-season-${season.id}`}>{season.title}</h3>
              {#if canSearch && seasonSearchSupported && !block}
                <button type="button" class="button secondary" disabled={busy !== '' || selectedSeason?.id === season.id}
                  aria-label={`Search ${season.title} for season recommendations`}
                  onclick={() => details && selectSeason(details.series, season)}>Search season</button>
              {/if}
            </div>
            {#if canSearch && seasonSearchSupported && block && season.number > 0 && details.monitoringConfigured}
              <p class="detail season-note">{block}</p>
            {/if}
            {#if season.episodes.length}
              <ul class="records">
                {#each season.episodes as episode (episode.id)}
                  <li class="record release">
                    <div>
                      <div class="record-top">
                        <strong>{episode.title}</strong>
                        {#if episode.searchHold}<span class="pill" data-tone="warn">Automatic search paused</span>
                        {:else if episode.wanted}<span class="pill" data-tone="warn">Wanted</span>
                        {:else if episode.monitored}<span class="pill" data-tone="good">Monitored</span>{/if}
                      </div>
                      <p class="detail">
                        Episode {episode.number}
                        {#if episode.airDate} · <time datetime={episode.airDate}>{episode.airDate}</time>{/if}
                        {#if daily && !episode.airDate} · No air date{/if}
                      </p>
                      {#if coverage(episode)}<p class="detail">{coverage(episode)}</p>{/if}
                    </div>
                    <div class="episode-actions">
                      {#if canSearch && episode.searchHold && episode.itemSlotId}
                        <button type="button" class="button secondary" disabled={busy !== ''}
                          onclick={() => clearSearchHold(episode)}>Resume automatic search</button>
                      {/if}
                      {#if canSearch && details.monitoringConfigured && episode.wanted && searchable(season.number, episode)}
                        <button type="button" class="button secondary" disabled={busy !== '' || selectedEpisode?.id === episode.id}
                          aria-label={`Search releases for ${episodeLabel(daily, season.number, episode)} ${episode.title}`}
                          onclick={() => details && selectEpisode(details.series, season.number, episode)}>Search releases</button>
                      {/if}
                      {#if canUpdate && (details.monitoringConfigured || episode.monitored)}
                        <button type="button" class="button secondary" disabled={busy !== ''}
                          aria-label={`${episode.monitored ? 'Unmonitor' : 'Monitor'} ${episode.title}`}
                          onclick={() => setMonitoring(episode)}>{episode.monitored ? 'Unmonitor' : 'Monitor'}</button>
                      {/if}
                    </div>
                  </li>
                {/each}
              </ul>
            {:else}<p class="empty">No episodes in this season.</p>{/if}
          </section>
        {:else}
          <p class="empty">No seasons in this series.</p>
        {/each}
        {#if canSearch && selectedSeason}
          {@const season = details.seasons.find(({ id }) => id === selectedSeason?.id)}
          {#if season}
            {#key selectedSeason.id}
              <TVSeasonSearch seriesId={details.series.id} {season} label={selectedSeason.label} {unauthenticated} />
            {/key}
          {/if}
        {/if}
        {#if canSearch && selectedEpisode}
          {#key selectedEpisode.id}
            <TVEpisodeSearch seriesId={details.series.id} episodeId={selectedEpisode.id} label={selectedEpisode.label}
              {canGrab} {unauthenticated} onQueued={(id) => { queuedDownload = id; }} />
          {/key}
        {/if}
        <Provenance sources={[{ label: 'Series and episode data', source: 'tvdb' }]} />
      {/if}
    </section>
    {#if details && showRequests}
      {#key details.series.id}
        <TVRequestForm book={requestBook} {details} />
      {/key}
    {/if}
    {#if details?.series.titleId}
      {#key details.series.id}
        <TitleIssueReport {principal} {unauthenticated} titleId={details.series.titleId} titleName={details.series.title}
          seasons={details.seasons.map((season) => ({ id: season.id, label: season.title,
            episodes: season.episodes.map((episode) => ({ id: episode.id,
              label: `${episodeLabel(daily, season.number, episode)} · ${episode.title}` })) }))} />
      {/key}
    {/if}
    {#if details && canReadDownloads}
      {#key details.series.id}
        <TVDownloads {details} queuedId={queuedDownload} {canRetryImport} {unauthenticated} />
      {/key}
    {/if}
  {/if}

  <section class="panel lower-panel" aria-labelledby="tv-wanted-title">
    <header class="panel-head">
      <h2 id="tv-wanted-title">Wanted episodes</h2>
      <button type="button" class="button secondary" disabled={busy !== ''}
        onclick={() => loadWanted()}>Reload wanted episodes</button>
    </header>
    {#if wantedError}<p class="empty" role="alert">{wantedError}</p>{/if}
    {#if wanted.length}
      <ul class="records" aria-label="Wanted episodes list">
        {#each wanted as { seriesId, seriesTitle, seasonNumber, episode } (episode.id)}
          <li class="record release">
            <div>
              <strong>{episode.title}</strong>
              <p class="detail">{seriesTitle} · S{seasonNumber} E{episode.number}{#if episode.airDate}
                · <time datetime={episode.airDate}>{episode.airDate}</time>{/if}</p>
            </div>
            <button type="button" class="button secondary" disabled={busy !== ''}
              aria-label={`Open ${seriesTitle} for ${episode.title}`}
              onclick={() => openSeries({ id: seriesId, title: seriesTitle })}>Open</button>
          </li>
        {/each}
      </ul>
      {#if wantedCursor}
        <div class="empty">
          <button type="button" class="button secondary" disabled={busy !== ''}
            onclick={() => wantedCursor && loadWanted(wantedCursor)}>Load more wanted episodes</button>
        </div>
      {/if}
    {:else if wantedLoaded}
      <p class="empty">No episodes are wanted.</p>
    {:else if !wantedError}
      <p class="empty" role="status">Loading wanted episodes…</p>
    {/if}
  </section>
  {#if canReadDownloads}
    {#key principal}
      <TVPackReservations {unauthenticated} />
    {/key}
  {/if}
{/if}

<style>
  .manual { border-top: 1px solid var(--line); padding-top: 14px; }
  .lower-panel { margin-top: 20px; }
  .episode-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; }
  .season-head { display: flex; align-items: center; justify-content: space-between; gap: 8px;
    padding: 0 18px 0 0; border-top: 1px solid var(--line); }
  .season-title { padding: 12px 18px; font-size: .94rem; }
  .season-note { padding: 0 18px 8px; }
  .series-type { padding: 12px 18px; border-top: 1px solid var(--line); }
  .series-type h3 { font-size: .94rem; margin: 0 0 6px; }
  .series-type form { padding: 8px 0 0; }
  fieldset { border: 0; margin: 0; padding: 0; display: flex; flex-wrap: wrap; gap: 8px 16px; }
  legend { font-weight: 600; margin-bottom: 6px; width: 100%; }
</style>
