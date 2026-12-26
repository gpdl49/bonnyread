import { APIError, createAPI, describe, type Schema } from '$lib/api';
import { conflictsRaw, draftFrom, entityRaw, evaluate, parseRaw, problemsByPath, rebase, shownRaw, type Change, type DraftRow, type EntityRaw, type PatchRaw } from './entity-edit';

type Database = Schema['ProfileDatabase'];
type Summary = Schema['ProfileEntitySummary'];
type Conflict = Schema['ProfileConflict'];
type Entity = Schema['ProfileEntity'];
type Aggregate = Schema['ProfileAggregate'];
type Pull = Schema['ProfileDatabasePull'];
export type LinkInput = Schema['ProfileDatabaseLinkInput'];
export type SettingsInput = Schema['ProfileDatabaseSettingsInput'];
type Result<T> = { data?: T; error?: Schema['Problem']; response: Response };

export type Resolution = 'keep' | 'take';

/** A keep or take awaiting the user's confirmation. */
export type PendingResolution = {
  entityId: number;
  entityName: string;
  /** The revision the user reviewed; sent as `If-Match`. */
  revision: number;
  resolution: Resolution;
  paths: string[];
  /** Where the user asked, so only that place shows the confirmation. */
  scope: 'conflicts' | 'entity';
};

/**
 * A local-layer edit or reset awaiting the user's confirmation (PRF-035,
 * PRF-037). `revision` is the one the user reviewed and is sent as `If-Match`.
 */
export type PendingWrite =
  | { action: 'save'; entityId: number; entityName: string; revision: number; body: string; changes: Change[] }
  | { action: 'reset'; entityId: number; entityName: string; revision: number; paths: string[] | undefined; label: string; raw: EntityRaw };

/** An open local-layer editor: the draft rows and the problems found in them. */
export type Editor = {
  entityId: number;
  /** The revision the draft was started or last rebased on. */
  revision: number;
  rows: DraftRow[];
  /** Problems by entity path, from the draft check or the server's 422. */
  problems: Map<string, string[]>;
  /** Problems the server reported for no listed path. */
  general: string[];
};

export const aggregates: Aggregate[] = [
  'quality_profile', 'custom_format', 'regex', 'delay_profile', 'naming', 'media_settings', 'quality_size', 'test_entity', 'autograb_rule'
];

export const staleMessage = 'This entity changed after you reviewed it. The latest values are shown below; review them before resolving again.';
export const staleEditMessage = 'This entity changed after you started editing. Your edits are kept on top of the latest values; review them before saving again.';
export const staleResetMessage = 'This entity changed after you reviewed it. The latest values are shown below; review them before resetting again.';

const pageSize = 50;

function quoted(paths: string[]) {
  return paths.length === 1 ? `“${paths[0]}”` : `${paths.length} paths`;
}

/** The layer a path's value now comes from once no local patch is left on it. */
function source(raw: EntityRaw, path: string) {
  const entry = raw.paths.get(path);
  return entry?.draft ? `the draft layer${entry.draft.state === 'pending' ? ' (pending)' : ''}` : 'upstream';
}

/** The notice after a committed edit or reset, including paths a higher layer still decides. */
function written(pending: PendingWrite, result: Schema['ProfileEntityWrite'], raw: EntityRaw) {
  const name = `“${pending.entityName}”`;
  let text: string;
  if (!result.changed) text = `Nothing stored changed for ${name}; it stays at revision ${result.entity.revision}.`;
  else if (pending.action === 'save') text = `Saved ${pending.changes.length === 1 ? '1 change' : `${pending.changes.length} changes`} to ${name} in your local layer (revision ${result.entity.revision}).`;
  else if (pending.paths?.length === 1) {
    const [path = ''] = pending.paths;
    text = `Reset “${path}” of ${name} (revision ${result.entity.revision}); it is now ${shownRaw(raw.paths.get(path)?.effective)} from ${source(raw, path)}.`;
  } else {
    const drafts = [...raw.paths].filter(([path, entry]) => entry.draft && (!pending.paths || pending.paths.includes(path))).map(([path]) => path);
    text = `Reset ${pending.paths ? quoted(pending.paths) : 'every local override'} of ${name} (revision ${result.entity.revision}).`;
    if (drafts.length) text += ` The draft layer now decides ${drafts.map((path) => `“${path}”`).join(', ')}.`;
  }
  if (result.shadowed.length) text += ` Still not in effect: ${result.shadowed.join(', ')}.`;
  return text;
}

