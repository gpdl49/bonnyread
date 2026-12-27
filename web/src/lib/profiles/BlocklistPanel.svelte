<script lang="ts">
  import type { Profiles } from './profiles.svelte';

  let { profiles, allowed }: { profiles: Profiles; allowed: (permission: string) => boolean } = $props();
  const busy = $derived(Boolean(profiles.busy));

  function time(value?: string) {
    return value ? new Date(value).toLocaleString() : '—';
  }

  function inThirtyDays() {
    return new Date(Date.now() + 30 * 24 * 3600 * 1000).toISOString();
  }
</script>

<section id="blocklist" class="panel" aria-labelledby="blocklist-title">
  <header class="panel-head">
    <h2 id="blocklist-title">Blocklist</h2>
    {#if profiles.blocklist.length}<span class="count">{profiles.blocklist.length} blocked</span>{/if}
  </header>
  {#if profiles.blocklistState === 'unavailable'}
    <p class="empty" role="status">The blocklist is not available on this server yet.</p>
  {:else if profiles.blocklist.length}
    <ul class="records">
      {#each profiles.blocklist as entry (entry.id)}
        <li class="record blocklisted">
          <div>
            <div class="record-top">
              <span class="pill" data-tone="warn">Blocklisted</span>
              <span class="subtle">{entry.protocol === 'torrent' ? 'Torrent' : 'Usenet'}</span>
            </div>
            <strong>{entry.title}</strong>
            <dl class="facts">
              <dt>Reason</dt><dd><code>{entry.reason}</code></dd>
              <dt>Added</dt><dd>{time(entry.createdAt)}</dd>
              <dt>Expires</dt><dd>{entry.expiresAt ? time(entry.expiresAt) : 'Permanent'}</dd>
              {#if entry.infoHash}<dt>Info hash</dt><dd><code>{entry.infoHash}</code></dd>{/if}
            </dl>
          </div>
          {#if allowed('activity:delete')}
            {#if entry.expiresAt}
              <button class="button secondary" type="button" disabled={busy} onclick={() => profiles.setBlocklistExpiry(entry, null)}>
                Make permanent<span class="visually-hidden"> {entry.title}</span>
              </button>
            {:else}
              <button class="button secondary" type="button" disabled={busy} onclick={() => profiles.setBlocklistExpiry(entry, inThirtyDays())}>
                Expire in 30 days<span class="visually-hidden"> {entry.title}</span>
              </button>
            {/if}
            <button class="button secondary" type="button" disabled={busy} onclick={() => profiles.removeBlocklisted(entry)}>
              Remove<span class="visually-hidden"> {entry.title}</span>
            </button>
          {/if}
        </li>
      {/each}
    </ul>
  {:else}
    <p class="empty">No blocklisted releases.</p>
  {/if}
</section>
