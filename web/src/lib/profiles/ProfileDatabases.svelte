<script lang="ts">
  import { onMount } from 'svelte';
  import { aggregateLabel, aggregates, ProfileDatabases, shown, type PendingResolution, type PendingWrite, type Resolution } from './pcd.svelte';
  import ProfileEntityEditor from './ProfileEntityEditor.svelte';
  import ProfileDatabaseGit from './ProfileDatabaseGit.svelte';
  import ProfileDatabaseDrafts from './ProfileDatabaseDrafts.svelte';
  import ProfileDatabaseLink from './ProfileDatabaseLink.svelte';
  import { shownRaw } from './entity-edit';

  type Scope = PendingResolution['scope'];

  let { base, allowed, unauthenticated }: {
    base: string;
    allowed: (permission: string) => boolean;
    unauthenticated: () => void;
  } = $props();

  // svelte-ignore state_referenced_locally
  const pcd = new ProfileDatabases(base, () => unauthenticated(), (permission) => allowed(permission));
  const busy = $derived(Boolean(pcd.busy));

  onMount(() => {
    void pcd.load();
  });

  const strategyText: Record<string, string> = {
    ask: 'Ask: conflicts wait for review',
    override: 'Override: your values win',
    align: 'Align: upstream wins'
  };

  function verb(resolution: Resolution) {
    return resolution === 'keep' ? 'Keep mine' : 'Take upstream';
  }

  function consequence(pending: PendingResolution) {
    const what = pending.paths.length === 1 ? `“${pending.paths[0]}”` : `${pending.paths.length} paths`;
    return pending.resolution === 'keep'
      ? `Your value stays in effect for ${what} and is rebased onto the current upstream value.`
      : `Your local value for ${what} is discarded and the current upstream value takes effect.`;
  }

  function isConfirming(scope: Scope, entityId: number, resolution: Resolution, paths: string[]) {
    const c = pcd.confirming;
    return Boolean(c && c.scope === scope && c.entityId === entityId && c.resolution === resolution &&
      c.paths.join('\n') === paths.join('\n'));
  }

  function toggleKind(kind: (typeof aggregates)[number], checked: boolean) {
    void pcd.setKinds(checked ? [...pcd.kinds, kind] : pcd.kinds.filter((k) => k !== kind));
  }

  const pendingPaths = $derived(pcd.entity ? pcd.entity.paths.filter((path) => path.state === 'pending' && path.local) : []);
  const localPaths = $derived(pcd.entity ? pcd.entity.paths.filter((path) => path.local) : []);
  const resetting = $derived(pcd.writing?.action === 'reset' ? pcd.writing : undefined);

  function isResetting(paths: string[] | undefined) {
    return Boolean(resetting && (resetting.paths?.join('\n') ?? '*') === (paths?.join('\n') ?? '*'));
  }

  function resetConsequence(pending: Extract<PendingWrite, { action: 'reset' }>) {
    const drafted = (path: string) => pending.raw.paths.get(path)?.draft;
    if (!pending.paths || pending.paths.length > 1) {
      const scope = pending.paths ?? [...pending.raw.paths].filter(([, entry]) => entry.draft).map(([path]) => path);
      const drafts = scope.filter((path) => drafted(path));
      const what = pending.paths ? `Your local values for ${pending.paths.length} paths are` : `Every local override of “${pending.entityName}” is`;
      return drafts.length
        ? `${what} deleted. ${drafts.map((path) => `“${path}”`).join(', ')} then take${drafts.length === 1 ? 's' : ''} the draft layer's value, not upstream; the other paths take the upstream value.`
        : `${what} deleted and the upstream values take effect again.`;
    }
    const [path = ''] = pending.paths;
    const draft = drafted(path);
    if (draft) {
      return `Your local value for “${path}” is deleted. This path has a${draft.state === 'pending' ? ' pending' : ''} draft patch, so the draft value ${shownRaw(draft.value)} takes effect, not the upstream value ${shownRaw(pending.raw.paths.get(path)?.upstream)}.`;
    }
    return `Your local value for “${path}” is deleted and the upstream value ${shownRaw(pending.raw.paths.get(path)?.upstream)} takes effect.`;
  }

  /** Exact JSON text of a provenance value when the response carried it, so large numbers are not shown rounded. */
  function exact(path: string, which: 'upstream' | 'effective', parsed: unknown) {
    const entry = pcd.entityRaw?.paths.get(path);
    return entry ? shownRaw(entry[which]) : shown(parsed);
  }