/** Parses a write response as parsed data plus the exact values of its entity. */
function writeResult(text: string) {
  const data = JSON.parse(text) as Schema['ProfileEntityWrite'];
  return { data, raw: entityRaw(parseRaw(text).members?.get('entity')) };
}

function unavailable(error: unknown) {
  return error instanceof APIError && (error.status === 404 || error.status === 501 || error.problem?.code === 'not_implemented');
}

/** Renders a path value for review; `undefined` is a value the API left out (absent). */
export function shown(value: unknown) {
  return value === undefined ? 'absent' : JSON.stringify(value);
}

export function aggregateLabel(kind: Aggregate) {
  return kind.replaceAll('_', ' ').replace(/^./, (first) => first.toUpperCase());
}

/**
 * Review state for linked PCD profile databases (PRF-044, PRF-107): the
 * databases, one database's entities and pending conflicts, and one entity's
 * provenance. Keep and take go through a confirmation and always send the
 * revision the user reviewed as `If-Match`, so a change made in between fails
 * with 412 and reloads the latest values instead of resolving them blind.
 */
export class ProfileDatabases {
  state = $state<'idle' | 'loading' | 'ready' | 'unavailable'>('idle');
  busy = $state('');
  notice = $state('');
  error = $state('');
  /** Set after a resolution failed on a stale revision; cleared by the next successful read of that entity. */
  stale = $state<{ entityId: number; message: string }>();

  databases = $state<Database[]>([]);
  databasesCursor = $state<string | null>(null);
  selectedId = $state<number>();

  entities = $state<Summary[]>([]);
  entitiesCursor = $state<string | null>(null);
  /** Kinds the entity list is filtered to; empty lists every kind. A cursor is bound to this set (API-025). */
  kinds = $state<Aggregate[]>([]);

  conflicts = $state<Conflict[]>([]);
  conflictsCursor = $state<string | null>(null);
  /** Exact JSON text of each listed conflict's values, by patch id; the parsed list may have rounded numbers. */
  conflictsRaw = $state.raw(new Map<number, PatchRaw>());

  entity = $state<Entity>();
  entityError = $state('');

  confirming = $state<PendingResolution>();
  editor = $state<Editor>();
  writing = $state<PendingWrite>();
  /** Exact JSON text of the open entity's values; the parsed `entity` may have rounded numbers. */
  entityRaw = $state.raw<EntityRaw>();

  /** Draft-layer patches of the selected database (PRF-056), loaded on demand. */
  drafts = $state<Schema['ProfileDraft'][]>([]);

  /** Pull records of the selected git database, newest first (PRF-103). */
  pulls = $state<Pull[]>([]);
  pullsCursor = $state<string | null>(null);
  /** The update preview of the selected database (PRF-094). */
  preview = $state<Schema['ProfileDatabaseUpdatePreview']>();

  private readonly api;

  constructor(
    base: string,
    private readonly unauthenticated: () => void,
    private readonly allowed: (permission: string) => boolean
  ) {
    this.api = createAPI(base);
  }

  get canResolve() {
    return this.allowed('profile:update');
  }

  /** Local-layer edits and resets need the same permission as resolutions (OPN-205 `profiles:write`). */
  get canEdit() {
    return this.allowed('profile:update');
  }

  /** Drafts and publishing need the publish facet (OPN-205 proposed default). */
  get canPublish() {
    return this.allowed('profile:execute:publish');
  }

  /** Publishing the Local database to a new repository is administration. */
  get canManage() {
    return this.allowed('profile:manage');
  }

  /** Linking a repository needs the profile create permission. */
  get canLink() {
    return this.allowed('profile:create');
  }

  get selected() {
    return this.databases.find((database) => database.id === this.selectedId);
  }

  /** Pending conflicts of the selected database grouped by entity, in list order. */
  get conflictGroups() {
    const groups = new Map<number, { entityId: number; entityName: string; entityKind: Aggregate; revision: number; items: Conflict[] }>();
    for (const conflict of this.conflicts) {
      let group = groups.get(conflict.entityId);
      if (!group) {
        group = { entityId: conflict.entityId, entityName: conflict.entityName, entityKind: conflict.entityKind,
          revision: conflict.entityRevision, items: [] };
        groups.set(conflict.entityId, group);
      }
      group.items.push(conflict);
    }
    return [...groups.values()];
  }

