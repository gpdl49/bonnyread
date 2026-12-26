<script lang="ts">
  import type { Naming } from '$lib/naming.svelte';
  import { colonModeLabels, illegalModeLabels } from '$lib/naming-labels';

  let { naming }: { naming: Naming } = $props();
  const busy = $derived(Boolean(naming.busy));

  function time(value?: string) {
    return value ? new Date(value).toLocaleString() : '—';
  }
</script>

<section id="naming-schemes" class="panel" aria-labelledby="naming-schemes-title">
  <header class="panel-head">
    <h2 id="naming-schemes-title">Schemes</h2>
    <button class="button primary" disabled={busy} onclick={() => naming.startCreate()}>New scheme</button>
  </header>
  {#if naming.schemes.length}
    <ul class="records">
      {#each naming.schemes as scheme (scheme.id)}
        <li class="record scheme" data-scheme={scheme.id}>
          <div class="record-top">
            <strong>{scheme.name}</strong>
            {#if scheme.builtin}<span class="pill">Built-in · read-only</span>{/if}
            {#if scheme.id === naming.assignedId}<span class="pill" data-tone="good">Library root</span>{/if}
            {#if scheme.sourcePreset}
              <span class="pill">{scheme.sourcePreset.source === 'profile_database_preset' ? 'From a preset' : 'From Radarr'}</span>
            {/if}
            {#if !scheme.builtin}<span class="subtle">Version {scheme.version}</span>{/if}
          </div>
          <dl class="facts">
            <dt>Folder</dt><dd><code>{scheme.templates.containerFolder}</code></dd>
            <dt>File</dt><dd><code>{scheme.templates.file}</code></dd>
            <dt>Rename</dt><dd>{scheme.options.rename ? 'Rename files' : 'Keep release file names'}</dd>
            <dt>Colons</dt>
            <dd>{colonModeLabels[scheme.options.colonMode]}{#if scheme.options.colonMode === 'custom'}
              (<code>{scheme.options.colonCustom}</code>){/if}</dd>
            <dt>Illegal</dt><dd>{illegalModeLabels[scheme.options.illegalMode]}</dd>
            {#if scheme.sourcePreset}
              <dt>Source</dt>
              <dd>{#if scheme.sourcePreset.source === 'profile_database_preset'}
                Preset {scheme.sourcePreset.presetName} · applied {time(scheme.sourcePreset.capturedAt)}
              {:else}
                Radarr{scheme.sourcePreset.appVersion ? ` v${scheme.sourcePreset.appVersion}` : ''}{scheme.sourcePreset.originHost
                  ? ` · ${scheme.sourcePreset.originHost}` : ''} · captured {time(scheme.sourcePreset.capturedAt)}
              {/if}</dd>
            {/if}
          </dl>
          <div class="scheme-actions">
            {#if !scheme.builtin}
              <button class="button secondary" disabled={busy} onclick={() => naming.startEdit(scheme)}>
                Edit<span class="visually-hidden"> {scheme.name}</span>
              </button>
            {/if}
            <button class="button secondary" disabled={busy} onclick={() => naming.startCreate(scheme)}>
              Copy<span class="visually-hidden"> {scheme.name}</span>
            </button>
            {#if !scheme.builtin}
              {#if naming.confirmingDelete === scheme.id}
                <span class="confirm-text">Delete {scheme.name}? This cannot be undone.</span>
                <button class="button danger" disabled={busy} onclick={() => naming.confirmDelete(scheme)}>
                  Confirm delete<span class="visually-hidden"> {scheme.name}</span>
                </button>
                <button class="button secondary" onclick={() => naming.cancelDelete()}>Keep scheme</button>
              {:else}
                <button class="button danger" disabled={busy} onclick={() => naming.requestDelete(scheme.id)}>
                  Delete<span class="visually-hidden"> {scheme.name}</span>
                </button>
              {/if}
            {/if}
          </div>
          {#if naming.deleteError?.id === scheme.id}
            <p class="inline-error delete-error" role="alert">{naming.deleteError.message}</p>
          {/if}
        </li>
      {/each}
    </ul>
  {:else}
    <p class="empty" role="status">{naming.state === 'loading' ? 'Loading naming schemes…' : 'No naming schemes returned.'}</p>
  {/if}
</section>
