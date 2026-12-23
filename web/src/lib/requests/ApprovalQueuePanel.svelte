<script lang="ts">
  import type { ApprovalQueue } from './approvals.svelte';
  import {
    declineReasonLimit,
    fulfilmentLabels,
    fulfilmentReasons,
    fulfilmentTones,
    needsReview,
    statusLabels,
    statusTones,
    type UserRequest
  } from './requests';

  let { queue, describeTarget }: {
    queue: ApprovalQueue;
    describeTarget: (request: UserRequest) => string;
  } = $props();

  /** The request whose decline form is open, and its draft reason. */
  let declining = $state('');
  let reason = $state('');

  function time(value: string) {
    return new Date(value).toLocaleString();
  }

  function openDecline(id: string) {
    declining = id;
    reason = '';
  }

  async function decline(event: SubmitEvent, id: string) {
    event.preventDefault();
    if (await queue.act('decline', id, reason)) declining = '';
  }
</script>

<section class="panel lower-panel" aria-labelledby="request-review-title">
  <header class="panel-head">
    <h2 id="request-review-title">Requests to review</h2>
    <button type="button" class="button secondary" disabled={queue.busy !== ''} onclick={() => queue.list()}>Reload review queue</button>
  </header>
  {#if queue.error}<p class="empty" role="alert">{queue.error}</p>{/if}
  {#if queue.notice}<p class="empty" role="status">{queue.notice}</p>{/if}
  {#if queue.items.length}
    <ul class="records" aria-label="Requests awaiting review">
      {#each queue.items as request (request.id)}
        {@const target = describeTarget(request)}
        <li class="record release">
          <div>
            <div class="record-top">
              <strong>{target}</strong>
              <span class="pill" data-tone={statusTones[request.status]}>{statusLabels[request.status]}</span>
              {#if request.fulfilment}
                <span class="pill" data-tone={fulfilmentTones[request.fulfilment.state]}>{fulfilmentLabels[request.fulfilment.state]}</span>
              {/if}
            </div>
            <p class="detail">
              Request {request.id} · requested by user {request.requestedBy}
              · {request.quotaUnits} season{request.quotaUnits === 1 ? '' : 's'}{request.ignoreQuota ? ' (not counted against quota)' : ''}
              · <time datetime={request.createdAt}>{time(request.createdAt)}</time>
            </p>
            {#if request.fulfilment?.reason}<p class="detail">{fulfilmentReasons[request.fulfilment.reason]}</p>{/if}
            {#if request.decidedAt}
              <p class="detail">Decided by user {request.decidedBy} · <time datetime={request.decidedAt}>{time(request.decidedAt)}</time></p>
            {/if}
            {#if request.status === 'declined' && request.declineReason}<p class="detail">Reason: {request.declineReason}</p>{/if}
            {#if request.withdrawnAt}<p class="detail">Withdrawn <time datetime={request.withdrawnAt}>{time(request.withdrawnAt)}</time></p>{/if}
            {#if declining === request.id && request.status === 'pending'}
              <form class="lookup decline-form" aria-label={`Decline request ${request.id}`} onsubmit={(event) => decline(event, request.id)}>
                <label for="decline-reason-{request.id}">Reason shown to the requester (optional)</label>
                <textarea id="decline-reason-{request.id}" bind:value={reason} maxlength={declineReasonLimit} rows="2"
                  aria-describedby="decline-reason-{request.id}-hint"></textarea>
                <small id="decline-reason-{request.id}-hint" class="field-hint">{reason.trim().length} of {declineReasonLimit} characters.</small>
                <div class="field-row">
                  <button class="button primary" disabled={queue.busy !== ''}>
                    {queue.busy === `decline:${request.id}` ? 'Declining…' : 'Confirm decline'}
                  </button>
                  <button type="button" class="button secondary" disabled={queue.busy !== ''} onclick={() => (declining = '')}>Cancel</button>
                </div>
              </form>
            {/if}
          </div>
          {#if needsReview(request)}
            <div class="request-actions">
              {#if queue.access.review && request.status === 'pending'}
                <button type="button" class="button primary" disabled={queue.busy !== ''}
                  aria-label={`Approve request ${request.id}`} onclick={() => queue.act('approve', request.id)}>
                  {queue.busy === `approve:${request.id}` ? 'Approving…' : 'Approve'}
                </button>
                {#if declining !== request.id}
                  <button type="button" class="button secondary" disabled={queue.busy !== ''}
                    aria-label={`Decline request ${request.id}`} onclick={() => openDecline(request.id)}>Decline</button>
                {/if}
              {:else if queue.access.retry && request.status === 'approved'}
                <button type="button" class="button primary" disabled={queue.busy !== ''}
                  aria-label={`Retry fulfilment of request ${request.id}`} onclick={() => queue.act('retry', request.id)}>
                  {queue.busy === `retry:${request.id}` ? 'Retrying…' : 'Retry fulfilment'}
                </button>
              {/if}
            </div>
          {/if}
        </li>
      {/each}
    </ul>
  {:else if queue.loaded}
    <p class="empty">No requests need review.</p>
  {:else if queue.busy === 'list'}
    <p class="empty" role="status">Loading requests to review…</p>
  {/if}
  {#if queue.nextCursor}
    <div class="empty">
      <button type="button" class="button secondary" disabled={queue.busy !== ''}
        onclick={() => queue.nextCursor && queue.list(queue.nextCursor)}>Load more requests to review</button>
    </div>
  {/if}
</section>

<style>
  .lower-panel { margin-top: 20px; }
  .request-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; }
  .decline-form { margin-top: 8px; display: grid; gap: 6px; }
  textarea { width: 100%; font: inherit; }
</style>