  async load() {
    this.state = 'loading';
    try {
      const page = await this.read(this.api.GET('/api/v1/profile-databases', { params: { query: { limit: pageSize } } }));
      this.databases = page.items;
      this.databasesCursor = page.nextCursor;
      this.state = 'ready';
      const first = this.databases.find((database) => database.pendingConflicts > 0) ?? this.databases[0];
      if (first) await this.select(first.id);
    } catch (error) {
      if (unavailable(error)) this.state = 'unavailable';
      else {
        this.state = 'ready';
        this.fail(error);
      }
    }
  }

  async moreDatabases() {
    const cursor = this.databasesCursor;
    if (!cursor) return;
    await this.run('more-databases', async () => {
      const page = await this.read(this.api.GET('/api/v1/profile-databases', { params: { query: { limit: pageSize, cursor } } }));
      this.databases = [...this.databases, ...page.items];
      this.databasesCursor = page.nextCursor;
    });
  }

  async select(databaseId: number) {
    this.selectedId = databaseId;
    this.setEntity(undefined, undefined);
    this.entityError = '';
    this.confirming = undefined;
    this.editor = undefined;
    this.writing = undefined;
    this.stale = undefined;
    this.pulls = [];
    this.pullsCursor = null;
    this.preview = undefined;
    await this.run(`select:${databaseId}`, async () => {
      await Promise.all([this.loadEntities(databaseId), this.loadConflicts(databaseId), this.loadPulls(databaseId)]);
    });
  }

  async setKinds(kinds: Aggregate[]) {
    this.kinds = kinds;
    const id = this.selectedId;
    if (id === undefined) return;
    // A cursor is bound to the kind set, so a new filter starts from the first page.
    await this.run(`kinds:${id}`, () => this.loadEntities(id));
  }

  async moreEntities() {
    const id = this.selectedId;
    const cursor = this.entitiesCursor;
    if (id === undefined || !cursor) return;
    await this.run('more-entities', () => this.loadEntities(id, cursor));
  }

  async moreConflicts() {
    const id = this.selectedId;
    const cursor = this.conflictsCursor;
    if (id === undefined || !cursor) return;
    await this.run('more-conflicts', () => this.loadConflicts(id, cursor));
  }

  async openEntity(entityId: number) {
    this.confirming = undefined;
    if (this.editor?.entityId !== entityId) this.editor = undefined;
    this.writing = undefined;
    await this.run(`entity:${entityId}`, () => this.loadEntity(entityId));
  }

  closeEntity() {
    this.setEntity(undefined, undefined);
    this.entityError = '';
    this.confirming = undefined;
    this.editor = undefined;
    this.writing = undefined;
  }

  /** Starts the confirmation step for a keep or take; nothing is sent yet. */
  confirm(pending: PendingResolution) {
    this.notice = '';
    this.error = '';
    this.writing = undefined;
    this.confirming = pending;
  }

  /** Opens the local-layer editor on the open entity's effective document. */
  startEdit() {
    const entity = this.entity;
    if (!entity || !this.canEdit) return;
    this.notice = '';
    this.error = '';
    this.confirming = undefined;
    this.writing = undefined;
    const raw = this.entityRaw;
    if (!raw) {
      this.error = 'The exact values of this entity could not be read, so it cannot be edited. Reload it and try again.';
      return;
    }
    this.editor = { entityId: entity.id, revision: entity.revision, rows: draftFrom(raw.effective), problems: new Map(), general: [] };
  }

  cancelEdit() {
    this.editor = undefined;
    if (this.writing?.action === 'save') this.writing = undefined;
  }

  /**
   * Checks the draft and, when it is valid and changes something, starts the
   * save confirmation listing every change; nothing is sent yet.
   */
  reviewEdit() {
    const editor = this.editor;
    const entity = this.entity;
    if (!editor || !entity || entity.id !== editor.entityId) return;
    const { body, changes, errors, general, valid } = evaluate(editor.rows);
    editor.problems = new Map([...errors].map(([path, message]) => [path, [message]]));
    editor.general = general;
    this.notice = '';
    this.error = '';
    if (!valid) {
      this.error = 'Some values need fixing before they can be saved.';
      return;
    }
    if (!changes.length) {
      this.notice = 'Nothing has changed yet.';
      return;
    }
    this.writing = { action: 'save', entityId: entity.id, entityName: entity.name, revision: editor.revision, body, changes };
  }

