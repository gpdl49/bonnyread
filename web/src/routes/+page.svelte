<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { Dashboard, fixtureId } from '$lib/dashboard.svelte';
  import type { Schema } from '$lib/api';
  import './dashboard.css';

  const dashboard = new Dashboard(base);
  let username = $state('');
  let password = $state('');
  let jobId = $state('');
  const movie = $derived(dashboard.items[0]);
  const jobs = $derived(dashboard.jobIds.flatMap((id) => dashboard.jobs.filter((job) => job.id === id)));
  const busy = $derived(Boolean(dashboard.busy));
  const canSignIn = $derived(dashboard.meta?.setupComplete && dashboard.meta.signInMethods.includes('password'));

  const phases: Record<Schema['Download']['phase'], string> = {
    submitting: 'Submitting',
    submission_unknown: 'Submission unknown',
    downloading: 'Downloading',
    duplicate_held: 'Duplicate held',
    import_blocked: 'Import blocked',
    importing: 'Importing',
    imported: 'Imported',
    failed: 'Failed'
  };

  const jobNames: Record<string, string> = { grab: 'Grab', reindex: 'Library reindex', search: 'Release search' };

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

  onMount(() => {
    void dashboard.connect();
    return () => dashboard.dispose();
  });
</script>

<svelte:head>
  <title>Bonnyread · Movie operations</title>
  <meta name="description" content="Bonnyread movie workflow dashboard" />
</svelte:head>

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
        <a href="#movie">Movie</a>
        <a href="#releases">Releases</a>
        <a href="#activity">Activity</a>
        <a href="#files">Library files</a>
        <a href="#jobs">Jobs</a>
      </nav>
      <div class="server">
        <strong>{dashboard.meta?.name}</strong>
        <small>v{dashboard.meta?.version}</small>
      </div>
    </aside>

    <main id="main" class="workspace">
      <header class="page-head">
        <div>
          <h1>Movie operations</h1>
          <p>Lantern Harbor fixture library</p>
        </div>
        <div class="header-actions">
          <span class="connection" data-state={dashboard.streamState} role="status">
            <span aria-hidden="true"></span>
            {dashboard.streamState === 'live' ? 'Live updates' :
              dashboard.streamState === 'polling' ? 'Polling' : 'Connecting'}
          </span>
          <button class="button secondary" disabled={dashboard.refreshing} onclick={() => dashboard.refresh()}>
            {dashboard.refreshing ? 'Refreshing…' : 'Refresh'}
          </button>
        </div>
      </header>

      {#if dashboard.actionError}
        <p class="banner error" role="alert">{dashboard.actionError}</p>
      {:else if dashboard.notice}
        <p class="banner" role="status">{dashboard.notice}</p>
      {/if}
      {#if dashboard.loadErrors.length}
        <div class="banner error" role="status">
          <strong>Some data could not be refreshed.</strong>
          <ul>{#each dashboard.loadErrors as error}<li>{error}</li>{/each}</ul>
        </div>
      {/if}

      <div class="dashboard-grid">
        <div class="column">
          <section id="movie" class="movie-card" aria-labelledby="movie-title">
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
              {:else}
                <button class="button primary" disabled={busy} onclick={() => dashboard.monitor()}>Monitor Lantern Harbor</button>
              {/if}
            </div>
          </section>

          <section id="releases" class="panel" aria-labelledby="releases-title">
            <header class="panel-head">
              <h2 id="releases-title">Releases</h2>
              {#if dashboard.releases.length}
                <span class="count">{dashboard.releases.length} evaluated</span>
              {/if}
            </header>
            {#if dashboard.searchOutcome?.outcome === 'failed'}
              <p class="empty" role="status">The indexer search failed. Start a new search to retry.</p>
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
                        <span class="subtle">{release.slot}</span>
                      </div>
                      <strong>{release.title}</strong>
                      {#if release.reasons.length}
                        <ul class="reasons">
                          {#each release.reasons as reason}<li><code>{reason}</code></li>{/each}
                        </ul>
                      {/if}
                    </div>
                    {#if release.accepted}
                      <button class="button secondary" disabled={busy || dashboard.grabbed.includes(release.id)}
                        onclick={() => dashboard.grab(release)}>
                        {dashboard.grabbed.includes(release.id) ? 'Grab queued' : 'Grab release'}
                      </button>
                    {/if}
                  </li>
                {/each}
              </ul>
            {:else if !dashboard.searchId}
              <p class="empty">{movie ? 'Search the indexer to evaluate releases for this movie.' :
                'Monitor Lantern Harbor to start a release search.'}</p>
            {:else if dashboard.searchOutcome?.outcome === 'success' && dashboard.searchOutcome.count === 0}
              <p class="empty">No releases found.</p>
            {:else if dashboard.searchOutcome?.outcome !== 'failed'}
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
                        {phases[download.phase]}
                      </span>
                      <span class="subtle">Revision {download.version}</span>
                    </div>
                    <strong>{download.releaseTitle}</strong>
                    {#if download.detail}<p class="detail"><code>{download.detail}</code></p>{/if}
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
        </div>

        <div class="column">
          <section id="files" class="panel" aria-labelledby="files-title">
            <header class="panel-head">
              <h2 id="files-title">Library files</h2>
              <button class="button secondary" disabled={busy} onclick={() => dashboard.reindex()}>Reindex</button>
            </header>
            {#if movie?.files.length}
              <ul class="records">
                {#each movie.files as file (file.path)}
                  <li class="record">
                    <strong class="file-path">{file.path}</strong>
                    <p class="detail">{bytes(file.sizeBytes)} · {file.source === 'import' ? 'Imported' : 'Reindexed'}</p>
                  </li>
                {/each}
              </ul>
            {:else}
              <p class="empty">No files indexed for Lantern Harbor.</p>
            {/if}
          </section>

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
        </div>
      </div>
    </main>
  </div>
{:else}
  <main class="auth">
    <div class="auth-card">
      <div class="brand">{@render brand()}</div>
      {#if dashboard.session === 'loading'}
        <h1>Connecting</h1>
        <p role="status">Checking the server and your session…</p>
      {:else if dashboard.session === 'unavailable'}
        <h1>Connection unavailable</h1>
        <p class="banner error" role="alert">{dashboard.actionError}</p>
        <button class="button primary" onclick={() => dashboard.connect()}>Try again</button>
      {:else}
        <h1>Owner sign-in</h1>
        {#if canSignIn}
          <p>Sign in to manage the Lantern Harbor fixture library.</p>
          {#if dashboard.actionError}<p class="banner error" role="alert">{dashboard.actionError}</p>{/if}
          <form onsubmit={(event) => {
            event.preventDefault();
            const credentials = password;
            password = '';
            void dashboard.login(username, credentials);
          }}>
            <label for="username">Username</label>
            <input id="username" bind:value={username} autocomplete="username" maxlength="128" required disabled={busy} />
            <label for="password">Password</label>
            <input id="password" type="password" bind:value={password} autocomplete="current-password"
              maxlength="1024" required disabled={busy} />
            <button class="button primary" disabled={busy}>{busy ? 'Signing in…' : 'Sign in'}</button>
          </form>
        {:else}
          <p role="status">{dashboard.meta?.setupComplete ? 'Password sign-in is unavailable on this server.' :
            'The Owner account is configured with the deployment password file.'}</p>
          <button class="button secondary" onclick={() => dashboard.connect()}>Check again</button>
        {/if}
      {/if}
    </div>
  </main>
{/if}
