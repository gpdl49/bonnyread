<script lang="ts">
  import { base } from '$app/paths';
  import { createAPI, describe, read, type Schema } from '$lib/api';

  let { rootId, path, disabled = false, onreport, onsaved }: {
    rootId: string;
    path: string;
    disabled?: boolean;
    /** Replaces the panel's notice and error banners. */
    onreport: (message: { notice?: string; error?: string }) => void;
    onsaved: () => Promise<void>;
  } = $props();

  const api = createAPI(base);
  const HOUR = 3600;
  const MINUTE = 60;
  let open = $state(false);
  let busy = $state(false);
  let tag = '';
  let current: Schema['RootFolderScanSettings'] | undefined;
  let watch = $state(true);
  let hours = $state<number | null>(null);
  let minutes = $state<number | null>(null);
  const id = $derived(`scan-settings-${rootId}`);

  /** Seconds shown in the given unit, rounded to two decimals. */
  const shown = (seconds: number, unit: number) => Math.round((seconds / unit) * 100) / 100;

  /** Converts the entered value back to seconds, keeping the stored value when the rounded display was not changed. */
  function seconds(value: number | null, unit: number, stored: number, label: string) {
    if (value === null || !Number.isFinite(value)) throw new Error(`Enter ${label}.`);
    return value === shown(stored, unit) ? stored : Math.round(value * unit);
  }

  async function run(work: () => Promise<void>) {
    if (busy) return;
    busy = true;
    onreport({});
    try { await work(); }
    catch (cause) { onreport({ error: describe(cause) }); }
    finally { busy = false; }
  }

  function toggle() {
    if (open) {
      open = false;
      return;
    }
    void run(async () => {
      const result = await api.GET('/api/v1/root-folders/{rootId}', { params: { path: { rootId } } });
      const folder = await read(Promise.resolve(result));
      const etag = result.response.headers.get('ETag');
      if (!etag) throw new Error('The server did not return a root folder revision.');
      tag = etag;
      current = folder.scan;
      watch = folder.scan.watch;
      hours = shown(folder.scan.fullIntervalSeconds, HOUR);
      minutes = shown(folder.scan.lightIntervalSeconds, MINUTE);
      open = true;
    });
  }

  function save() {
    void run(async () => {
      if (!current) return;
      const scan = {
        watch,
        fullIntervalSeconds: seconds(hours, HOUR, current.fullIntervalSeconds, 'the hours between full scans'),
        lightIntervalSeconds: seconds(minutes, MINUTE, current.lightIntervalSeconds, 'the minutes between light passes')
      };
      const result = await api.PUT('/api/v1/root-folders/{rootId}', {
        params: { path: { rootId }, header: { 'If-Match': tag } },
        body: { scan }
      });
      await read(Promise.resolve(result));
      open = false;
      onreport({ notice: `Scan settings for ${path} saved.` });
      await onsaved();
    });
  }
</script>

<button class="button secondary" type="button" disabled={disabled || busy}
  aria-expanded={open} aria-controls={open ? id : undefined}
  aria-label={`${busy && !open ? 'Loading…' : 'Scan settings'} for ${path}`} onclick={toggle}>
  {busy && !open ? 'Loading…' : 'Scan settings'}
</button>
{#if open}
  <form {id} class="scan-settings" onsubmit={(event) => { event.preventDefault(); save(); }}>
    <label class="check">
      <input type="checkbox" bind:checked={watch} />
      Watch for changes
    </label>
    <div class="intervals">
      <div>
        <label for={`${id}-full`}>Full scan every (hours)</label>
        <input id={`${id}-full`} type="number" min="1" max="720" step="any" required bind:value={hours} />
      </div>
      <div>
        <label for={`${id}-light`}>Light pass every (minutes)</label>
        <input id={`${id}-light`} type="number" min="5" max="43200" step="any" required bind:value={minutes} />
      </div>
    </div>
    <p class="detail">Scheduled scans run whether or not the watcher is on. A light pass only checks catalogued files and cannot be less frequent than the full scan.</p>
    <div class="form-actions">
      <button class="button primary" disabled={busy}>{busy ? 'Saving…' : 'Save scan settings'}</button>
      <button class="button secondary" type="button" disabled={busy} onclick={() => { open = false; }}>Cancel</button>
    </div>
  </form>
{/if}

<style>
  .scan-settings { flex-basis: 100%; display: grid; gap: 10px; margin-top: 4px; padding-top: 12px; border-top: 1px dashed var(--line); }
  .scan-settings label { margin: 0 0 6px; }
  .check { display: flex; align-items: center; gap: 8px; }
  .check input { width: 18px; height: 18px; min-height: 0; margin: 0; }
  .intervals { display: grid; grid-template-columns: repeat(auto-fit, minmax(11rem, 1fr)); gap: 10px; }
  .detail { margin: 0; }
  .form-actions { display: flex; flex-wrap: wrap; gap: 8px; }
</style>