  /** Starts the reset confirmation for some paths, or every local override when `paths` is undefined. */
  confirmReset(paths: string[] | undefined, label: string) {
    const entity = this.entity;
    const raw = this.entityRaw;
    if (!entity || !raw || !this.canEdit) return;
    this.notice = '';
    this.error = '';
    this.confirming = undefined;
    this.writing = { action: 'reset', entityId: entity.id, entityName: entity.name, revision: entity.revision, paths, label, raw };
  }

  cancelWrite() {
    this.writing = undefined;
  }

  /** Sends the confirmed edit or reset with the reviewed revision as `If-Match`. */
  async write() {
    const pending = this.writing;
    if (!pending || !this.canEdit || this.busy) return;
    this.busy = `${pending.action}:${pending.entityId}`;
    this.notice = '';
    this.error = '';
    const params = { path: { entityId: pending.entityId }, header: { 'If-Match': `"${pending.revision}"` } };
    try {
      // The edit body is sent as the exact text built from the draft, never re-encoded from parsed values.
      const { data: text } = await this.call(pending.action === 'save'
        ? this.api.PUT('/api/v1/profile-entities/{entityId}', { params, body: { doc: {} }, bodySerializer: () => pending.body, parseAs: 'text' })
        : this.api.POST('/api/v1/profile-entities/{entityId}/reset', { params, body: pending.paths ? { paths: pending.paths } : {}, parseAs: 'text' }));
      const { data, raw } = writeResult(text);
      this.writing = undefined;
      this.stale = undefined;
      if (pending.action === 'save') this.editor = undefined;
      this.notice = written(pending, data, raw);
      if (this.entity?.id === pending.entityId) this.setEntity(data.entity, raw);
      await this.reloadAfterWrite(pending.entityId, false);
    } catch (error) {
      this.writing = undefined;
      if (error instanceof APIError && error.status === 401) {
        this.unauthenticated();
      } else if (error instanceof APIError && (error.problem?.code === 'precondition_failed' || error.status === 412)) {
        this.stale = { entityId: pending.entityId, message: pending.action === 'save' ? staleEditMessage : staleResetMessage };
        await this.reloadAfterWrite(pending.entityId, true);
        this.rebaseEditor();
      } else if (error instanceof APIError && error.problem?.code === 'invalid_profile_entity') {
        const { byPath, other } = problemsByPath(error.problem);
        if (pending.action === 'save' && this.editor?.entityId === pending.entityId) {
          this.editor.problems = byPath;
          this.editor.general = other;
          this.error = 'The server did not accept these values. Fix the problems shown and review again.';
        } else {
          const listed = [...byPath].map(([path, messages]) => `${path}: ${messages.join(' ')}`);
          this.error = ['Resetting would leave the entity invalid, so nothing was reset.', ...listed, ...other].join(' ');
        }
      } else {
        this.error = describe(error);
      }
    } finally {
      this.busy = '';
    }
  }

  /** Moves an open editor onto the entity the server now holds, keeping the user's changes. */
  private rebaseEditor() {
    const editor = this.editor;
    const entity = this.entity;
    const raw = this.entityRaw;
    if (!editor || !entity || !raw || entity.id !== editor.entityId) return;
    this.editor = { entityId: entity.id, revision: entity.revision, rows: rebase(editor.rows, raw.effective), problems: new Map(), general: [] };
  }

  cancelConfirm() {
    this.confirming = undefined;
  }

