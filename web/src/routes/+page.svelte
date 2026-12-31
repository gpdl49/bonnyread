<script lang="ts">
  import { minimumAvailabilityLabels, movieAvailabilityText } from '$lib/movie-availability';
  import { base } from '$app/paths';
  import { holdAnchor } from '$lib/hold-anchor';
  import { onMount, tick } from 'svelte';
  import { Dashboard, fixtureId } from '$lib/dashboard.svelte';
  import { connectivity } from '$lib/connectivity.svelte';
  import OutboundSettings from '$lib/proxies/OutboundSettings.svelte';
  import DownloadClient from '$lib/downloads/DownloadClient.svelte';
  import PathMappings from '$lib/downloads/PathMappings.svelte';
  import MetadataCredentials from '$lib/metadata/MetadataCredentials.svelte';
  import AboutSources from '$lib/metadata/AboutSources.svelte';
  import Provenance from '$lib/metadata/Provenance.svelte';
  import TVSeriesPanel from '$lib/metadata/TVSeriesPanel.svelte';
  import RequestsPage from '$lib/requests/RequestsPage.svelte';
  import { discoverRequestSupport, mayRequest, requestAccess, type RequestSupport } from '$lib/requests/requests';
  import IssuesPage from '$lib/issues/IssuesPage.svelte';
  import TitleIssueReport from '$lib/issues/TitleIssueReport.svelte';
  import { discoverIssueSupport, issueAccess, type IssueSupport } from '$lib/issues/issues';
  import DownloadActions from '$lib/downloads/DownloadActions.svelte';
  import TorrentState from '$lib/downloads/TorrentState.svelte';
  import DownloadTargets from '$lib/downloads/DownloadTargets.svelte';
  import Indexers from '$lib/indexers/Indexers.svelte';
  import IrcNetworks from '$lib/indexers/IrcNetworks.svelte';
  import Notifications from '$lib/notifications/Notifications.svelte';
  import JobsPage from '$lib/jobs/JobsPage.svelte';
  import Backups from '$lib/backups/Backups.svelte';
  import Plugins from '$lib/plugins/Plugins.svelte';
  import HealthPanel from '$lib/health/HealthPanel.svelte';
  import LibraryScans from '$lib/library/LibraryScans.svelte';
  import TVLibraryImport from '$lib/library/TVLibraryImport.svelte';
  import NamingPage from '$lib/naming/NamingPage.svelte';
  import ProfilesPage from '$lib/profiles/ProfilesPage.svelte';
  import ReleaseEvaluation from '$lib/profiles/ReleaseEvaluation.svelte';
  import GrabDecisions from '$lib/delay/GrabDecisions.svelte';
  import EnrolmentRequired from '$lib/security/EnrolmentRequired.svelte';
  import LibraryGroupsPanel from '$lib/security/LibraryGroupsPanel.svelte';
  import AuditPanel from '$lib/security/AuditPanel.svelte';
  import SecuritySection from '$lib/security/SecuritySection.svelte';
  import TotpSignIn from '$lib/security/TotpSignIn.svelte';
  import UsersPanel from '$lib/security/UsersPanel.svelte';
  import IdentitySettings from '$lib/security/IdentitySettings.svelte';
  import LanAccessPanel from '$lib/security/LanAccessPanel.svelte';
  import OidcProviders from '$lib/security/OidcProviders.svelte';
  import ForwardAuthSettings from '$lib/security/ForwardAuthSettings.svelte';
  import MediaServers from '$lib/security/MediaServers.svelte';
  import MediaServerSignIn from '$lib/security/MediaServerSignIn.svelte';
  import { oidcStartURL, takeSignInError } from '$lib/security/oidc';
  import { can, canAccessTV, isOwner } from '$lib/security/permissions';
  import { Security, SignIn } from '$lib/security/security.svelte';
  import { nativeTransportAvailable } from '$lib/snapshot';
  import type { Schema } from '$lib/api';
  import {
    adoptionMatchLabels,
    adoptionMatchTone,
    downloadPhases,
    extraKindLabels,
    releaseUnavailableLabel,
    settingsSourceLabels,
    settingsStatusLabels
  } from '$lib/workflow-labels';
  import './dashboard.css';

  const dashboard = new Dashboard(base);
  const signIn = new SignIn(base, () => dashboard.connect());
  // A 401 in the security section: the dashboard refresh confirms it and returns to sign-in.
  const security = new Security(base, () => {
    if (signIn.step === 'enrol') void signIn.ended();
    else void dashboard.refresh();
  });
  let hash = $state('');
  const view = $derived(hash === '#naming' || hash.startsWith('#naming-') ? 'naming' :
    hash === '#profiles' || hash.startsWith('#profiles-') ? 'profiles' : hash === '#tv' ? 'tv' : hash === '#requests' ? 'requests' : hash === '#issues' ? 'issues' : hash === '#about' ? 'about' : hash === '#jobs' ? 'jobs' : 'dashboard');
  // The request operations are linked only when the server advertises them.
  let requestSupport = $state<RequestSupport>();
  let requestProbe = '';
  const requestsLinked = $derived(requestAccess(requestSupport, security.principal).list);
  $effect(() => {
    const id = security.principal?.user.id;
    if (!id || !mayRequest(security.principal) || requestProbe === id) return;
    requestProbe = id;
    void discoverRequestSupport(base).then((support) => { requestSupport = support; });
  });
  // Issues are linked the same way, to principals who may read them.
  let issueSupport = $state<IssueSupport>();
  let issueProbe = '';
  const issuesLinked = $derived(issueAccess(issueSupport, security.principal).list);
  $effect(() => {
    const id = security.principal?.user.id;
    if (!id || !can(security.principal, 'issue:read') || issueProbe === id) return;
    issueProbe = id;
    void discoverIssueSupport(base).then((support) => { issueSupport = support; });
  });
  let heading = $state<HTMLHeadingElement>();
  let username = $state('');
  let password = $state('');
  let jobId = $state('');
  let movieTitle = $state('');
  let addMovieAvailability = $state<'announced' | 'in_cinemas' | 'released'>('released');
  const movie = $derived(dashboard.items.find((item) => item.monitored && !item.slotPath) ?? dashboard.items.find((item) => !item.slotPath));
  const libraryFiles = $derived(dashboard.items.flatMap((item) => item.files.map((file) => ({ item, file }))));
  const jobs = $derived(dashboard.jobIds.flatMap((id) => dashboard.jobs.filter((job) => job.id === id)));
  const busy = $derived(Boolean(dashboard.busy));
  const authError = $derived(signIn.error || dashboard.actionError);
  const authNotice = $derived(signIn.notice || dashboard.notice);
  const canSignIn = $derived(dashboard.meta?.setupComplete && dashboard.meta.signInMethods.includes('password'));
  const oidcProviders = $derived(dashboard.meta?.signInMethods.includes('oidc') ? dashboard.meta.oidcProviders ?? [] : []);
  const mediaServers = $derived(dashboard.meta?.signInMethods.includes('media_server') ? dashboard.meta.mediaServers ?? [] : []);
  const adoptionCandidates = $derived(dashboard.adoptionScan?.candidates ?? []);
  const adoptionIssues = $derived(dashboard.adoptionScan?.issues ?? []);
  const settingsPreview = $derived(dashboard.settingsPreview);
  const movieSlots = ['480p', '720p', '1080p', '2160p'];

  // The API reports a grab as a `submit` job (internal/app/commands.go).
  const jobNames: Record<string, string> = {
    grab: 'Grab', submit: 'Grab', reindex: 'Library reindex', search: 'Release search'
  };

  function time(value: string | null) {
    return value ? new Date(value).toLocaleString() : '—';
  }

  function bytes(value: number) {
    if (value < 1024) return `${value} B`;
    const units = ['KiB', 'MiB', 'GiB', 'TiB', 'PiB'];
    let amount = value / 1024;
    let unit = 0;
    while (amount >= 1024 && unit < units.length - 1) {
      amount /= 1024;
      unit++;
    }
    return `${amount.toLocaleString(undefined, { maximumFractionDigits: 1 })} ${units[unit]}`;
  }

  function subtitleTags(extra: Schema['LibraryExtra']) {
    return [extra.language, extra.forced && 'Forced', extra.hearingImpaired && 'HI'].filter(Boolean) as string[];
  }

  // The naming page is a hash view, so it loads nothing until it is opened and
  // the dashboard anchors keep working. Moving between views focuses the heading
  // or scrolls to the anchor once the target view has rendered.
  let releaseAnchor = () => {};
  async function syncView() {
    const before = view;
    releaseAnchor();
    hash = location.hash;
    if (before === view) return;
    await tick();
    const target = hash && view === 'dashboard' ? document.getElementById(hash.slice(1)) : undefined;
    if (target) releaseAnchor = holdAnchor(target);
    else heading?.focus();
  }

  // A session that may only enrol TOTP (IAM-024) cannot load the dashboard.
  async function connect() {
    if (await signIn.resume()) {
      // The enrolment screen also needs the server's session-cookie warning.
      await dashboard.loadMeta().catch(() => {});
    } else {
      await dashboard.connect();
    }
  }

  onMount(() => {
    // The OIDC callback reports a refused sign-in in the hash.
    signIn.error = takeSignInError(location, history);
    hash = location.hash;
    void connect();
    window.addEventListener('hashchange', syncView);
    return () => {
      window.removeEventListener('hashchange', syncView);
      releaseAnchor();
      dashboard.dispose();
    };
  });
