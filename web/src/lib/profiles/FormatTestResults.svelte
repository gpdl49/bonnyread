<script lang="ts">
  import type { Schema } from '$lib/api';
  import { conditionLabel, type ConditionType } from './labels';

  let { test }: { test: { result?: Schema['ProfileFormatTest']; error?: string } } = $props();

  function verdict(result: Schema['ProfileFormatTestResult']) {
    if (result.passed === undefined) return result.matched ? 'Matches' : 'No match';
    return result.passed ? 'Pass' : 'Fail';
  }
</script>

{#if test.error}
  <p class="inline-error" role="alert">{test.error}</p>
{:else if test.result}
  {@const result = test.result}
  <div class="format-test" aria-live="polite">
    {#if result.compileError}
      <p class="inline-error" role="alert">The format does not compile: {result.compileError}</p>
    {:else if !result.results.length}
      <p class="empty" role="status">No tests for the {result.domain} domain.</p>
    {:else}
      <p role="status">{result.passed} passed, {result.failed} failed ({result.domain}).</p>
      <ul class="records">
        {#each result.results as entry, index (index)}
          <li class="record" data-test-result={verdict(entry)}>
            <div class="record-top">
              <code>{entry.title}</code>
              <span class="pill">{verdict(entry)}</span>
              {#if entry.outcome === 'unknown'}<span class="pill">Undetermined</span>{/if}
            </div>
            {#if entry.description}<p class="detail">{entry.description}</p>{/if}
            {#if entry.parseError}<p class="subtle">The parser rejected this title; only the title itself was evaluated.</p>{/if}
            <ul class="condition-list">
              {#each entry.conditions as condition, c (c)}
                <li>
                  <strong>{condition.name}</strong> · {conditionLabel(condition.type as ConditionType)}:
                  {condition.outcome}{#if condition.negate} (negated){/if}{#if condition.required} (required){/if}
                  {#if condition.value}<code>{condition.value}</code>{/if}
                  {#if condition.reason}<span class="subtle">{condition.reason}</span>{/if}
                </li>
              {/each}
            </ul>
          </li>
        {/each}
      </ul>
    {/if}
  </div>
{/if}
