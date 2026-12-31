<script lang="ts">
  import { base } from '$app/paths';
  import { onMount, tick } from 'svelte';
  import { APIError, createAPI, read, type Schema } from '$lib/api';
  import TorrentState from '$lib/downloads/TorrentState.svelte';
  import { releaseUnavailableLabel } from '$lib/workflow-labels';
  import { acquisitionError, supportsTVOperation, tvCommand } from './tv-acquisition';
  import { episodeList } from './tv-season-search';

  let { unauthenticated }: { unauthenticated: () => void } = $props();

  type Reservation = Schema['TVPackReservation'];
  type Reason = Schema['TVPackRecoveryReason'];
  const path = '/api/v1/tv/pack-reservations';
  const api = createAPI(base);
  const requests = new AbortController();
  let supported = $state(false);
  let busy = $state(false);
  let items = $state<Reservation[]>([]);
  let nextCursor = $state<string | null>(null);
  let error = $state('');
  let denied = $state(false);
  let moreButton = $state<HTMLButtonElement>();
  let status = $state<HTMLParagraphElement>();
  // A pack is a Download (D30), so the download actions apply to it.
  type Action = 'fail' | 'remove' | 'ignore';
  const actionKeys = new Map<string, string>();
  let acting = $state('');
  let notice = $state('');
  const finished: Reservation['phase'][] = ['imported', 'failed'];
  const actionLabels: Record<Action, string> = { fail: 'Fail', remove: 'Remove', ignore: 'Ignore' };
  const actionDone: Record<Action, string> = { fail: 'failed', remove: 'removed', ignore: 'ignored' };

  const phases: Record<Reservation['phase'], string> = {
    prepared: 'Prepared',
    submitting: 'Submitting',
    submission_unknown: 'Submission unconfirmed',
    downloading: 'Downloading',
    duplicate_held: 'Duplicate held',
    payload_blocked: 'Payload blocked',
    payload_ready: 'Payload ready',
    imported: 'Imported',
    failed: 'Failed'
  };

  const checkHistory = 'Ask an administrator to reconcile the download client’s queue and history before submitting another copy.';
  const checkDuplicate = 'Ask an administrator to identify the original download in the client before submitting another copy.';
  const checkPayload = 'Ask an administrator to verify the completed download and its files in the client.';
  const checkImport = 'Reload to check progress. If it stalls, ask an administrator to reconcile the import journal.';
  const recovery: Record<Reason, string> = {
    awaiting_submission: 'The reservation is waiting for submission. Reload to check progress.',
    release_url_unavailable: 'The saved release URL is unavailable. Ask an administrator to review the reservation and its held claims.',
    offer_snapshot_unavailable: 'The saved release evaluation is unavailable. Ask an administrator to review the reservation and its held claims.',
    placement_changed: 'The library placement changed after reservation. Ask an administrator to compare the current placement with the reserved one.',
    add_intent_persisted: 'Submission was recorded locally. Reload to check whether the client accepted it.',
    add_response_unknown: 'The client’s response to submission is unknown. ' + checkHistory,
    marker_absent: 'No matching submission marker was found. ' + checkHistory,
    client_identity_changed: 'The configured download client changed. Ask an administrator to check the original client’s queue and history.',
    conflicting_history: 'The client reported conflicting history. ' + checkHistory,
    ambiguous_marker: 'Several client entries matched the submission marker. ' + checkHistory,
    unexpected_client_observation: 'The client reported an unexpected download state. ' + checkHistory,
    client_observation_unavailable: 'The client’s download state could not be checked. Ask an administrator to verify client connectivity and history.',
    submission_unconfirmed: 'The download client has yet to confirm submission. ' + checkHistory,
    duplicate_acknowledged: 'The client reported a duplicate. ' + checkDuplicate,
    external_or_unresolved_original: 'The original download belongs to another submission or could not be identified. ' + checkDuplicate,
    duplicate_unresolved: 'The duplicate is still unresolved. ' + checkDuplicate,
    password_required: 'The archive requires a password. Ask an administrator to review the download in the client.',
    unpack_blocked: 'The client could not unpack the archive. Ask an administrator to check the client’s unpack error.',
    move_failed: 'The client could not move the downloaded files. Ask an administrator to check destination access and free space.',
    incomplete_history: 'The client’s download history is incomplete. ' + checkHistory,
    payload_requires_review: 'The downloaded files need review. ' + checkPayload,
    payload_identity_unavailable: 'The completed download could not be linked to this reservation. ' + checkHistory,
    awaiting_import: 'The payload is ready and waiting for import. ' + checkImport,
    import_placement_pending: 'Some planned files still need to be placed in the library. ' + checkImport,
    import_cleanup_pending: 'Library placement was recorded and cleanup is pending. ' + checkImport,
    import_completion_pending: 'Cleanup was recorded and import finalization is pending. ' + checkImport,
    add_rejected: 'The client rejected the submission. Ask an administrator to check the client’s rejection reason.',
    native_failed: 'The client reported a failed download. Ask an administrator to check the client’s download history.',
    submission_revalidation_refused: 'The reservation no longer passed its pre-submission checks. Ask an administrator to review the placement and release eligibility.',
    submission_failed: 'Submission failed. Ask an administrator to review the reservation before submitting another copy.',
    downloader_settings_unverified: 'The download client settings could not be verified. Ask an administrator to check the client configuration.',
    indexer_settings_changed: 'Indexer settings changed after reservation. Ask an administrator to review the current indexer configuration.',
    indexer_budget_denied: 'The indexer request budget blocked submission. Ask an administrator to check the indexer’s budget and reset time.',
    nzb_fetch_unavailable: 'The release could not be retrieved. Ask an administrator to check the indexer’s availability and access.',
    release_unavailable: releaseUnavailableLabel,
    download_space_insufficient: 'The download destination had insufficient free space. Ask an administrator to check available space.'
  };

  const date = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' });

  onMount(() => {
    void supportsTVOperation(base, path, 'get', 'listTVPackReservations', requests.signal, unauthenticated)
      .then((available) => {
        if (!available || requests.signal.aborted) return;
        supported = true;
        void load();
      });
    return () => requests.abort();
  });

  async function act(item: Reservation, action: Action) {
    if (acting) return;
    acting = item.id;
    notice = '';
    error = '';
    try {
      await tvCommand(actionKeys, `${action}:${item.id}:${item.version}`, async (key) => {
        const params = { header: { 'Idempotency-Key': key }, path: { downloadId: item.id } };
        const version = item.version;
        if (action === 'fail') {
          return read(api.POST('/api/v1/downloads/{downloadId}/fail', {
            params, body: { version, blocklist: true, search: false }, signal: requests.signal
          }));
        }
        if (action === 'remove') {
          return read(api.POST('/api/v1/downloads/{downloadId}/remove', {
            params, body: { version, deleteData: true }, signal: requests.signal
          }));
        }
        return read(api.POST('/api/v1/downloads/{downloadId}/ignore', { params, body: { version }, signal: requests.signal }));
      });
      if (requests.signal.aborted) return;
      notice = item.torrent && action === 'remove' ? 'Torrent pack removal requested.' : `Season pack ${actionDone[action]}.`;
      acting = '';
      await load();
    } catch (cause) {
      if (requests.signal.aborted) return;
      if (cause instanceof APIError && cause.status === 409) {
        error = 'This season pack is importing or already finished. Reload to see its current state.';
      } else if (cause instanceof APIError && cause.status === 412) {
        error = 'This season pack changed. Reload reservations and try again.';
      } else {
        error = acquisitionError(cause, unauthenticated, 'Could not update the season pack. Try again.');
      }
    } finally {
      acting = '';
    }
  }

  async function load(cursor?: string) {
    if (busy || denied || requests.signal.aborted) return;
    busy = true;
    error = '';
    try {
      const page = await read(api.GET(path, {
        params: { query: { limit: 20, cursor } }, signal: requests.signal
      }));
      if (requests.signal.aborted) return;
      items = [...new Map([...(cursor ? items : []), ...page.items].map((item) => [item.id, item])).values()];
      nextCursor = page.nextCursor === cursor ? null : page.nextCursor;
      if (!nextCursor && moreButton === document.activeElement) {
        await tick();
        status?.focus();
      }
    } catch (cause) {
      if (requests.signal.aborted) return;
      if (cause instanceof APIError && [401, 403, 404, 405].includes(cause.status)) {
        items = [];
        nextCursor = null;
        denied = true;
        error = 'TV pack reservations are unavailable or outside your access.';
        if (cause.status === 401) unauthenticated();
      } else {
        error = 'Could not load TV pack reservations. Check again in a moment.';
      }
    } finally {
      busy = false;
    }
  }