</script>

{#snippet confirmBox(pending: PendingResolution, label: string)}
  <div class="pcd-confirm" role="group" aria-label={`Confirm ${verb(pending.resolution).toLowerCase()} for ${label}`}>
    <p class="confirm-text">{consequence(pending)} Reviewed at revision {pending.revision}.</p>
    <button class="button" type="button" disabled={busy} onclick={() => pcd.resolve()}>
      Confirm {verb(pending.resolution).toLowerCase()}<span class="visually-hidden"> for {label}</span>
    </button>
    <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.cancelConfirm()}>Cancel</button>
  </div>
{/snippet}

{#snippet resetAction(paths: string[] | undefined, label: string, text: string, hidden: string)}
  <button class="button secondary" type="button" disabled={busy} aria-pressed={isResetting(paths)}
    onclick={() => pcd.confirmReset(paths, label)}>
    {text}<span class="visually-hidden"> {hidden}</span>
  </button>
{/snippet}

{#snippet resetConfirm(paths: string[] | undefined)}
  {#if resetting && isResetting(paths)}
    <div class="pcd-confirm" role="group" aria-label={`Confirm reset of ${resetting.label}`}>
      <p class="confirm-text">{resetConsequence(resetting)} Reviewed at revision {resetting.revision}.</p>
      <button class="button" type="button" disabled={busy} onclick={() => pcd.write()}>
        Confirm reset<span class="visually-hidden"> of {resetting.label}</span>
      </button>
      <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.cancelWrite()}>Cancel</button>
    </div>
  {/if}
{/snippet}

{#snippet actions(scope: Scope, entityId: number, entityName: string, revision: number, paths: string[], label: string)}
  {#if pcd.canResolve}
    <div class="profile-actions">
      {#each ['keep', 'take'] as const as resolution (resolution)}
        <button class="button secondary" type="button" disabled={busy}
          aria-pressed={isConfirming(scope, entityId, resolution, paths)}
          onclick={() => pcd.confirm({ entityId, entityName, revision, resolution, paths, scope })}>
          {verb(resolution)}<span class="visually-hidden"> for {label}</span>
        </button>
      {/each}
    </div>
    {#each ['keep', 'take'] as const as resolution (resolution)}
      {#if isConfirming(scope, entityId, resolution, paths) && pcd.confirming}
        {@render confirmBox(pcd.confirming, label)}
      {/if}
    {/each}
  {/if}
{/snippet}

<section id="profile-databases" class="panel" aria-labelledby="profile-databases-title">
  <header class="panel-head">
    <h2 id="profile-databases-title">Profile databases</h2>
    {#if pcd.databases.length}<span class="count">{pcd.databases.length} linked</span>{/if}
  </header>

  {#if pcd.state === 'unavailable'}
    <p class="empty" role="status">Profile databases are not available on this server yet.</p>
  {:else}
    {#if pcd.error}
      <p class="banner error" role="alert">{pcd.error}</p>
    {:else if pcd.notice}
      <p class="banner" role="status">{pcd.notice}</p>
    {/if}
    {#if pcd.stale}
      <p class="banner error" role="alert" data-stale>{pcd.stale.message}</p>
    {/if}

    {#if pcd.state === 'ready'}
      <ProfileDatabaseLink {pcd} />
    {/if}

    {#if pcd.state !== 'ready'}
      <p class="empty" role="status">Loading profile databases…</p>
    {:else if !pcd.databases.length}
      <p class="empty">No profile databases are linked.</p>
    {:else}
      <div class="pcd-grid">
        <nav aria-label="Linked profile databases">
          <ul class="records">
            {#each pcd.databases as database (database.id)}
              <li class="record">
                <button class="pcd-select" type="button" aria-current={database.id === pcd.selectedId ? 'true' : undefined}
                  disabled={busy} onclick={() => pcd.select(database.id)}>
                  <strong>{database.name}</strong>
                  <span class="subtle">{database.shortName} · {database.kind}</span>
                  {#if database.health !== 'ok'}<span class="pill" data-tone="warn">{database.health.replaceAll('_', ' ')}</span>{/if}
                </button>
                <dl class="facts">
                  <dt>Strategy</dt><dd>{strategyText[database.strategy]}</dd>
                  <dt>Entities</dt><dd>{database.entityCount}</dd>
                  <dt>Pending</dt>
                  <dd>{#if database.pendingConflicts}<span class="pill" data-tone="warn">{database.pendingConflicts} pending</span>{:else}None{/if}</dd>
                </dl>
              </li>
            {/each}
          </ul>
          {#if pcd.databasesCursor}
            <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.moreDatabases()}>More databases</button>
          {/if}
        </nav>

        {#if pcd.selected}
          {@const db = pcd.selected}
          <div class="pcd-detail">
            {#if db.kind !== 'local'}
              <ProfileDatabaseGit {pcd} {db} />
            {/if}
            <ProfileDatabaseDrafts {pcd} {db} />
            <section aria-labelledby="pcd-conflicts-title">
              <h3 id="pcd-conflicts-title">Pending conflicts in {db.name}</h3>
              {#if !pcd.canResolve && pcd.conflicts.length}
                <p class="subtle">You can review conflicts; resolving them needs the profile update permission.</p>
              {/if}
              {#if pcd.conflictGroups.length}
                <ul class="records">
                  {#each pcd.conflictGroups as group (group.entityId)}
                    {@const resolvable = group.items.filter((item) => item.layer === 'local').map((item) => item.path)}
                    <li class="record pcd-conflict-group" aria-label={`Conflicts for ${group.entityName}`}>
                      <div class="record-top">
                        <strong>{group.entityName}</strong>
                        <span class="subtle">{aggregateLabel(group.entityKind)} · revision {group.revision}</span>
                        <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.openEntity(group.entityId)}>
                          Review<span class="visually-hidden"> {group.entityName}</span>
                        </button>
                      </div>
                      <ul class="pcd-conflicts">
                        {#each group.items as item (item.patchId)}
                          {@const raw = pcd.conflictsRaw.get(item.patchId)}
                          <li>
                            <code>{item.path}</code>
                            {#if item.conflict}<span class="pill" data-tone="warn">{item.conflict.replaceAll('_', ' ')}</span>{/if}
                            {#if item.layer === 'draft'}<span class="pill">draft</span>{/if}
                            <dl class="facts pcd-values">
                              <dt>Was</dt><dd><code>{raw ? shownRaw(raw.base) : shown(item.base)}</code></dd>
                              <dt>Upstream now</dt><dd><code>{raw ? shownRaw(raw.pendingUpstream) : shown(item.pendingUpstream)}</code></dd>
                              <dt>Yours</dt><dd><code>{raw ? shownRaw(raw.value) : shown(item.value)}</code></dd>
                            </dl>
                            {#if item.layer === 'local'}
                              {@render actions('conflicts', group.entityId, group.entityName, group.revision, [item.path], `${group.entityName} ${item.path}`)}
                            {:else}
                              <p class="subtle">Draft-layer conflicts are resolved when drafts are published, which is not served yet.</p>
                            {/if}
                          </li>
                        {/each}
                      </ul>
                      {#if resolvable.length > 1}
                        <p class="subtle">All {resolvable.length} local conflicts of {group.entityName}:</p>
                        {@render actions('conflicts', group.entityId, group.entityName, group.revision, resolvable, `all of ${group.entityName}`)}
                      {/if}
                    </li>
                  {/each}
                </ul>
                {#if pcd.conflictsCursor}
                  <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.moreConflicts()}>More conflicts</button>
                {/if}
              {:else}
                <p class="empty">No pending conflicts.</p>
              {/if}
            </section>

            {#if pcd.entity || pcd.entityError}
              <section class="pcd-entity" aria-labelledby="pcd-entity-title">
                {#if pcd.entity}
                  {@const entity = pcd.entity}
                  <div class="record-top">
                    <h3 id="pcd-entity-title">{entity.name}</h3>
                    <span class="subtle">{aggregateLabel(entity.kind)} · revision {entity.revision} · {strategyText[entity.strategy]}</span>
                    <button class="button secondary" type="button" onclick={() => pcd.closeEntity()}>Close<span class="visually-hidden"> {entity.name}</span></button>
                  </div>
                  {#if pcd.canEdit}
                    {#if !pcd.editor}
                      <div class="profile-actions">
                        <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.startEdit()}>
                          Edit local values<span class="visually-hidden"> of {entity.name}</span>
                        </button>
                        {#if localPaths.length}
                          {@render resetAction(undefined, `every local override of ${entity.name}`, 'Reset all local overrides', `of ${entity.name}`)}
                        {/if}
                      </div>
                      {@render resetConfirm(undefined)}
                    {/if}
                  {:else}
                    <p class="subtle">You can review this entity; editing or resetting it needs the profile update permission.</p>
                  {/if}
                  {#if pcd.editor?.entityId === entity.id}
                    <ProfileEntityEditor {pcd} />
                  {:else}
                  {#if pendingPaths.length > 1}
                    {@render actions('entity', entity.id, entity.name, entity.revision, pendingPaths.map((p) => p.path), `every pending path of ${entity.name}`)}
                  {/if}
                  <table class="pcd-paths">
                    <caption class="visually-hidden">Provenance of {entity.name}</caption>
                    <thead><tr><th scope="col">Path</th><th scope="col">State</th><th scope="col">Upstream</th><th scope="col">Effective</th><th scope="col">Pending</th></tr></thead>
                    <tbody>
                      {#each entity.paths as path (path.path)}
                        <tr data-state={path.state}>
                          <th scope="row"><code>{path.path}</code></th>
                          <td><span class="pill" data-tone={path.state === 'pending' ? 'warn' : undefined}>{path.state}</span></td>
                          <td><code>{exact(path.path, 'upstream', path.upstream)}</code></td>
                          <td><code>{exact(path.path, 'effective', path.effective)}</code></td>
                          <td>
                            {#if path.state === 'pending' && path.local}
                              {@const local = pcd.entityRaw?.paths.get(path.path)?.local}
                              <span>upstream now <code>{local ? shownRaw(local.pendingUpstream) : shown(path.local.pendingUpstream)}</code>, was <code>{local ? shownRaw(local.base) : shown(path.local.base)}</code></span>
                              {@render actions('entity', entity.id, entity.name, entity.revision, [path.path], `${entity.name} ${path.path}`)}
                            {:else if path.state === 'pending'}
                              <span class="subtle">Draft conflict</span>
                            {:else}—{/if}
                            {#if pcd.canEdit && path.local && path.state !== 'pending'}
                              <div class="profile-actions">{@render resetAction([path.path], `${entity.name} ${path.path}`, 'Reset', `${entity.name} ${path.path}`)}</div>
                              {@render resetConfirm([path.path])}
                            {/if}
                          </td>
                        </tr>
                      {/each}
                    </tbody>
                  </table>
                  {/if}
                {:else}
                  <h3 id="pcd-entity-title">Entity</h3>
                  <p class="empty" role="status">{pcd.entityError}</p>
                {/if}
              </section>
            {/if}

            <section aria-labelledby="pcd-entities-title">
              <h3 id="pcd-entities-title">Entities in {db.name}</h3>
              <fieldset class="pcd-kinds">
                <legend>Show kinds</legend>
                {#each aggregates as kind (kind)}
                  <label class="check"><input type="checkbox" checked={pcd.kinds.includes(kind)} disabled={busy}
                    onchange={(event) => toggleKind(kind, event.currentTarget.checked)} /> {aggregateLabel(kind)}</label>
                {/each}
              </fieldset>
              {#if pcd.entities.length}
                <ul class="records">
                  {#each pcd.entities as summary (summary.id)}
                    <li class="record">
                      <div class="record-top">
                        <strong>{summary.name}</strong>
                        <span class="subtle">{aggregateLabel(summary.kind)} · {summary.origin}{summary.upstreamPresent ? '' : ' · removed upstream'}</span>
                        {#if summary.origin === 'detached' || (summary.origin === 'upstream' && summary.upstreamPresent)}
                          <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.openEntity(summary.id)}>
                            Review<span class="visually-hidden"> {summary.name}</span>
                          </button>
                        {/if}
                      </div>
                      <dl class="facts">
                        <dt>Overridden</dt><dd>{summary.overriddenPaths}</dd>
                        <dt>Pending</dt><dd>{summary.pendingConflicts}</dd>
                        <dt>Drafts</dt><dd>{summary.draftPatches}</dd>
                      </dl>
                    </li>
                  {/each}
                </ul>
                {#if pcd.entitiesCursor}
                  <button class="button secondary" type="button" disabled={busy} onclick={() => pcd.moreEntities()}>More entities</button>
                {/if}
              {:else}
                <p class="empty">No entities match.</p>
              {/if}
            </section>
          </div>
        {/if}
      </div>
    {/if}
  {/if}
</section>