  /** Sends the confirmed resolution with the reviewed revision as `If-Match`. */
  async resolve() {
    const pending = this.confirming;
    if (!pending || !this.canResolve) return;
    const action = `resolve:${pending.entityId}`;
    if (this.busy) return;
    this.busy = action;
    this.notice = '';
    this.error = '';
    try {
      const { data: text } = await this.call(this.api.POST('/api/v1/profile-entities/{entityId}/conflicts/resolve', {
        params: { path: { entityId: pending.entityId }, header: { 'If-Match': `"${pending.revision}"` } },
        body: { resolutions: pending.paths.map((path) => ({ path, resolution: pending.resolution })) },
        parseAs: 'text'
      }));
      const { data, raw } = writeResult(text);
      this.confirming = undefined;
      this.stale = undefined;
      const count = pending.paths.length === 1 ? `“${pending.paths[0]}”` : `${pending.paths.length} paths`;
      this.notice = pending.resolution === 'keep'
        ? `Kept your value for ${count} of “${pending.entityName}”.`
        : `Took the upstream value for ${count} of “${pending.entityName}”.`;
      if (this.entity?.id === pending.entityId) this.setEntity(data.entity, raw);
      await this.reloadAfterWrite(pending.entityId, false);
    } catch (error) {
      this.confirming = undefined;
      if (error instanceof APIError && error.status === 401) {
        this.unauthenticated();
      } else if (error instanceof APIError && (error.problem?.code === 'precondition_failed' || error.status === 412)) {
        this.stale = { entityId: pending.entityId, message: staleMessage };
        await this.reloadAfterWrite(pending.entityId, true);
      } else if (error instanceof APIError && error.problem?.code === 'conflict_not_pending') {
        this.stale = { entityId: pending.entityId, message: 'A conflict you chose is no longer pending. The latest values are shown below.' };
        await this.reloadAfterWrite(pending.entityId, true);
      } else {
        this.error = describe(error);
      }
    } finally {
      this.busy = '';
    }
  }

  /**
   * Reloads the conflicts and database counts after a write, and the entity
   * when it is open or the write was refused, so the next keep or take is
   * prepared against the revision the server now holds.
   */
  private async reloadAfterWrite(entityId: number, refused: boolean) {
    const id = this.selectedId;
    const reads: Promise<unknown>[] = [this.refreshDatabases()];
    if (id !== undefined) reads.push(this.loadConflicts(id), this.loadEntities(id));
    if (refused || this.entity?.id === entityId) reads.push(this.loadEntity(entityId, refused));
    const results = await Promise.allSettled(reads);
    const failed = results.find((result) => result.status === 'rejected');
    if (failed) this.fail(failed.reason);
  }

  private async refreshDatabases() {
    // Re-read the pages already shown so counts stay current without losing the list position.
    const items: Database[] = [];
    let cursor: string | undefined;
    let next: string | null = null;
    const shown = Math.max(this.databases.length, 1);
    do {
      const page = await this.read(this.api.GET('/api/v1/profile-databases', { params: { query: { limit: pageSize, cursor } } }));
      items.push(...page.items);
      next = page.nextCursor;
      cursor = next ?? undefined;
    } while (cursor && items.length < shown);
    this.databases = items;
    this.databasesCursor = next;
  }

  private async loadEntities(databaseId: number, cursor?: string) {
    const kind = this.kinds.length ? [...this.kinds].sort() : undefined;
    const page = await this.read(this.api.GET('/api/v1/profile-databases/{databaseId}/entities', {
      params: { path: { databaseId }, query: { limit: pageSize, cursor, kind } }
    }));
    if (this.selectedId !== databaseId) return;
    this.entities = cursor ? [...this.entities, ...page.items] : page.items;
    this.entitiesCursor = page.nextCursor;
  }

  private async loadConflicts(databaseId: number, cursor?: string) {
    const text = await this.read(this.api.GET('/api/v1/profile-databases/{databaseId}/conflicts', {
      params: { path: { databaseId }, query: { limit: pageSize, cursor } }, parseAs: 'text'
    }));
    const page = JSON.parse(text) as Schema['ProfileConflictPage'];
    const raw = conflictsRaw(parseRaw(text));
    if (this.selectedId !== databaseId) return;
    this.conflicts = cursor ? [...this.conflicts, ...page.items] : page.items;
    this.conflictsRaw = cursor ? new Map([...this.conflictsRaw, ...raw]) : raw;
    this.conflictsCursor = page.nextCursor;
  }

  private async loadEntity(entityId: number, keepStale = false) {
    this.entityError = '';
    try {
      const { data: text } = await this.call(this.api.GET('/api/v1/profile-entities/{entityId}', { params: { path: { entityId } }, parseAs: 'text' }));
      this.setEntity(JSON.parse(text) as Entity, entityRaw(parseRaw(text)));
      if (!keepStale && this.stale?.entityId === entityId) this.stale = undefined;
    } catch (error) {
      if (error instanceof APIError && error.problem?.code === 'profile_entity_unsupported') {
        this.setEntity(undefined, undefined);
        this.entityError = 'Local and upstream-removed entities cannot be reviewed here yet.';
        return;
      }
      throw error;
    }
  }

