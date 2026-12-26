<script lang="ts">
  import type { Schema } from '$lib/api';
  import { plexPinToken } from './mediaServer';
  import type { SignIn } from './security.svelte';

  let { servers, signIn }: { servers: Schema['MediaServerSummary'][]; signIn: SignIn } = $props();
  let open = $state('');
  let username = $state('');
  let password = $state('');

  function plex(server: Schema['MediaServerSummary']) {
    // Open the popup in the click handler so popup blockers allow it.
    const popup = window.open('about:blank', 'bonnyread-plex', 'popup,width=600,height=700');
    if (!popup) {
      signIn.error = 'Allow pop-ups for this site to sign in with Plex.';
      return;
    }
    void signIn.mediaServer(server.id, async () => ({ plexToken: await plexPinToken(popup) }));
  }

  function submit(event: SubmitEvent, server: Schema['MediaServerSummary']) {
    event.preventDefault();
    const body = { username: username.trim(), password };
    password = '';
    void signIn.mediaServer(server.id, body);
  }
</script>

{#if servers.length}
  <div class="sso-buttons" aria-label="Media-server sign-in">
    {#each servers as server (server.id)}
      {#if server.kind === 'plex'}
        <button class="button secondary" type="button" disabled={signIn.busy} onclick={() => plex(server)}>
          Sign in with Plex ({server.name})
        </button>
      {:else if open === server.id}
        <form class="media-form" aria-label={`Sign in with ${server.name}`} onsubmit={(event) => submit(event, server)}>
          <label for={`media-user-${server.id}`}>{server.name} username</label>
          <input id={`media-user-${server.id}`} bind:value={username} autocomplete="username" maxlength="256" required disabled={signIn.busy} />
          <label for={`media-password-${server.id}`}>{server.name} password</label>
          <input id={`media-password-${server.id}`} type="password" bind:value={password} autocomplete="current-password"
            maxlength="1024" disabled={signIn.busy} />
          <button class="button primary" disabled={signIn.busy}>{signIn.busy ? 'Signing in…' : `Sign in with ${server.name}`}</button>
          <button class="button secondary" type="button" disabled={signIn.busy} onclick={() => { open = ''; password = ''; }}>Cancel</button>
        </form>
      {:else}
        <button class="button secondary" type="button" disabled={signIn.busy} onclick={() => { open = server.id; username = ''; password = ''; }}>
          Sign in with {server.kind === 'jellyfin' ? 'Jellyfin' : 'Emby'} ({server.name})
        </button>
      {/if}
    {/each}
  </div>
{/if}

<style>
  .media-form { display: grid; gap: 6px; margin-top: 0; }
  .media-form button { width: 100%; }
</style>
