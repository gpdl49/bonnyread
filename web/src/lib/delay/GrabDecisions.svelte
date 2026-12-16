<script lang="ts">
  import { APIError, createAPI, describe, read, type Schema } from '$lib/api';
  import './delay.css';

  /**
   * Automatic grab explanation for one movie (EVL-097, EVL-100): the held
   * releases with their due times and the latest decision per release.
   * `refresh` is any value that changes when the dashboard reloads.
   */
  let { base, itemId, refresh }: { base: string; itemId: string; refresh: unknown } = $props();

  // svelte-ignore state_referenced_locally
  const api = createAPI(base);
  let holds = $state<Schema['GrabHold'][]>([]);
  let decisions = $state<Schema['GrabDecision'][]>([]);
  let error = $state('');
  let hidden = $state(false);
  let sequence = 0;

  const verdicts: Record<Schema['GrabDecision']['verdict'], { label: string; tone: string }> = {
    grabbed: { label: 'Grabbed', tone: 'good' },
    held: { label: 'Held', tone: 'neutral' },
    fallback: { label: 'Fallback', tone: 'neutral' },
    rejected: { label: 'Rejected', tone: 'warn' }
  };
  const sources: Record<Schema['GrabDecision']['source'], string> = {
    rss: 'RSS', automatic: 'Automatic search', resolve: 'Hold came due'
  };

  function time(value: string) {
    return new Date(value).toLocaleString();
  }

  async function load(id: string) {
    const current = ++sequence;
    try {
      const data = await read(api.GET('/api/v1/items/{itemId}/grab-decisions', { params: { path: { itemId: id } } }));
      if (current !== sequence) return;
      holds = data.holds;
      decisions = data.decisions;
      error = '';
    } catch (cause) {
      if (current !== sequence) return;
      if (cause instanceof APIError && [401, 403, 404, 501].includes(cause.status)) hidden = true;
      else error = describe(cause);
    }
  }

  $effect(() => {
    void refresh;
    void load(itemId);
  });
</script>

{#if !hidden}
  <section id="automatic-grabs" class="panel" aria-labelledby="automatic-grabs-title">
    <header class="panel-head">
      <h2 id="automatic-grabs-title">Automatic grabs</h2>
      <span class="count">RSS &amp; automatic search</span>
    </header>
    {#if error}<p class="inline-error" role="alert">{error}</p>{/if}
    {#if holds.length || decisions.length}
      <div class="panel-body">
        {#if holds.length}
          <h3>Held</h3>
          <ul class="grab-list" aria-label="Held releases">
            {#each holds as hold (hold.releaseId)}
              <li>
                <div class="title">{hold.title}</div>
                <span class="subtle">
                  {hold.reason === 'delay' ? `Delayed until ${time(hold.dueAt)}` : `Fallback until ${time(hold.expiresAt ?? hold.dueAt)}`}
                  · {hold.protocol === 'torrent' ? 'Torrent' : 'Usenet'}
                </span>
              </li>
            {/each}
          </ul>
        {/if}
        {#if decisions.length}
          <h3>Decisions</h3>
          <ul class="grab-list" aria-label="Grab decisions">
            {#each decisions as decision (decision.id)}
              <li>
                <div class="record-top">
                  <span class="pill" data-tone={verdicts[decision.verdict].tone}>{verdicts[decision.verdict].label}</span>
                  <span class="title">{decision.title}</span>
                </div>
                <span class="subtle">
                  {sources[decision.source]} · {decision.quality} · score {decision.score} · {time(decision.createdAt)}
                  {#if decision.verdict === 'held' && decision.until} · until {time(decision.until)}{/if}
                </span>
                {#if decision.codes.length}
                  <div class="codes" aria-label="Reason codes">{#each decision.codes as code (code)}<code>{code}</code>{/each}</div>
                {/if}
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    {:else if !error}
      <p class="empty">No automatic grab decisions yet.</p>
    {/if}
  </section>
{/if}