  private setEntity(entity: Entity | undefined, raw: EntityRaw | undefined) {
    this.entity = entity;
    this.entityRaw = raw;
  }

  /** Links a git repository; the server checks the branch and queues the first pull (PRF-012). */
  async link(input: LinkInput) {
    let linked: Database | undefined;
    await this.run('link', async () => {
      this.notice = '';
      linked = await this.read(this.api.POST('/api/v1/profile-databases', { body: input }));
      this.databases = [...this.databases, linked];
      this.notice = `Linked “${linked.name}”. Its first pull is queued.`;
    });
    if (linked) await this.select(linked.id);
    return Boolean(linked);
  }

  async saveSettings(databaseId: number, input: SettingsInput) {
    await this.run(`settings:${databaseId}`, async () => {
      this.notice = '';
      const updated = await this.read(this.api.PATCH('/api/v1/profile-databases/{databaseId}', {
        params: { path: { databaseId } }, body: input }));
      this.replace(updated);
      this.notice = `Saved the settings of “${updated.name}”.`;
    });
  }

  /** Queues a pull of the branch head, or of one commit to pin (PRF-009, PRF-107). */
  async loadDrafts(databaseId: number) {
    await this.run(`drafts:${databaseId}`, async () => {
      const list = await this.read(this.api.GET('/api/v1/profile-databases/{databaseId}/drafts', { params: { path: { databaseId } } }));
      this.drafts = list.items;
    });
  }

  async discardDrafts(databaseId: number, patchIds: number[]) {
    await this.run(`discard:${databaseId}`, async () => {
      this.notice = '';
      const list = await this.read(this.api.POST('/api/v1/profile-databases/{databaseId}/drafts/discard', {
        params: { path: { databaseId } }, body: { patchIds } }));
      this.drafts = list.items;
      this.notice = `Discarded ${patchIds.length} draft${patchIds.length === 1 ? '' : 's'}.`;
    });
  }

  /** Queues a publish of the selected drafts, or of every draft (PRF-057). */
  async publish(databaseId: number, message: string, patchIds?: number[]) {
    await this.run(`publish:${databaseId}`, async () => {
      this.notice = '';
      const updated = await this.read(this.api.POST('/api/v1/profile-databases/{databaseId}/publish', {
        params: { path: { databaseId } }, body: { message, ...(patchIds?.length ? { patchIds } : {}) } }));
      this.replace(updated);
      this.notice = `Queued a publish to “${updated.name}”. Its events show the result.`;
    });
  }

  /** Publishes the Local database to an empty repository (PRF-063). */
  async publishRepository(databaseId: number, input: Schema['ProfileRepositoryPublishInput']) {
    await this.run(`publish-repository:${databaseId}`, async () => {
      this.notice = '';
      const updated = await this.read(this.api.POST('/api/v1/profile-databases/{databaseId}/publish-repository', {
        params: { path: { databaseId } }, body: input }));
      this.replace(updated);
      this.drafts = [];
      this.notice = `Published “${updated.name}” to ${updated.repoUrl ?? 'the repository'}.`;
      await this.refreshDatabases();
    });
  }

  /** Queues the commit that adds the extension schema dependency (PRF-068). */
  async addExtension(databaseId: number) {
    await this.run(`extension:${databaseId}`, async () => {
      this.notice = '';
      const updated = await this.read(this.api.POST('/api/v1/profile-databases/{databaseId}/extension', {
        params: { path: { databaseId } }, body: { acknowledge: true } }));
      this.replace(updated);
      this.notice = `Queued adding the extension schema to “${updated.name}”. Its pulls and events show the result.`;
    });
  }

  async pull(databaseId: number, commit?: string) {
    await this.run(`pull:${databaseId}`, async () => {
      this.notice = '';
      const updated = await this.read(this.api.POST('/api/v1/profile-databases/{databaseId}/update', {
        params: { path: { databaseId } }, body: commit ? { commit } : {} }));
      this.replace(updated);
      this.notice = commit ? `Queued a pull of ${commit.slice(0, 12)} for “${updated.name}”.` : `Queued a pull of “${updated.name}”.`;
    });
  }

