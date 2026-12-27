<script lang="ts">
  import type { Schema } from '$lib/api';
  import type { Profiles } from './profiles.svelte';
  import { conditionKind, conditionLabel } from './labels';
  import FormatTestResults from './FormatTestResults.svelte';

  let { profiles, allowed }: { profiles: Profiles; allowed: (permission: string) => boolean } = $props();
  const busy = $derived(Boolean(profiles.busy));
  const editing = $derived(Boolean(profiles.profileDraft || profiles.formatDraft));

  function argument(condition: Schema['CustomFormatCondition']) {
    switch (conditionKind(condition.type)) {
      case 'text': return (condition.patterns ?? []).join(' · ');
      case 'values': return (condition.values ?? []).join(', ');
      case 'range': return `${condition.min ?? '…'} to ${condition.max ?? '…'}`;
    }
  }
</script>

<section id="custom-formats" class="panel" aria-labelledby="custom-formats-title">
  <header class="panel-head">
    <h2 id="custom-formats-title">Custom formats</h2>
    {#if allowed('profile:create')}
      <button class="button primary" type="button" disabled={busy || editing} onclick={() => profiles.startCreateFormat()}>
        New custom format
      </button>
    {/if}
  </header>
  {#if profiles.formats.length}
    <ul class="records">
      {#each profiles.formats as format (format.id)}
        {@const key = `format:${format.id}`}
        <li class="record format" data-format={format.id}>
          <div class="record-top">
            <strong>{format.name}</strong>
            {#if format.includeInRename}<span class="pill">In file names</span>{/if}
            <span class="subtle">Version {format.version}</span>
          </div>
          {#if format.description}<p class="detail">{format.description}</p>{/if}
          <ul class="condition-list">
            {#each format.conditions as condition, index (index)}
              <li>
                <strong>{condition.name}</strong> · {conditionLabel(condition.type)}
                {#if argument(condition)}<code>{argument(condition)}</code>{/if}
                {#if condition.negate}<span class="pill">Negated</span>{/if}
                {#if condition.required}<span class="pill">Required</span>{/if}
              </li>
            {/each}
          </ul>
          {#if format.origin !== 'local'}
            <p class="subtle" data-origin={format.origin}>From a linked profile database{format.origin === 'detached' ? ' (removed upstream, kept as a detached copy)' : ''}. Change it under Profile databases.</p>
          {/if}
          <div class="profile-actions">
            {#if allowed('profile:update') && format.origin === 'local'}
              <button class="button secondary" type="button" disabled={busy || editing} onclick={() => profiles.startEditFormat(format)}>
                Edit<span class="visually-hidden"> {format.name}</span>
              </button>
            {/if}
            {#if format.origin !== 'local'}
              <button class="button secondary" type="button" disabled={busy} onclick={() => profiles.testFormat(format)}>
                Run tests<span class="visually-hidden"> of {format.name}</span>
              </button>
            {/if}
            {#if allowed('profile:delete') && format.origin === 'local'}
              {#if profiles.confirming === key}
                <span class="confirm-text">Delete {format.name}? Its scores are removed from every profile.</span>
                <button class="button danger" type="button" disabled={busy} onclick={() => profiles.deleteFormat(format)}>
                  Confirm delete<span class="visually-hidden"> {format.name}</span>
                </button>
                <button class="button secondary" type="button" onclick={() => profiles.cancelDelete()}>Keep format</button>
              {:else}
                <button class="button danger" type="button" disabled={busy} onclick={() => profiles.requestDelete(key)}>
                  Delete<span class="visually-hidden"> {format.name}</span>
                </button>
              {/if}
            {/if}
          </div>
          {#if profiles.formatTest?.key === key}<FormatTestResults test={profiles.formatTest} />{/if}
          {#if profiles.deleteError?.key === key}
            <p class="inline-error" role="alert">{profiles.deleteError.message}</p>
          {/if}
        </li>
      {/each}
    </ul>
  {:else}
    <p class="empty" role="status">{profiles.state === 'loading' ? 'Loading custom formats…' : 'No custom formats yet.'}</p>
  {/if}
</section>
