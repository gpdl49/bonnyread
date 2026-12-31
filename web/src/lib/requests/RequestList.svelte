<script lang="ts">
  import type { RequestBook } from './requests.svelte';
  import {
    activeStatuses,
    fulfilmentLabels,
    fulfilmentReasons,
    fulfilmentTones,
    statusLabels,
    statusTones,
    unitsLabel,
    type UserRequest
  } from './requests';

  let { book, items, label, describeTarget, highlight = [] }: {
    book: RequestBook;
    items: UserRequest[];
    label: string;
    describeTarget: (request: UserRequest) => string;
    highlight?: readonly string[];
  } = $props();

  function time(value: string) {
    return new Date(value).toLocaleString();
  }

</script>

<ul class="records" aria-label={label}>
  {#each items as request (request.id)}
    <li class="record release" data-highlight={highlight.includes(request.id) ? 'true' : undefined}>
      <div>
        <div class="record-top">
          <strong>{describeTarget(request)}</strong>
          <span class="pill" data-tone={statusTones[request.status]}>{statusLabels[request.status]}</span>
          {#if request.fulfilment}
            <span class="pill" data-tone={fulfilmentTones[request.fulfilment.state]}>{fulfilmentLabels[request.fulfilment.state]}</span>
          {/if}
        </div>
        <p class="detail">
          Request {request.id} · {unitsLabel(request)}{request.ignoreQuota ? ' (not counted against quota)' : ''}
          · requested <time datetime={request.createdAt}>{time(request.createdAt)}</time>
        </p>
        {#if request.searchOnFulfil}<p class="detail">{request.mediaKind === 'movie' ? 'Searches for the movie when fulfilled.' : 'Searches aired regular episodes when fulfilled and downloads matching releases.'}</p>{/if}
        {#if request.fulfilment?.reason}<p class="detail">{fulfilmentReasons[request.fulfilment.reason]}</p>{/if}
        {#if request.fulfilledAt}<p class="detail">Fulfilled <time datetime={request.fulfilledAt}>{time(request.fulfilledAt)}</time></p>{/if}
        {#if request.status === 'withdrawn' && request.withdrawalReason}<p class="detail">{request.withdrawalReason}</p>{/if}
        {#if request.status === 'declined' && request.declineReason}<p class="detail">Reason: {request.declineReason}</p>{/if}
        {#if request.withdrawnAt}<p class="detail">Withdrawn <time datetime={request.withdrawnAt}>{time(request.withdrawnAt)}</time></p>{/if}
        {#if highlight.includes(request.id)}<p class="detail">Overlaps the seasons you selected.</p>{/if}
      </div>
      <div class="request-actions">
        {#if book.access.refresh}
          <button type="button" class="button secondary" disabled={book.busy !== ''}
            aria-label={`Refresh status of request ${request.id}`} onclick={() => book.refresh(request.id)}>Refresh</button>
        {/if}
        {#if book.access.withdraw && activeStatuses.has(request.status)}
          <button type="button" class="button secondary" disabled={book.busy !== ''}
            aria-label={`Withdraw request ${request.id}`} onclick={() => book.withdraw(request.id)}>
            {book.busy === `withdraw:${request.id}` ? 'Withdrawing…' : 'Withdraw'}
          </button>
        {/if}
      </div>
    </li>
  {/each}
</ul>

<style>
  .request-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; }
  li[data-highlight] { box-shadow: inset 3px 0 0 #e7a35d; }
</style>