</script>

<svelte:head>
  <title>Bonnyread · {view === 'naming' ? 'Naming schemes' : view === 'profiles' ? 'Profiles' : view === 'tv' ? 'TV library' : view === 'requests' ? 'My requests' : view === 'issues' ? 'Issues' : view === 'about' ? 'About data sources' : view === 'jobs' ? 'Jobs' : 'Movie operations'}</title>
  <meta name="description" content="Bonnyread movie and TV library dashboard" />
</svelte:head>

{#snippet providerButtons()}
  {#if oidcProviders.length}
    <div class="sso-buttons" aria-label="Single sign-on">
      {#each oidcProviders as provider (provider.slug)}
        <a class="button secondary" href={oidcStartURL(base, provider.slug)}>Sign in with {provider.displayName}</a>
      {/each}
    </div>
  {/if}
  <MediaServerSignIn servers={mediaServers} {signIn} />
{/snippet}

{#snippet connectionWarning()}
  {#if dashboard.meta?.insecureSessionCookie && !nativeTransportAvailable()}
    <p class="banner warning" role="note" aria-label="Connection security">
      This connection uses HTTP. Anyone who can see your network traffic could read your password or take over your session.
      Open Bonnyread using HTTPS. If you don't have an HTTPS address, ask the server administrator to set one up.
    </p>
  {/if}
{/snippet}

{#snippet offlineRetry()}
  {connectivity.probing ? 'Checking…' : `Retrying in ${connectivity.secondsLeft} s.`}
  <button class="button secondary" disabled={connectivity.probing} onclick={() => connectivity.retryNow()}>Retry now</button>
{/snippet}

{#snippet brand()}
  <span class="brand-mark" aria-hidden="true"><i></i><i></i><i></i><i></i><i></i><i></i></span>
  <span class="wordmark">Bonnyread</span>
{/snippet}

{#if dashboard.session === 'ready'}
  <a class="skip-link" href="#main">Skip to dashboard</a>
  <div class="shell">
    <aside class="sidebar">
      <div class="brand">{@render brand()}</div>
      <nav aria-label="Dashboard sections">
        <a href="#health">Health</a>
        <a href="#movie">Movie</a>
        {#if view === 'tv' || canAccessTV(security.principal, 'library:read')}
          <a href="#tv" aria-current={view === 'tv' ? 'page' : undefined}>TV</a>
        {/if}
        {#if view === 'requests' || requestsLinked}
          <a href="#requests" aria-current={view === 'requests' ? 'page' : undefined}>Requests</a>
        {/if}
        {#if issuesLinked}
          <a href="#issues" aria-current={view === 'issues' ? 'page' : undefined}>Issues</a>
        {/if}
        <a href="#releases">Releases</a>
        <a href="#activity">Activity</a>
        <a href="#adoption">Adoption</a>
        <a href="#settings-preview">Settings preview</a>
        {#if can(security.principal, 'indexer:read')}<a href="#indexers">Indexers</a><a href="#irc-networks">IRC networks</a>{/if}
        {#if can(security.principal, 'notification:read')}<a href="#notifications">Notifications</a>{/if}
        <a href="#files">Library files</a>
        {#if can(security.principal, 'settings:read')}<a href="#download-client">Download client</a>{/if}
        {#if can(security.principal, 'settings:read')}<a href="#path-mappings">Path mappings</a>{/if}
        {#if can(security.principal, 'credential:read')}<a href="#metadata-credentials">Metadata sources</a>{/if}
        {#if isOwner(security.principal)}<a href="#identity-settings">Identity</a>{/if}
        {#if can(security.principal, 'library:read')}<a href="#library-scans">Library scans</a>{/if}
        <a href="#jobs" aria-current={view === 'jobs' ? 'page' : undefined}>Jobs</a>
        <a href="#security">Security</a>
        {#if can(security.principal, 'user:read')}<a href="#users">Users</a>{/if}
        {#if can(security.principal, 'media_management:read')}<a href="#library-groups">Library groups</a>{/if}
        {#if can(security.principal, 'audit:read')}<a href="#audit">Audit log</a>{/if}
        {#if can(security.principal, 'system:manage')}<a href="#backups">Backups</a>{/if}
        {#if can(security.principal, 'system:manage')}<a href="#plugins">Plug-ins</a>{/if}
        <a href="#naming" aria-current={view === 'naming' ? 'page' : undefined}>Naming</a>
        {#if can(security.principal, 'profile:read')}
          <a href="#profiles" aria-current={view === 'profiles' ? 'page' : undefined}>Profiles</a>
        {/if}
        <a href="#about" aria-current={view === 'about' ? 'page' : undefined}>About data sources</a>
      </nav>
      <div class="server">
        <strong>{dashboard.meta?.name}</strong>
        <small>v{dashboard.meta?.version}</small>
      </div>
    </aside>

    <main id="main" class="workspace">
      <header class="page-head">
        <div>
          {#if view === 'naming'}
            <h1 bind:this={heading} tabindex="-1">Naming schemes</h1>
            <p>How imported movies are named in the library</p>
          {:else if view === 'profiles'}
            <h1 bind:this={heading} tabindex="-1">Profiles</h1>
            <p>How releases are scored, ranked and accepted for each movie slot</p>
          {:else if view === 'tv'}
            <h1 bind:this={heading} tabindex="-1">TV library</h1>
            <p>Series, seasons, and episodes</p>
          {:else if view === 'requests'}
            <h1 bind:this={heading} tabindex="-1">My requests</h1>
            <p>TV series and seasons you have requested</p>
          {:else if view === 'issues'}
            <h1 bind:this={heading} tabindex="-1">Issues</h1>
            <p>Problems reported with library titles</p>
          {:else if view === 'jobs'}
            <h1 bind:this={heading} tabindex="-1">Jobs</h1>
          {:else if view === 'about'}
            <h1 bind:this={heading} tabindex="-1">About data sources</h1>
            <p>Where Bonnyread's metadata and images come from</p>
          {:else}
            <h1 bind:this={heading} tabindex="-1">Movie operations</h1>
            <p>Movie acquisition and library adoption</p>
          {/if}
        </div>
        <div class="header-actions">
          <span class="connection" data-state={dashboard.streamState} role="status">
            <span aria-hidden="true"></span>
            {dashboard.streamState === 'live' ? 'Live updates' :
              dashboard.streamState === 'polling' ? 'Polling' : 'Connecting'}
          </span>
          {#if view !== 'tv' && view !== 'requests' && view !== 'issues' && view !== 'about' && view !== 'jobs'}
            <button class="button secondary" disabled={dashboard.refreshing} onclick={() => {
              void dashboard.refresh();
              if (view === 'naming') void dashboard.naming.refresh();
            }}>
              {dashboard.refreshing ? 'Refreshing…' : 'Refresh'}
            </button>
          {/if}
          <button class="button secondary" disabled={busy} onclick={() => dashboard.logout()}>
            {dashboard.busy === 'logout' ? 'Signing out…' : 'Sign out'}
          </button>
        </div>
      </header>

      {@render connectionWarning()}
      {#if connectivity.offline}
        <div class="banner offline" role="status">
          <strong>The server is unreachable.</strong>
          {dashboard.snapshotAt
            ? `Showing the views saved ${new Date(dashboard.snapshotAt).toLocaleString()}, read-only.`
            : 'Showing the last loaded views, read-only.'}
          Changes are off until the server is back.
          {@render offlineRetry()}
        </div>
      {/if}
      {#if dashboard.actionError}
        <p class="banner error" role="alert">{dashboard.actionError}</p>
      {:else if dashboard.notice}
        <p class="banner" role="status">{dashboard.notice}</p>
      {/if}
      <!-- The offline banner explains failures during an outage (API-103), including ones that finished before the probe declared it. -->
      {#if dashboard.loadErrors.length && !connectivity.offline}
        <div class="banner error" role="status">
          <strong>Some data could not be refreshed.</strong>
          <ul>{#each dashboard.loadErrors as error}<li>{error}</li>{/each}</ul>
        </div>
      {/if}

      {#if view === 'naming'}
        <NamingPage naming={dashboard.naming} />
      {:else if view === 'profiles'}
        <ProfilesPage principal={security.principal} unauthenticated={() => void dashboard.refresh()}
          loadPrincipal={() => security.load(false)} />
      {:else if view === 'tv'}
        <TVSeriesPanel principal={security.principal} unauthenticated={() => void dashboard.refresh()}
          loadPrincipal={() => security.load(false)} />
      {:else if view === 'jobs'}
        <JobsPage revision={dashboard.jobsRevision} />
      {:else if view === 'about'}
        <AboutSources principal={security.principal} />
      {:else if view === 'issues'}
        <IssuesPage principal={security.principal} unauthenticated={() => void dashboard.refresh()}
          loadPrincipal={() => security.load(false)} />
      {:else if view === 'requests'}
        <RequestsPage principal={security.principal} unauthenticated={() => void dashboard.refresh()}
          loadPrincipal={() => security.load(false)} />
      {:else}
      <HealthPanel panel={dashboard.health} {base} canRelink={can(security.principal, 'system:manage')} />
      <div class="dashboard-grid">
        <div class="column">
          <div id="movie" class="column">
            {#if can(security.principal, 'library:read')}
              <section class="panel" aria-labelledby="movie-lookup-title">
                <header class="panel-head">
                  <h2 id="movie-lookup-title">Find movies</h2>
                </header>
                <form class="lookup" onsubmit={(event) => {
                  event.preventDefault();
                  void dashboard.findMovies(movieTitle);
                }}>
                  <label for="movie-lookup-query">Movie title</label>
                  <div class="field-row">
                    <input id="movie-lookup-query" type="search" maxlength="200" required bind:value={movieTitle} />
                    <button class="button primary" disabled={busy || !movieTitle.trim()}>Search TMDb</button>
                  </div>
                </form>
                {#if movie}
                  <p class="lookup subtle">Bonnyread is monitoring {movie.title} in the available movie slot.</p>
                {/if}
                {#if dashboard.busy === 'movie-lookup'}
                  <p class="empty" role="status">Searching TMDb…</p>
                {:else if dashboard.movieLookupError}
                  <p class="empty" role="alert">{dashboard.movieLookupError}</p>
                {:else if dashboard.movieLookup?.results.length}
                  {#if !movie && can(security.principal, 'library:create')}
                    <div class="lookup">
                      <label for="add-movie-availability">Minimum availability for a new movie</label>
                      <select id="add-movie-availability" bind:value={addMovieAvailability}>
                        {#each Object.entries(minimumAvailabilityLabels) as [value, label] (value)}
                          <option {value}>{label}</option>
                        {/each}
                      </select>
                    </div>
                  {/if}
                  <ul class="records" aria-label="Movie matches">
                    {#each dashboard.movieLookup.results as match (match.metadataId)}
                      <li class="record release">
                        <div>
                          <strong>{match.title}</strong>
                          {#if match.year}<p class="detail">{match.year}</p>{/if}
                        </div>
                        {#if movie?.metadataId === match.metadataId}
                          <span class="pill" data-tone="good">Monitored</span>
                        {:else if !movie && can(security.principal, 'library:create')}
                          <button class="button secondary" disabled={busy}
                            aria-label={`Monitor ${match.title}${match.year ? ` (${match.year})` : ''}`}
                            onclick={() => dashboard.monitor(match.metadataId, addMovieAvailability)}>Monitor</button>
                        {/if}
                      </li>
                    {/each}
                  </ul>
                {:else if dashboard.movieLookup}
                  <p class="empty" role="status">No movies found.</p>
                {/if}
              </section>
            {/if}
            <section class="movie-card" aria-labelledby="movie-title">
              <div class="movie-heading">
                <div class="fixture-mark" aria-hidden="true"><span></span><span></span><span></span></div>
                <div>
                  <h2 id="movie-title">{movie?.title ?? 'Lantern Harbor'}</h2>
                  <p>{movie?.year ?? 2024} <span aria-hidden="true">·</span> {movie?.slot ?? fixtureId}</p>
                </div>
                <span class="pill movie-state" data-tone={movie?.monitored ? 'good' : 'neutral'}>
                  {movie?.monitored ? 'Monitored' : 'Ready to monitor'}
                </span>
              </div>
              <div class="movie-action">
                {#if movie?.monitored}
                  <button class="button primary" disabled={busy} onclick={() => dashboard.search(movie.id)}>Search releases</button>
                {:else if movie?.metadataId}
                  {@const id = movie.metadataId}
                  <button class="button primary" disabled={busy} onclick={() => dashboard.monitor(id)}>Monitor {movie.title}</button>
                {:else}
                  <button class="button primary" disabled={busy} onclick={() => dashboard.monitor()}>Monitor Lantern Harbor</button>
                {/if}
              </div>
              {#if movie?.searchHold}
                <p class="detail">Automatic search paused.</p>
                {#if movie.itemSlotId && can(security.principal, 'library:execute:search')}
                  {@const slotId = movie.itemSlotId}
                  <button class="button secondary" disabled={busy} onclick={() => dashboard.clearSearchHold(slotId)}>Resume automatic search</button>
                {/if}
              {/if}
              {#if movie?.availabilityPending}
                <p class="detail">{movieAvailabilityText(movie.availableOn)}</p>
              {/if}
              {#if movie && can(security.principal, 'library:update')}
                <div class="movie-action">
                  <label for="movie-minimum-availability">Minimum availability</label>
                  <select id="movie-minimum-availability" value={movie.minimumAvailability ?? 'released'} disabled={busy}
                    onchange={(event) => {
                      const value = event.currentTarget.value;
                      if (value === 'announced' || value === 'in_cinemas' || value === 'released') {
                        void dashboard.setMovieAvailability(movie.id, value);
                      }
                    }}>
                    {#each Object.entries(minimumAvailabilityLabels) as [value, label] (value)}
                      <option {value}>{label}</option>
                    {/each}
                  </select>
                </div>
              {/if}
              <Provenance sources={[{ label: 'Movie data', source: 'tmdb' }]} />
            </section>
          </div>

          {#if dashboard.waitingMovies.length}
            <section class="panel" aria-labelledby="wanted-movies-title">
              <header class="panel-head"><h2 id="wanted-movies-title">Wanted movies awaiting availability</h2></header>
              <ul class="records">
                {#each dashboard.waitingMovies as item (item.itemSlotId)}
                  <li class="record"><strong>{item.title}</strong><span>{movieAvailabilityText(item.availableOn)}</span></li>
                {/each}
              </ul>
              {#if dashboard.waitingMoviesError}<p class="detail" role="alert">{dashboard.waitingMoviesError}</p>{/if}
              {#if dashboard.waitingMoviesCursor}
                <button class="button secondary" disabled={dashboard.waitingMoviesLoading}
                  onclick={() => dashboard.showMoreWaitingMovies()}>Show more waiting movies</button>
              {/if}
            </section>
          {/if}

          {#if movie?.monitored && can(security.principal, 'library:read')}
            <GrabDecisions {base} itemId={movie.id} refresh={dashboard.items} />
          {/if}
          {#if movie?.titleId}
            {#key movie.id}
              <TitleIssueReport principal={security.principal} unauthenticated={() => void dashboard.refresh()}
                titleId={movie.titleId} titleName={movie.title} />
            {/key}
          {/if}

          <section id="releases" class="panel" aria-labelledby="releases-title">
            <header class="panel-head">
              <h2 id="releases-title">Releases</h2>
              {#if dashboard.releases.length}
                <span class="count">{dashboard.releases.length} evaluated</span>
              {/if}
            </header>
            {#if dashboard.searchOutcome?.outcome === 'failed' || dashboard.searchOutcome?.outcome === 'error'}
              <p class="empty" role="status">An indexer search failed. Start a new search to retry.</p>
            {:else if dashboard.searchOutcome?.outcome === 'budget_denied'}
              <p class="empty" role="status">An indexer reached its query limit{dashboard.searchOutcome.retryAt ? ` until ${time(dashboard.searchOutcome.retryAt)}` : ''}.</p>
            {/if}
            {#if dashboard.releases.length}
              <ul class="records">
                {#each dashboard.releases as release (release.id)}
                  <li class="record release">
                    <div>
                      <div class="record-top">
                        <span class="pill" data-tone={release.accepted ? 'good' : 'neutral'}>
                          {release.accepted ? 'Accepted' : 'Rejected'}
                        </span>
                        {#if release.evaluation?.rank}
                          <span class="pill rank" data-tone="good">Rank #{release.evaluation.rank}</span>
                        {/if}
                        <span class="subtle">{release.slot}</span>
                      </div>
                      <strong>{release.title}</strong>
                      {#if release.evaluation}
                        <ReleaseEvaluation evaluation={release.evaluation} releases={dashboard.releases} />
                      {/if}
                      {#if release.reasons.length}
                        <ul class="reasons">
                          {#each release.reasons as reason}<li><code>{reason}</code></li>{/each}
                        </ul>
                      {/if}
                    </div>
                    {#if release.accepted || release.protocol === 'torrent'}
                      <button class="button secondary" disabled={!release.accepted || busy || dashboard.grabbed.includes(release.id)}
                        onclick={() => dashboard.grab(release)}>
                        {dashboard.grabbed.includes(release.id) ? 'Grab queued' : 'Grab release'}
                      </button>
                    {/if}
                  </li>
                {/each}
              </ul>
            {:else if !dashboard.searchId}
              <p class="empty">{movie ? 'Search the indexer to evaluate releases for a monitored movie.' :
                'Monitor a movie to start a release search.'}</p>
            {:else if (dashboard.searchOutcome?.outcome === 'success' || dashboard.searchOutcome?.outcome === 'ok') && dashboard.searchOutcome.count === 0}
              <p class="empty">No releases found.</p>
            {:else if !dashboard.searchOutcome}
              <p class="empty" role="status">No evaluations available yet.</p>
            {/if}
          </section>

          <section id="activity" class="panel" aria-labelledby="activity-title">
            <header class="panel-head">
              <h2 id="activity-title">Activity</h2>
              <span class="count">Download &amp; import</span>
            </header>
            {#if dashboard.downloads.length}
              <ul class="records">
                {#each dashboard.downloads as download (download.id)}
                  <li class="record">
                    <div class="record-top">
                      <span class="pill" data-tone={download.phase === 'imported' ? 'good' :
                        ['failed', 'import_blocked', 'duplicate_held', 'submission_unknown'].includes(download.phase) ? 'warn' : 'neutral'}>
                        {downloadPhases[download.phase]}
                      </span>
                      <span class="subtle">Revision {download.version}</span>
                    </div>
                    <strong>{download.releaseTitle}</strong>
                    {#if download.detail === 'release_unavailable'}
                      <p class="detail">{releaseUnavailableLabel}</p>
                    {:else if download.detail}<p class="detail"><code>{download.detail}</code></p>{/if}
                    <TorrentState {download} />
                    {#if can(security.principal, 'activity:delete') && !['imported', 'failed', 'abandoned'].includes(download.phase)}
                      <DownloadActions {download} {busy}
                        onfail={(options) => dashboard.failDownload(download, options)}
                        onremove={(options) => dashboard.removeDownload(download, options)}
                        onignore={() => dashboard.ignoreDownload(download)} />
                    {/if}
                    {#if can(security.principal, 'library:execute:import') &&
                      (download.phase === 'import_blocked' || (download.phase === 'imported' && download.detail === 'library_cleanup_conflict'))}
                      <button class="button secondary" disabled={busy} onclick={() => dashboard.retryMovieImport(download)}>
                        {download.phase === 'imported' ? 'Retry cleanup' : 'Retry import'}
                      </button>
                    {/if}
                    {#if download.clientId || download.heldClientId}
                      <dl class="facts">
                        {#if download.clientId}<dt>Client ID</dt><dd><code>{download.clientId}</code></dd>{/if}
                        {#if download.heldClientId}<dt>Held client ID</dt><dd><code>{download.heldClientId}</code></dd>{/if}
                      </dl>
                    {/if}
                  </li>
                {/each}
              </ul>
            {:else}
              <p class="empty">No download or import activity yet.</p>
            {/if}
          </section>
          {#if can(security.principal, 'activity:read')}<DownloadTargets principal={security.principal} />{/if}
        </div>

        <div class="column">
          <section id="adoption" class="panel" aria-labelledby="adoption-title">
            <header class="panel-head">
              <h2 id="adoption-title">Library adoption</h2>
              <button class="button secondary" disabled={busy} onclick={() => dashboard.scanAdoption()}>
                {dashboard.busy === 'adoption-scan' ? 'Scanning…' : 'Scan read-only roots'}
              </button>
            </header>
            {#if adoptionIssues.length}
              <div class="scan-issues" role="status">
                <strong>Scan issues</strong>
                <ul>
                  {#each adoptionIssues as issue (issue.rootId + issue.path + issue.code)}
                    <li><code>{issue.code}</code> · {issue.rootId} · {issue.path}</li>
                  {/each}
                </ul>
              </div>
            {/if}
            {#if adoptionCandidates.length}
              <ul class="records adoption-list">
                {#each adoptionCandidates as candidate (candidate.id)}
                  {@const draft = dashboard.adoptionDrafts[candidate.id]}
                  <li class="record adoption">
                    <div class="record-top">
                      <span class="pill" data-tone={adoptionMatchTone[candidate.match]}>
                        {adoptionMatchLabels[candidate.match]}
                      </span>
                      <span class="subtle">{bytes(candidate.sizeBytes)}</span>
                    </div>
                    <strong class="file-path">{candidate.path}</strong>
                    {#if draft}
                      <div class="adoption-fields">
                        <label for={`adoption-title-${candidate.id}`}>Title</label>
                        <input id={`adoption-title-${candidate.id}`} bind:value={draft.title} />
                        <label for={`adoption-year-${candidate.id}`}>Year</label>
                        <input id={`adoption-year-${candidate.id}`} type="number" min="1880" max="2100"
                          bind:value={draft.year} />
                        <label for={`adoption-slot-${candidate.id}`}>Slot</label>
                        <select id={`adoption-slot-${candidate.id}`} bind:value={draft.slot}>
                          {#each movieSlots as slot (slot)}
                            <option value={slot}>{slot}</option>
                          {/each}
                        </select>
                        <label for={`adoption-metadata-${candidate.id}`}>Metadata ID
                          {#if candidate.match === 'ambiguous'}
                            <span class="subtle"> (required)</span>
                          {/if}
                        </label>
                        {#if candidate.metadataIds?.length}
                          <select id={`adoption-metadata-${candidate.id}`} bind:value={draft.metadataId}>
                            <option value={undefined}>Choose the movie ID</option>
                            {#each candidate.metadataIds as id (id)}
                              <option value={id}>{id}</option>
                            {/each}
                          </select>
                        {:else}
                          <input id={`adoption-metadata-${candidate.id}`} bind:value={draft.metadataId}
                            placeholder={candidate.metadataId ?? 'tmdb:…'} />
                        {/if}
                      </div>
                    {/if}
                    {#if candidate.extras.length}
                      <ul class="extras">
                        {#each candidate.extras as extra (extra.path)}
                          <li>
                            <span class="pill" data-tone={extra.managed ? 'good' : 'neutral'}>
                              {extraKindLabels[extra.kind]}
                            </span>
                            <span class="subtle">{extra.managed ? 'Managed' : 'Unmanaged'}</span>
                            {#each subtitleTags(extra) as tag (tag)}
                              <span class="pill subtitle-tag">{tag}</span>
                            {/each}
                            <code>{extra.path}</code>
                          </li>
                        {/each}
                      </ul>
                    {/if}
                    <button class="button primary adoption-confirm" disabled={busy || !dashboard.adoptionReady(candidate)}
                      onclick={() => dashboard.confirmAdoption(candidate)}>
                      Confirm adoption
                    </button>
                  </li>
                {/each}
              </ul>
            {:else if dashboard.adoptionScan}
              <p class="empty">No movie candidates were found in the configured read-only roots.</p>
            {:else}
              <p class="empty">Scan read-only movie roots to review files before adopting them in place.</p>
            {/if}
          </section>

          {#if can(security.principal, 'indexer:read')}<Indexers principal={security.principal} /><IrcNetworks principal={security.principal} />{/if}
          {#if can(security.principal, 'notification:read')}<Notifications principal={security.principal} />{/if}
          {#if can(security.principal, 'settings:read')}<OutboundSettings principal={security.principal} />{/if}
          <section id="settings-preview" class="panel" aria-labelledby="settings-preview-title">
            <header class="panel-head">
              <h2 id="settings-preview-title">Settings preview</h2>
              <div class="source-switch" role="group" aria-label="Settings source">
                {#each (['radarr', 'sonarr'] as const) as source}
                  <button class="button secondary" data-active={dashboard.settingsPreviewSource === source}
                    disabled={busy} onclick={() => dashboard.loadSettingsPreview(source)}>
                    {settingsSourceLabels[source]}
                  </button>
                {/each}
              </div>
            </header>
            {#if settingsPreview}
              <div class="preview-meta" role="status">
                <strong>{settingsSourceLabels[settingsPreview.source]}</strong>
                <span class="subtle">v{settingsPreview.version}</span>
              </div>
              {#if settingsPreview.issues.length}
                <ul class="preview-issues">
                  {#each settingsPreview.issues as issue (issue.endpoint + issue.code)}
                    <li><code>{issue.code}</code> · {issue.endpoint}</li>
                  {/each}
                </ul>
              {/if}
              {#if settingsPreview.fields.length}
                <!-- The table scrolls horizontally; keyboard users need focus to scroll it (WCAG 2.1.1, axe scrollable-region-focusable). -->
                <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
                <div class="preview-table" role="region" aria-label="Mapped settings fields" tabindex="0">
                  <table>
                    <thead>
                      <tr>
                        <th scope="col">Provenance</th>
                        <th scope="col">Target</th>
                        <th scope="col">Value</th>
                        <th scope="col">Status</th>
                      </tr>
                    </thead>
                    <tbody>
                      {#each settingsPreview.fields as field (field.endpoint + field.field)}
                        <tr>
                          <td>
                            <code>{field.endpoint}</code>
                            <span class="subtle">{field.field}</span>
                          </td>
                          <td>{field.target ?? '—'}</td>
                          <td>{field.value ?? '—'}</td>
                          <td>
                            <span class="pill" data-tone={field.status === 'mapped' ? 'good' :
                              field.status === 'manual' ? 'warn' : 'neutral'}>
                              {settingsStatusLabels[field.status]}
                            </span>
                            {#if field.requiresCredential}
                              <span class="subtle reentry">Re-entry required</span>
                            {/if}
                          </td>
                        </tr>
                      {/each}
                    </tbody>
                  </table>
                </div>
              {:else}
                <p class="empty">No preview fields returned for this source.</p>
              {/if}
            {:else}
              <p class="empty">Load a Radarr or Sonarr preview to review mapped settings, provenance, and upstream issues.</p>
            {/if}
          </section>

          <section id="files" class="panel" aria-labelledby="files-title">
            <header class="panel-head">
              <h2 id="files-title">Library files</h2>
              <button class="button secondary" disabled={busy || !movie} onclick={() => dashboard.reindex()}>Reindex</button>
            </header>
            {#if libraryFiles.length}
              <ul class="records">
                {#each libraryFiles as { item, file } (`${item.id}:${file.rootId ?? ''}:${file.path}`)}
                  <li class="record">
                    <strong class="file-path">{file.path}</strong>
                    <p class="detail">{item.title} · {bytes(file.sizeBytes)} ·
                      {file.source === 'library_import' ? 'Adopted in place' : file.source === 'import' ? 'Imported' : 'Reindexed'}</p>
                    {#if file.extras?.length}
                      <ul class="extras">
                        {#each file.extras as extra (extra.path)}
                          <li>{extra.path} · {extraKindLabels[extra.kind]}{extra.managed ? ' · Managed' : ''}{subtitleTags(extra).map((tag) => ` · ${tag}`).join('')}</li>
                        {/each}
                      </ul>
                    {/if}
                  </li>
                {/each}
              </ul>
            {:else}
              <p class="empty">No files in the catalog.</p>
            {/if}
          </section>

          {#if can(security.principal, 'settings:read')}<DownloadClient principal={security.principal} />{/if}
          {#if can(security.principal, 'settings:read')}<PathMappings principal={security.principal} />{/if}
          {#if can(security.principal, 'credential:read')}<MetadataCredentials principal={security.principal} />{/if}
          <IdentitySettings principal={security.principal} />
          <LanAccessPanel principal={security.principal} onchange={() => void security.load()} />
          <OidcProviders principal={security.principal} />
          <ForwardAuthSettings principal={security.principal} />
          <MediaServers principal={security.principal} />
          {#if can(security.principal, 'library:read')}<LibraryScans principal={security.principal} />{/if}
          {#if can(security.principal, 'library:read')}<TVLibraryImport principal={security.principal} />{/if}

          <section id="jobs" class="panel" aria-labelledby="jobs-title">
            <header class="panel-head"><h2 id="jobs-title">Jobs</h2></header>
            <form class="lookup" onsubmit={(event) => {
              event.preventDefault();
              void dashboard.findJob(jobId.trim());
            }}>
              <label for="job-id">Look up a job</label>
              <div class="field-row">
                <input id="job-id" placeholder="Job ID" bind:value={jobId} required />
                <button class="button secondary" disabled={busy || !jobId.trim()}>Look up</button>
              </div>
            </form>
            {#if jobs.length}
              <ul class="records">
                {#each jobs as job (job.id)}
                  <li>
                    <details class="record job">
                      <summary>
                        <strong>{jobNames[job.type] ?? job.type}</strong>
                        <span class="pill" data-tone={job.state === 'succeeded' ? 'good' :
                          job.state === 'failed' ? 'warn' : 'neutral'}>{job.state}</span>
                      </summary>
                      <dl class="facts">
                        <dt>ID</dt><dd><code>{job.id}</code></dd>
                        <dt>Target</dt><dd>{job.target.type} · {job.target.id}</dd>
                        <dt>Created</dt><dd>{time(job.createdAt)}</dd>
                        <dt>Created by</dt><dd>{job.createdBy}</dd>
                        <dt>Started</dt><dd>{time(job.startedAt)}</dd>
                        <dt>Finished</dt><dd>{time(job.finishedAt)}</dd>
                        {#if job.progress.current !== undefined || job.progress.total !== undefined}
                          <dt>Progress</dt><dd>{job.progress.current ?? '—'} / {job.progress.total ?? '—'}</dd>
                        {/if}
                        {#if job.progress.message?.code}
                          <dt>Status detail</dt><dd><code>{job.progress.message.code}</code></dd>
                        {/if}
                        {#if job.error}<dt>Error</dt><dd>{job.error.detail || job.error.title}</dd>{/if}
                      </dl>
                      {#if job.result && Object.keys(job.result).length}
                        <pre aria-label="Job result">{JSON.stringify(job.result, null, 2)}</pre>
                      {/if}
                    </details>
                  </li>
                {/each}
              </ul>
            {:else}
              <p class="empty">Grab and reindex jobs will appear here.</p>
            {/if}
          </section>

          <SecuritySection {security} />
        </div>
      </div>
      <UsersPanel {security} />
      <LibraryGroupsPanel {security} />
      <AuditPanel {security} />
      {#if can(security.principal, 'system:manage')}<Backups />{/if}
      {#if can(security.principal, 'system:manage')}<Plugins revision={dashboard.pluginRevision} />{/if}
      {/if}
    </main>
  </div>
{:else}
  <main class="auth">
    <div class="auth-card">
      <div class="brand">{@render brand()}</div>
      {@render connectionWarning()}
      {#if signIn.step === 'enrol'}
        <EnrolmentRequired {security} {signIn} />
      {:else if signIn.step === 'totp'}
        <TotpSignIn {signIn} />
      {:else if dashboard.session === 'loading'}
        <h1>Connecting</h1>
        <p role="status">Checking the server and your session…</p>
      {:else if dashboard.session === 'unavailable'}
        <h1>Connection unavailable</h1>
        <p class="banner error" role="alert">{dashboard.actionError}</p>
        {#if connectivity.offline}
          <p role="status">{@render offlineRetry()}</p>
        {:else}
          <button class="button primary" onclick={() => connect()}>Try again</button>
        {/if}
      {:else}
        <h1>Owner sign-in</h1>
        {#if canSignIn}
          <p>Sign in to manage your movie library.</p>
          {#if authError}
            <p class="banner error" role="alert">{authError}</p>
          {:else if authNotice}
            <p class="banner" role="status">{authNotice}</p>
          {/if}
          <form onsubmit={(event) => {
            event.preventDefault();
            const credentials = password;
            password = '';
            dashboard.actionError = '';
            dashboard.notice = '';
            void signIn.login(username, credentials);
          }}>
            <label for="username">Username</label>
            <input id="username" bind:value={username} autocomplete="username" maxlength="128" required
              disabled={busy || signIn.busy} />
            <label for="password">Password</label>
            <input id="password" type="password" bind:value={password} autocomplete="current-password"
              maxlength="1024" required disabled={busy || signIn.busy} />
            <button class="button primary" disabled={busy || signIn.busy}>{busy || signIn.busy ? 'Signing in…' : 'Sign in'}</button>
          </form>
          {@render providerButtons()}
        {:else if oidcProviders.length || mediaServers.length}
          {#if authError}<p class="banner error" role="alert">{authError}</p>{/if}
          {@render providerButtons()}
        {:else}
          <p role="status">{dashboard.meta?.setupComplete ? 'Password sign-in is unavailable on this server.' :
            'No Owner exists yet. Open the setup link printed in the server log, or run `bonnyread setup-url` on the server.'}</p>
          <button class="button secondary" onclick={() => dashboard.connect()}>Check again</button>
        {/if}
      {/if}
    </div>
  </main>
{/if}
