<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { createAPI, describe, read, request, type Schema } from '$lib/api';
  import { can } from '$lib/security/permissions';

  type Source = Schema['MetadataSourceCredentials'];
  type Kind = 'api-key' | 'pin';
  type Outcome = Schema['MetadataCredentialTestOutcome'];

  let { principal }: { principal: Schema['Principal'] | undefined } = $props();
  const api = createAPI(base);
  const kindLabels: Record<Kind, string> = { 'api-key': 'override API key', pin: 'subscriber PIN' };

  let sources = $state<Source[]>();
  // Write-only form values, cleared after every save.
  let keys = $state<Record<string, string>>({});
  let pins = $state<Record<string, string>>({});
  let busy = $state(false);
  let error = $state('');
  let status = $state('');
  const update = $derived(can(principal, 'credential:update'));
  const remove = $derived(can(principal, 'credential:delete'));

  onMount(() => void run(load));

  async function load() {
    sources = (await read(api.GET('/api/v1/metadata/credentials'))).sources;
  }

  async function run(work: () => Promise<void>) {
    if (busy) return;
    busy = true;
    error = '';
    status = '';
    try { await work(); }
    catch (cause) { error = describe(cause); }
    finally { busy = false; }
  }

  async function save(source: Source, kind: Kind) {
    const values = kind === 'pin' ? pins : keys;
    const secret = values[source.source] ?? '';
    const path = kind === 'pin' ? '/api/v1/metadata/credentials/{source}/pin' : '/api/v1/metadata/credentials/{source}/api-key';
    try {
      await read(api.PUT(path, { params: { path: { source: source.source } }, body: { secret } }));
    } finally {
      values[source.source] = '';
    }
    await load();
    status = `${source.attribution.name} ${kindLabels[kind]} saved.`;
  }

  async function clear(source: Source, kind: Kind) {
    const path = kind === 'pin' ? '/api/v1/metadata/credentials/{source}/pin' : '/api/v1/metadata/credentials/{source}/api-key';
    await request(api.DELETE(path, { params: { path: { source: source.source } } }));
    await load();
    status = `${source.attribution.name} ${kindLabels[kind]} removed.`;
  }

  async function test(source: Source) {
    const result = await read(api.POST('/api/v1/metadata/credentials/{source}/test', { params: { path: { source: source.source } } }));
    await load();
    status = `${outcomeText(source.attribution.name, result.outcome)} Checked ${when(result.checkedAt)}.`;
  }

  function outcomeText(name: string, outcome: Outcome) {
    switch (outcome) {
      case 'ok': return `${name} accepted the key.`;
      case 'rejected': return `${name} rejected the key.`;
      case 'unreachable': return `Could not reach ${name}, so the key was not checked.`;
      default: return `${name} has no key to test.`;
    }
  }

  function when(at: string) {
    return new Date(at).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
  }

  function lastTest(source: Source) {
    if (!source.lastValidatedAt || source.validation === 'unknown') return 'Not tested';
    const verdict = source.validation === 'valid' ? 'Accepted' : 'Rejected';
    return `${verdict}, ${when(source.lastValidatedAt)}`;
  }

  function inUse(source: Source) {
    switch (source.origin) {
      case 'user': return 'Your API key';
      case 'project': return 'Project key (override)';
      default: return 'None. The source is disabled until you add an API key.';
    }
  }
</script>

<section id="metadata-credentials" class="panel" aria-labelledby="metadata-credentials-heading">
  <h2 id="metadata-credentials-heading">Metadata sources</h2>
  <p>Bonnyread uses the project's registered key for a source when this build includes one. Add your own key to override it. Keys and PINs are write-only.</p>
  {#if error}<p role="alert">{error}</p>{/if}
  {#if status}<p role="status">{status}</p>{/if}
  {#if sources}
    {#each sources as source (source.source)}
      <article aria-labelledby="metadata-{source.source}-heading">
        <h3 id="metadata-{source.source}-heading">{source.attribution.name}</h3>
        <dl>
          <dt>Key in use</dt>
          <dd>{inUse(source)}</dd>
          <dt>Project key</dt>
          <dd>{source.projectKey ? 'Included in this build' : 'Not included in this build'}</dd>
          <dt>Your API key</dt>
          <dd>{source.userKey ? 'Set' : 'Not set'}</dd>
          {#if source.pinSupported}
            <dt>Subscriber PIN</dt>
            <dd>{source.pin ? 'Set' : 'Not set'}</dd>
          {/if}
          <dt>Last test</dt>
          <dd>{lastTest(source)}</dd>
        </dl>
        <p class="attribution">{source.attribution.notice}
          <a href={source.attribution.url} rel="noopener noreferrer" target="_blank">{source.attribution.url.replace(/^https:\/\//, '')}</a></p>
        {#if update}
          <button type="button" disabled={busy} onclick={() => void run(() => test(source))}>Test {source.attribution.name} key</button>
          <form aria-label="{source.attribution.name} API key" onsubmit={(event) => { event.preventDefault(); void run(() => save(source, 'api-key')); }}>
            <label>{source.projectKey ? 'Override API key' : 'API key'}
              <input type="password" autocomplete="off" maxlength="1024" required bind:value={keys[source.source]} />
            </label>
            <button type="submit" disabled={busy}>Save {source.attribution.name} API key</button>
            {#if remove && source.userKey}
              <button type="button" disabled={busy} onclick={() => void run(() => clear(source, 'api-key'))}>Remove {source.attribution.name} API key</button>
            {/if}
          </form>
          {#if source.pinSupported}
            <form aria-label="{source.attribution.name} subscriber PIN" onsubmit={(event) => { event.preventDefault(); void run(() => save(source, 'pin')); }}>
              <label>Subscriber PIN
                <input type="password" autocomplete="off" maxlength="1024" required bind:value={pins[source.source]} />
              </label>
              <button type="submit" disabled={busy}>Save {source.attribution.name} PIN</button>
              {#if remove && source.pin}
                <button type="button" disabled={busy} onclick={() => void run(() => clear(source, 'pin'))}>Remove {source.attribution.name} PIN</button>
              {/if}
            </form>
          {/if}
        {/if}
      </article>
    {/each}
  {/if}
</section>

<style>
  article { margin-block: 1rem; }
  dl { display: grid; grid-template-columns: max-content 1fr; gap: .25rem 1rem; margin: 0; }
  dt { font-weight: 600; }
  dd { margin: 0; }
  form { display: flex; flex-wrap: wrap; align-items: end; gap: .75rem; margin-block: .75rem; }
  label { display: grid; gap: .25rem; }
  .attribution { font-size: .9em; }
</style>
