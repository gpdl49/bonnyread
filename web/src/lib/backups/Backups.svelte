<script lang="ts">
  import { base } from '$app/paths';
  import { onMount } from 'svelte';
  import { APIError, createAPI, describe, read, request, type Schema } from '$lib/api';

  const api = createAPI(base);
  const labels = {
    manual: 'Manual backup',
    scheduled: 'Scheduled backup',
    pre_migration: 'Pre-migration backup',
    export: 'Logical export'
  } satisfies Record<Schema['BackupArchive']['kind'], string>;

  let entries = $state<Schema['BackupArchive'][]>([]);
  let sanitised = $state(false);
  let confirmSanitised = $state(false);
  let files = $state<FileList>();
  let selected = $state<{ archive: Schema['BackupArchive']; action: 'delete' | 'restore' }>();
  let restorePassphrase = $state('');
  let busy = $state(false);
  let error = $state('');
  let status = $state('');
  let settings = $state<Schema['BackupSettings']>();
  let stopped = false;
  let poll: ReturnType<typeof setTimeout> | undefined;

  async function refresh() {
    entries = (await read(api.GET('/api/v1/backups'))).archives;
  }

  async function loadSettings() {
    settings = await read(api.GET('/api/v1/settings/backup'));
  }

  async function acknowledge(externalBackupAcknowledged: boolean) {
    await perform(async () => {
      settings = await read(api.PUT('/api/v1/settings/backup', { body: { externalBackupAcknowledged } }));
      status = 'Backup settings saved.';
      busy = false;
    });
    // A failed save leaves the checkbox out of step with the server.
    if (error) await loadSettings().catch(() => {});
  }

  onMount(() => {
    void refresh().catch((cause: unknown) => { error = describe(cause); });
    void loadSettings().catch((cause: unknown) => { error = describe(cause); });
    return () => {
      stopped = true;
      clearTimeout(poll);
    };
  });

  async function perform(action: () => Promise<void>) {
    busy = true;
    error = '';
    status = '';
    try {
      await action();
    } catch (cause) {
      error = describe(cause);
      busy = false;
    }
  }

  function track(job: Schema['BackupJob'], action: 'Backup' | 'Export' | 'Import') {
    status = `${action} queued.`;
    async function check() {
      try {
        const current = await read(api.GET('/api/v1/backup-jobs/{backupJobId}', { params: { path: { backupJobId: job.id } } }));
        if (stopped) return;
        if (current.state === 'queued' || current.state === 'running') {
          poll = setTimeout(() => { void check(); }, 500);
          return;
        }
        if (current.state !== 'succeeded') throw new Error(current.detail || `${action} failed.`);
        await refresh();
        status = action === 'Import' ? 'Import staged. Restart Bonnyread to apply it.' : `${action} complete.`;
        busy = false;
      } catch (cause) {
        if (!stopped) {
          error = describe(cause);
          status = '';
          busy = false;
        }
      }
    }
    poll = setTimeout(() => { void check(); }, 500);
  }

  async function upload() {
    const archive = files?.[0];
    if (!archive) return;
    await perform(async () => {
      const response = await fetch(`${base}/api/v1/backups/import?confirmSanitised=${confirmSanitised}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/octet-stream' },
        body: archive
      });
      if (!response.ok) throw new APIError(response.status, await response.json() as Schema['Problem']);
      track(await response.json() as Schema['BackupJob'], 'Import');
    });
  }

  async function confirm() {
    if (!selected) return;
    const { action, archive } = selected;
    const params = { path: { backupName: archive.name } };
    await perform(async () => {
      if (action === 'restore') {
        await request(api.POST('/api/v1/backups/{backupName}/restore', {
          params, body: restorePassphrase ? { passphrase: restorePassphrase } : {}
        }));
        status = 'Restore staged. Restart Bonnyread to apply it.';
      } else {
        await request(api.DELETE('/api/v1/backups/{backupName}', { params }));
        await refresh();
        status = 'Archive deleted.';
      }
      cancelSelection();
      busy = false;
    });
  }

  function cancelSelection() {
    restorePassphrase = '';
    selected = undefined;
  }
</script>

<section id="backups" class="panel" aria-labelledby="backups-title">
  <div class="panel-head">
    <h2 id="backups-title">Backups</h2>
    <button class="button secondary" disabled={busy} onclick={() => perform(async () => {
      track(await read(api.POST('/api/v1/backups')), 'Backup');
    })}>Create backup</button>
  </div>
  {#if entries.length}
    <ul class="records">
      {#each entries as archive (archive.name)}
        <li class="record">
          <div class="archive">
            <strong>{archive.sanitised ? 'Sanitised export · credentials must be re-entered' : labels[archive.kind]}</strong>
            <span class="subtle">{archive.name}</span>
            <span class="subtle">{new Date(archive.createdAt).toLocaleString()}{archive.encrypted ? ' · Encrypted' : ''}</span>
          </div>
          <div class="archive-actions">
            <a class="button secondary" href={`${base}/api/v1/backups/${encodeURIComponent(archive.name)}`} download>Download</a>
            {#if archive.kind !== 'export' && !archive.legacyRaw}
              <button class="button secondary" disabled={busy} onclick={() => {
                cancelSelection();
                selected = { archive, action: 'restore' };
              }}>Stage restore</button>
            {/if}
            <button class="button secondary" disabled={busy} onclick={() => {
              cancelSelection();
              selected = { archive, action: 'delete' };
            }}>Delete</button>
          </div>
        </li>
      {/each}
    </ul>
  {:else}
    <p class="empty">No backup archives yet.</p>
  {/if}

  {#if selected}
    <div class="backup-controls">
      <strong>{selected.action === 'restore' ? 'Stage restore' : 'Delete archive'}</strong>
      <p>{selected.archive.name}</p>
      {#if selected.action === 'restore'}
        <p>Restart Bonnyread to replace the current catalog with this backup.</p>
        {#if selected.archive.encrypted}
          <label>Archive passphrase <input type="password" autocomplete="off" bind:value={restorePassphrase} /></label>
          <small class="subtle">Leave blank to use the configured passphrase.</small>
        {/if}
      {/if}
      <div class="archive-actions">
        <button class="button secondary" disabled={busy} onclick={cancelSelection}>Cancel</button>
        <button class="button secondary" disabled={busy} onclick={confirm}>Confirm {selected.action}</button>
      </div>
    </div>
  {/if}

  {#if settings?.externalBackupRequired}
    <div class="backup-controls">
      <label><input type="checkbox" checked={settings.externalBackupAcknowledged} disabled={busy} onchange={(event) => {
        void acknowledge(event.currentTarget.checked);
      }} /> External backups are configured for PostgreSQL</label>
      <p class="subtle">Bonnyread does not back up PostgreSQL. Confirm only after point-in-time recovery, pg_dump or your operator's backups are in place.</p>
    </div>
  {/if}

  <div class="backup-controls">
    <label><input type="checkbox" bind:checked={sanitised} /> Sanitised export · credentials must be re-entered</label>
    <button class="button secondary" disabled={busy} onclick={() => perform(async () => {
      track(await read(api.POST('/api/v1/backups/export', { body: { sanitised } })), 'Export');
    })}>Start export</button>
  </div>
  <div class="backup-controls">
    <label>Logical export archive <input type="file" accept=".zst,.age" bind:files /></label>
    <label><input type="checkbox" bind:checked={confirmSanitised} /> I will re-enter credentials after a sanitised import</label>
    <p class="subtle">Import replaces the catalog on restart. For an encrypted export, configure its passphrase on the server before uploading.</p>
    <button class="button secondary" disabled={busy || !files?.length} onclick={upload}>Stage import</button>
  </div>
  {#if error}<p role="alert">{error}</p>{/if}
  {#if status}<p role="status">{status}</p>{/if}
</section>

<style>
  .archive, .backup-controls { display: grid; gap: 0.45rem; min-width: 0; overflow-wrap: anywhere; }
  .backup-controls { margin-block: 1rem; justify-items: start; }
  .backup-controls p { margin: 0; }
  .archive-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 0.5rem; }
  .record { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 0.75rem; }
  input[type='file'] { max-width: 100%; }
</style>
