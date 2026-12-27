<script lang="ts">
  import type { Schema } from '$lib/api';

  let { download, busy, onfail, onremove, onignore }: {
    download: Schema['Download'];
    busy: boolean;
    onfail: (options: { blocklist: boolean; search: boolean }) => void;
    onremove: (options: { deleteData: boolean }) => void;
    onignore: () => void;
  } = $props();

  let blocklist = $state(true);
  let search = $state(false);
  let deleteData = $state(false);
</script>

<details>
  <summary>Actions</summary>
  <div>
    <button class="button secondary" disabled={busy} onclick={() => onfail({ blocklist, search })}>Fail</button>
    <label><input type="checkbox" bind:checked={blocklist} /> Blocklist release</label>
    <label><input type="checkbox" bind:checked={search} /> Search again</label>
  </div>
  <div>
    <button class="button secondary" disabled={busy} onclick={() => onremove({ deleteData })}>Remove</button>
    <label><input type="checkbox" bind:checked={deleteData} /> Delete data</label>
  </div>
  <div>
    <button class="button secondary" disabled={busy} onclick={() => onignore()}>Ignore</button>
  </div>
</details>

<style>
  div {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.75rem;
    margin-top: 0.5rem;
  }
</style>