</script>

{#if supported}
  <section class="panel reservations" aria-labelledby="tv-pack-title">
    <header class="panel-head">
      <h2 id="tv-pack-title">TV pack reservations</h2>
      {#if !denied}
        <button type="button" class="button secondary" aria-disabled={busy} onclick={() => load()}>
          Reload reservations
        </button>
      {/if}
    </header>
    {#if error}<p class="empty" role="alert">{error}</p>{/if}
    {#if notice}<p class="empty" role="status">{notice}</p>{/if}
    {#if !denied}
      <p class="empty" role="status" tabindex="-1" bind:this={status}>
        {#if busy}Loading TV pack reservations…
        {:else if items.length}{items.length} {items.length === 1 ? 'reservation' : 'reservations'} shown.
        {:else if !error}No TV pack reservations.
        {/if}
      </p>
    {/if}
    {#if items.length}
      <ul class="records" role="list" aria-label="Reservations">
        {#each items as item (item.id)}
          <li class="record">
            <div class="record-top">
              <span class="pill">{Object.hasOwn(phases, item.phase) ? phases[item.phase] : 'Unknown status'}</span>
              <strong>{item.fullSeason ? 'Full season pack' : 'Partial season pack'}{item.torrent ? ' · Torrent' : ''}</strong>
            </div>
            <p class="detail">Reservation {item.id}</p>
            <dl class="facts">
              <dt>Created</dt><dd><time datetime={item.createdAt}>{date.format(new Date(item.createdAt))}</time></dd>
              <dt>Title slot ID</dt><dd>{item.titleSlotId}</dd>
              <dt>Season ID</dt><dd>{item.seasonId}</dd>
              <dt>Original root ID</dt><dd>{item.rootFolderId}</dd>
            </dl>
            {#if item.recoveryReason}
              <p class="recovery">
                {Object.hasOwn(recovery, item.recoveryReason) ? recovery[item.recoveryReason] :
                  'Recovery details are unavailable. Ask an administrator to review the reservation.'}
              </p>
            {/if}
            {#if item.torrent}
              <TorrentState download={{ torrent: item.torrent, phase: item.phase, detail: item.recoveryReason ?? '' }} />
              {#if item.targetEpisodes?.length}
                <p class="detail">Target episodes: {episodeList(item.targetEpisodes)}</p>
              {/if}
            {/if}
            {#if item.heldClaims.length}
              <h3>Held episode claims</h3>
              <ul class="claims" aria-label="Held episode claims">
                {#each item.heldClaims as claim (claim.itemSlotId)}
                  <li>Episode {claim.episode} · {claim.gain ? 'Gain' : 'No gain'} · Slot {claim.itemSlotId}</li>
                {/each}
              </ul>
            {:else}
              <p class="detail">No episode claims held.</p>
            {/if}
            {#if item.coveredEpisodes?.length}
              <p class="detail">Covered by this pack, already satisfied: {episodeList(item.coveredEpisodes)}</p>
            {/if}
            {#if !finished.includes(item.phase)}
              <div class="actions" role="group" aria-label={`Actions for reservation ${item.id}`}>
                {#each Object.keys(actionLabels) as Action[] as action (action)}
                  <button type="button" class="button secondary" aria-disabled={acting !== ''}
                    onclick={() => act(item, action)}>{actionLabels[action]} pack</button>
                {/each}
              </div>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
    {#if nextCursor}
      <div class="empty">
        <button type="button" class="button secondary" aria-disabled={busy} bind:this={moreButton}
          onclick={() => nextCursor && load(nextCursor)}>Load more reservations</button>
      </div>
    {/if}
  </section>
{/if}

<style>
  .reservations { margin-top: 20px; }
  .recovery { margin-top: 12px; font-size: .87rem; line-height: 1.5; }
  h3 { margin-top: 12px; font-size: .85rem; }
  .claims { padding-inline-start: 20px; font-size: .82rem; line-height: 1.6; }
  .actions { display: flex; gap: 8px; margin-top: 12px; flex-wrap: wrap; }
  button[aria-disabled="true"] { opacity: .65; cursor: wait; }
</style>