  /** Queues a check of the branch head; an auto database pulls when it moved (PRF-103). */
  async check(databaseId: number) {
    await this.run(`check:${databaseId}`, async () => {
      this.notice = '';
      const updated = await this.read(this.api.POST('/api/v1/profile-databases/{databaseId}/check', { params: { path: { databaseId } } }));
      this.replace(updated);
      this.notice = `Queued an update check of “${updated.name}”.`;
    });
  }

  /** Reads the update preview of commit, or of the branch head; a missing one is queued (PRF-094). */
  async loadPreview(databaseId: number, commit?: string) {
    await this.run(`preview:${databaseId}`, async () => {
      this.notice = '';
      this.preview = await this.read(this.api.GET('/api/v1/profile-databases/{databaseId}/update-preview', {
        params: { path: { databaseId }, query: commit ? { commit } : {} } }));
      if (this.preview.status === 'queued') this.notice = 'Building the update preview; check again shortly.';
    });
  }

  /** Re-reads the selected database and its pulls, to see the outcome of a queued job. */
  /** Set when an unlink was refused because the database is in use (PRF-013). */
  unlinkBlocked = $state<{ databaseId: number; detail: string }>();

  /** Unlinks a database; moveInUse clones in-use profiles into Local first (PRF-013). */
  async unlink(databaseId: number, moveInUse = false) {
    await this.run(`unlink:${databaseId}`, async () => {
      this.notice = '';
      const { data, error, response } = await this.api.DELETE('/api/v1/profile-databases/{databaseId}', {
        params: { path: { databaseId }, query: moveInUse ? { moveInUse: true } : {} } });
      if (response.status === 409 && error?.code === 'profile_database_in_use') {
        this.unlinkBlocked = { databaseId, detail: error.detail ?? '' };
        return;
      }
      if (!response.ok || !data) throw new APIError(response.status, error);
      this.unlinkBlocked = undefined;
      this.databases = this.databases.filter((d) => d.id !== databaseId);
      if (this.selectedId === databaseId) this.selectedId = undefined;
      this.notice = data.moved.length
        ? `Unlinked “${data.name}”; moved ${data.moved.length} in-use entit${data.moved.length === 1 ? 'y' : 'ies'} to Local.`
        : `Unlinked “${data.name}”.`;
      await this.refreshDatabases();
    });
  }

  async refresh(databaseId: number) {
    await this.run(`refresh:${databaseId}`, async () => {
      const [updated] = await Promise.all([
        this.read(this.api.GET('/api/v1/profile-databases/{databaseId}', { params: { path: { databaseId } } })),
        this.loadPulls(databaseId)
      ]);
      this.replace(updated);
      await Promise.all([this.loadEntities(databaseId), this.loadConflicts(databaseId)]);
    });
  }

  async morePulls() {
    const id = this.selectedId;
    const cursor = this.pullsCursor;
    if (id === undefined || !cursor) return;
    await this.run('more-pulls', () => this.loadPulls(id, cursor));
  }

  private async loadPulls(databaseId: number, cursor?: string) {
    const database = this.databases.find((d) => d.id === databaseId);
    if (database?.kind === 'local') {
      this.pulls = [];
      this.pullsCursor = null;
      return;
    }
    const page = await this.read(this.api.GET('/api/v1/profile-databases/{databaseId}/pulls', {
      params: { path: { databaseId }, query: { limit: 20, ...(cursor ? { cursor } : {}) } } }));
    if (this.selectedId !== databaseId) return;
    this.pulls = cursor ? [...this.pulls, ...page.items] : page.items;
    this.pullsCursor = page.nextCursor;
  }

  private replace(updated: Database) {
    this.databases = this.databases.map((d) => (d.id === updated.id ? updated : d));
  }

  private async run(action: string, work: () => Promise<void>) {
    if (this.busy) return;
    this.busy = action;
    this.error = '';
    try {
      await work();
    } catch (error) {
      this.fail(error);
    } finally {
      this.busy = '';
    }
  }

  private fail(error: unknown) {
    if (error instanceof APIError && error.status === 401) this.unauthenticated();
    else this.error = describe(error);
  }

  private async read<T>(pending: Promise<Result<T>>): Promise<T> {
    return (await this.call(pending)).data;
  }

  private async call<T>(pending: Promise<Result<T>>): Promise<{ data: T; response: Response }> {
    const { data, error, response } = await pending;
    if (!response.ok) throw new APIError(response.status, error);
    if (data === undefined) throw new Error('The server returned no data.');
    return { data, response };
  }
}
