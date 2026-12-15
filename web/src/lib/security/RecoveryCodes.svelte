<script lang="ts">
  import { focusOnMount } from './security.svelte';

  let { codes, level, onDone }: { codes: string[]; level: 2 | 3 | 4; onDone: () => void } = $props();
</script>

<div class="recovery-codes">
  <svelte:element this={`h${level}`} tabindex="-1" {@attach focusOnMount}>
    Save these recovery codes now
  </svelte:element>
  <p>
    Each code signs you in once if you lose your authenticator. Store them somewhere safe:
    they will not be shown again.
  </p>
  <ol aria-label="Recovery codes">
    {#each codes as code (code)}<li><code>{code}</code></li>{/each}
  </ol>
  <button class="button primary" onclick={onDone}>I saved these codes</button>
</div>
