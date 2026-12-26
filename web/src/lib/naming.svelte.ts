import { APIError, createAPI, describe, type Schema } from './api';
import { builtinSchemeIds, type NamingKind } from './naming-labels';

type Scheme = Schema['NamingScheme'];
type Problem = Schema['Problem'];
type Result<T> = { data?: T; error?: Problem; response: Response };

export type IssueField = 'name' | 'containerFolder' | 'file' | 'seasonFolder' | 'specialsFolder' | 'fileDaily' | 'fileAnime' | 'options';

/** Template fields only TV schemes have (IMP-097). */
export const tvTemplateFields = ['seasonFolder', 'specialsFolder', 'fileDaily', 'fileAnime'] as const;
export type FieldIssue = {
  code: string;
  severity: 'error' | 'warning';
  field?: IssueField;
  detail?: string;
};

export type Draft = {
  mode: 'create' | 'edit';
  id?: string;
  etag?: string;
  version?: number;
  name: string;
  templates: Schema['NamingTemplates'];
  options: Schema['NamingOptions'];
};

export type FieldOutcome = Schema['NamingFieldOutcome'];

/** SSE event names published on the `naming` topic (docs/design/naming-schemes-increment.md). */
export const namingEventTypes = ['scheme.created', 'scheme.updated', 'scheme.deleted', 'assignment.updated'];

const previewDelay = 300;
const fallbackTemplates: Record<NamingKind, string> = {
  movie: '{Movie Title} ({Release Year})',
  tv: '{Series Title} - S{season:00}E{episode:00} - {Episode Title}'
};

export const unavailableMessage = 'Naming is not available on this server yet.';

function unavailable(error: unknown) {
  return error instanceof APIError && (error.status === 501 || error.problem?.code === 'not_implemented');
}

function aborted(error: unknown) {
  return error instanceof DOMException && error.name === 'AbortError';
}

function quoted(name: string) {
  return `“${name}”`;
}

/** Maps a problem `errors[].pointer` (JSON pointer into the request body) to an editor field. */
export function pointerField(pointer: string): IssueField | undefined {
  const path = pointer.toLowerCase().replaceAll('~1', '/').replaceAll('~0', '~');
  if (/container_?folder/.test(path)) return 'containerFolder';
  for (const field of tvTemplateFields) if (path.endsWith(`/${field.toLowerCase()}`)) return field;
  if (/(^|\/)file$/.test(path)) return 'file';
  if (/options|colon|illegal|rename/.test(path)) return 'options';
  if (/(^|\/)name$/.test(path)) return 'name';
  return undefined;
}

/** Validation issues from a 422: `issues` with `invalid_naming_scheme`, else generic `errors`. */
function problemIssues(problem?: Problem): FieldIssue[] {
  if (problem?.issues?.length) return problem.issues.map((issue) => ({ ...issue }));
  return (problem?.errors ?? []).map((entry) => ({
    code: entry.code,
    severity: 'error' as const,
    field: pointerField(entry.pointer),
    detail: entry.message
  }));
}

function etagOf(response: Response, scheme: Scheme) {
  return response.headers.get('ETag') ?? `"${scheme.version}"`;
}

function requestOptions(options: Schema['NamingOptions'], kind: NamingKind): Schema['NamingOptions'] {
  const { rename, colonMode, illegalMode } = options;
  const result: Schema['NamingOptions'] = colonMode === 'custom'
    ? { rename, colonMode, illegalMode, colonCustom: options.colonCustom ?? '' }
    : { rename, colonMode, illegalMode };
  if (kind === 'tv' && options.rangeStyle) result.rangeStyle = options.rangeStyle;
  return result;
}

/** The templates a request sends: TV fields only for TV, and only when set. */
function requestTemplates(templates: Schema['NamingTemplates'], kind: NamingKind): Schema['NamingTemplates'] {
  const result: Schema['NamingTemplates'] = { containerFolder: templates.containerFolder, file: templates.file };
  if (kind === 'tv') {
    for (const field of tvTemplateFields) {
      const value = templates[field]?.trim();
      if (value) result[field] = templates[field];
    }
  }
  return result;
}

/**
 * Client state for the naming page: schemes, the library root's selection,
 * the live preview while editing, Radarr import and the rename plan with apply.
 * Nothing loads until the page is opened, and a 501 from any naming operation
 * marks the feature unavailable instead of failing the dashboard.
 */
export class Naming {
  state = $state<'idle' | 'loading' | 'ready' | 'unavailable'>('idle');
  /** The media kind whose schemes and root selection the page shows. */
  kind = $state<NamingKind>('movie');
  busy = $state('');
  notice = $state('');
  error = $state('');
  loadErrors = $state<string[]>([]);

  schemes = $state<Scheme[]>([]);
  assignment = $state<Schema['NamingAssignment']>();
  selection = $state(builtinSchemeIds.movie);

  draft = $state<Draft>();
  saveIssues = $state<FieldIssue[]>([]);
  saveError = $state('');
  conflict = $state('');
  stale = $state('');

  preview = $state<Schema['NamingPreview']>();
  previewState = $state<'idle' | 'loading' | 'ready' | 'error'>('idle');
  previewError = $state('');

  confirmingDelete = $state('');
  deleteError = $state<{ id: string; message: string }>();

  radarrName = $state('Radarr naming');
  radarrResult = $state<Schema['NamingSchemeImport']>();
  /** Field outcomes from a 422 `naming_fields_manual`, awaiting an explicit accept-defaults step. */
  radarrPending = $state<FieldOutcome[]>([]);
  radarrError = $state('');

  plan = $state<Schema['RenamePlan']>();
  planError = $state('');
  planLoading = $state(false);
  applying = $state(false);
  confirmingApply = $state(false);
  applyResult = $state<Schema['RenamePlanApplyResult']>();

  private readonly api;
  private previewTimer?: ReturnType<typeof setTimeout>;
  private previewAbort?: AbortController;
  private previewSeq = 0;
  private eventTimer?: ReturnType<typeof setTimeout>;
  private generation = 0;

  constructor(base: string, private readonly unauthenticated: () => void) {
    this.api = createAPI(base);
  }

  get builtinId() {
    return builtinSchemeIds[this.kind];
  }

  /** Switch between movie and TV schemes; an open editor is discarded. */
  setKind(kind: NamingKind) {
    if (kind === this.kind) return;
    this.generation++;
    this.resetEditor();
    this.kind = kind;
    this.schemes = [];
    this.assignment = undefined;
    this.selection = builtinSchemeIds[kind];
    this.confirmingDelete = '';
    this.deleteError = undefined;
    if (this.state === 'ready') {
      this.state = 'loading';
      void this.refresh();
    }
  }

  get builtin() {
    return this.schemes.find((scheme) => scheme.builtin);
  }

  get stored() {
    return this.schemes.filter((scheme) => !scheme.builtin);
  }

  schemeName(id: string | null | undefined) {
    const scheme = this.schemes.find((entry) => entry.id === (id ?? this.builtinId));
    return scheme?.name ?? (id ?? this.builtinId);
  }

  get assignedId() {
    return this.assignment?.schemeId ?? this.builtinId;
  }

  /** Error and warning issues for one editor field, from the live preview and the last save. */
  issuesFor(field: IssueField) {
    const seen = new Set<string>();
    return [...(this.preview?.issues ?? []), ...this.saveIssues]
      .filter((issue) => issue.field === field)
      .filter((issue) => {
        const key = `${issue.severity}:${issue.code}:${issue.detail ?? ''}`;
        if (seen.has(key)) return false;
        seen.add(key);
        return true;
      });
  }

  get generalIssues() {
    return [...(this.preview?.issues ?? []), ...this.saveIssues].filter((issue) => !issue.field);
  }

  get draftHasErrors() {
    return Boolean(this.preview?.issues.some((issue) => issue.severity === 'error'));
  }

  open() {
    if (this.state === 'idle') void this.load();
  }

  async load() {
    this.state = 'loading';
    this.loadErrors = [];
    await this.refresh();
  }

  async refresh() {
    if (this.state === 'idle' || this.state === 'unavailable') return;
    const generation = this.generation;
    const query = { kind: this.kind };
    const [schemes, assignment, plan] = await Promise.allSettled([
      this.call(this.api.GET('/api/v1/naming/schemes', { params: { query } })),
      this.call(this.api.GET('/api/v1/naming/assignment', { params: { query } })),
      this.plan || this.state === 'loading' ? this.call(this.api.GET('/api/v1/naming/rename-plan')) : Promise.resolve(undefined)
    ]);
    if (generation !== this.generation) return;
    const failures = [schemes, assignment, plan].filter((result) => result.status === 'rejected');
    if (failures.some(({ reason }) => reason instanceof APIError && reason.status === 401)) {
      this.unauthenticated();
      return;
    }
    if (failures.some(({ reason }) => unavailable(reason))) {
      this.state = 'unavailable';
      return;
    }
    const errors: string[] = [];
    if (schemes.status === 'fulfilled') this.schemes = schemes.value.data.schemes;
    else errors.push(`Schemes · ${describe(schemes.reason)}`);
    if (assignment.status === 'fulfilled') {
      const selectionFollowsServer = this.selection === this.assignedId;
      this.assignment = assignment.value.data;
      if (selectionFollowsServer || this.state === 'loading') this.selection = this.assignedId;
    } else {
      errors.push(`Library root selection · ${describe(assignment.reason)}`);
    }
    if (plan.status === 'fulfilled') {
      if (plan.value) {
        this.plan = plan.value.data;
        this.planError = '';
      }
    } else {
      this.planError = describe(plan.reason);
    }
    this.loadErrors = errors;
    this.state = 'ready';
    this.checkStale();
  }

  /** A naming event from the shared SSE stream: refresh what this tab shows. */
  handleEvent() {
    if (this.state !== 'ready') return;
    clearTimeout(this.eventTimer);
    this.eventTimer = setTimeout(() => void this.refresh(), 150);
  }

  startCreate(source?: Scheme) {
    const base = source ?? this.builtin;
    this.resetEditor();
    const fallback = fallbackTemplates[this.kind];
    this.draft = {
      mode: 'create',
      name: source ? `${source.name} copy`.slice(0, 64) : '',
      templates: {
        ...(base ? requestTemplates(base.templates, this.kind) : {}),
        containerFolder: base?.templates.containerFolder ?? fallback,
        file: base?.templates.file ?? fallback
      },
      options: base ? { ...base.options } : { rename: true, colonMode: 'smart', illegalMode: 'replace' }
    };
    this.schedulePreview();
  }

  async startEdit(scheme: Scheme) {
    if (scheme.builtin) return;
    await this.run(`edit:${scheme.id}`, async () => {
      const { data, response } = await this.call(this.api.GET('/api/v1/naming/schemes/{schemeId}', {
        params: { path: { schemeId: scheme.id } }
      }));
      this.resetEditor();
      this.draft = this.draftFrom(data, response);
      this.schedulePreview();
    }, (error) => {
      if (error instanceof APIError && error.status === 404) {
        this.error = `${quoted(scheme.name)} no longer exists.`;
        void this.refresh();
        return true;
      }
      return false;
    });
  }

  cancelEdit() {
    this.resetEditor();
  }

  /** Reload the scheme being edited from the server, replacing local changes. */
  async reloadDraft() {
    const draft = this.draft;
    if (!draft?.id) return;
    const id = draft.id;
    await this.run(`reload:${id}`, async () => {
      const { data, response } = await this.call(this.api.GET('/api/v1/naming/schemes/{schemeId}', {
        params: { path: { schemeId: id } }
      }));
      this.draft = this.draftFrom(data, response);
      this.stale = '';
      this.conflict = '';
      this.saveIssues = [];
      this.schedulePreview();
    }, (error) => {
      if (error instanceof APIError && error.status === 404) {
        this.stale = 'This scheme was deleted in another tab or session.';
        return true;
      }
      return false;
    });
  }

  /** The operator edited the draft: issues from the last save no longer describe it. */
  draftChanged() {
    this.saveIssues = [];
    this.saveError = '';
  }

  schedulePreview() {
    clearTimeout(this.previewTimer);
    if (!this.draft || this.state === 'unavailable') return;
    this.previewState = 'loading';
    this.previewTimer = setTimeout(() => void this.runPreview(), previewDelay);
  }

  async save() {
    const draft = this.draft;
    if (!draft || this.busy) return;
    const name = draft.name.trim();
    this.saveIssues = [];
    this.saveError = '';
    if (!name || name.length > 64) {
      this.saveIssues = [{ code: 'invalid_name', severity: 'error', field: 'name', detail: 'Enter a name of 1 to 64 characters.' }];
      return;
    }
    const body: Schema['NamingSchemeInput'] = {
      name,
      kind: this.kind,
      templates: requestTemplates(draft.templates, this.kind),
      options: requestOptions(draft.options, this.kind)
    };
    this.busy = 'save';
    this.notice = '';
    this.error = '';
    try {
      if (draft.mode === 'create') {
        const { data } = await this.call(this.api.POST('/api/v1/naming/schemes', { body }));
        this.notice = `Created ${quoted(data.name)}.`;
      } else {
        const { data } = await this.call(this.api.PUT('/api/v1/naming/schemes/{schemeId}', {
          params: { path: { schemeId: draft.id! }, header: { 'If-Match': draft.etag ?? `"${draft.version}"` } },
          body
        }));
        this.notice = `Saved ${quoted(data.name)}.`;
      }
      this.resetEditor();
    } catch (error) {
      if (error instanceof APIError && error.status === 412) {
        this.busy = '';
        await this.reloadDraft();
        this.conflict = 'This scheme was changed in another tab or session after you opened it, so your changes ' +
          'were not saved. The latest version is loaded below; make your changes again and save.';
      } else if (error instanceof APIError && error.status === 422) {
        const issues = problemIssues(error.problem);
        this.saveIssues = issues;
        this.saveError = issues.length ? 'The server rejected the scheme. Fix the issues shown for each field.' : describe(error);
      } else if (error instanceof APIError && error.status === 409) {
        this.saveIssues = [{ code: 'name_exists', severity: 'error', field: 'name', detail: 'A scheme with this name already exists.' }];
      } else if (error instanceof APIError && error.status === 404) {
        this.stale = 'This scheme was deleted in another tab or session.';
      } else {
        this.handle(error, (message) => { this.saveError = message; });
      }
    } finally {
      this.busy = '';
      void this.refresh();
    }
  }

  requestDelete(id: string) {
    this.confirmingDelete = id;
    this.deleteError = undefined;
  }

  cancelDelete() {
    this.confirmingDelete = '';
  }

  async confirmDelete(scheme: Scheme) {
    this.confirmingDelete = '';
    await this.run(`delete:${scheme.id}`, async () => {
      await this.call(this.api.DELETE('/api/v1/naming/schemes/{schemeId}', {
        params: { path: { schemeId: scheme.id } }
      }));
      if (this.draft?.id === scheme.id) this.resetEditor();
      this.notice = `Deleted ${quoted(scheme.name)}.`;
    }, (error) => {
      if (error instanceof APIError && error.status === 409) {
        this.deleteError = {
          id: scheme.id,
          message: `${quoted(scheme.name)} is assigned to the library root or a series, so it cannot be deleted. ` +
            'Select another scheme or reset the library root to the built-in scheme first.'
        };
        return true;
      }
      return false;
    });
  }

  async saveAssignment(reset = false) {
    const schemeId = reset || this.selection === this.builtinId ? null : this.selection;
    await this.run('assignment', async () => {
      const { data } = await this.call(this.api.PUT('/api/v1/naming/assignment', {
        params: { query: { kind: this.kind } }, body: { schemeId }
      }));
      this.assignment = data;
      this.selection = this.assignedId;
      this.notice = data.schemeId
        ? `The library root now uses ${quoted(this.schemeName(data.schemeId))}.`
        : 'The library root now uses the built-in scheme.';
    });
  }

  async loadPlan() {
    if (this.planLoading) return;
    this.planLoading = true;
    this.planError = '';
    try {
      const { data } = await this.call(this.api.GET('/api/v1/naming/rename-plan'));
      this.plan = data;
    } catch (error) {
      this.handle(error, (message) => { this.planError = message; });
    } finally {
      this.planLoading = false;
    }
  }

  /** Apply every `rename` entry; the server re-plans and skips anything that changed since. */
  async applyPlan() {
    if (this.applying) return;
    this.applying = true;
    this.confirmingApply = false;
    this.planError = '';
    try {
      const { data } = await this.call(this.api.POST('/api/v1/naming/rename-plan/apply', { body: {} }));
      this.applyResult = data;
    } catch (error) {
      this.handle(error, (message) => { this.planError = message; });
    } finally {
      this.applying = false;
    }
    await this.loadPlan();
  }

  async importFromRadarr(acceptDefaults = false) {
    const name = this.radarrName.trim();
    this.radarrError = '';
    if (!name || name.length > 64) {
      this.radarrError = 'Enter a scheme name of 1 to 64 characters.';
      return;
    }
    if (!acceptDefaults) {
      this.radarrResult = undefined;
      this.radarrPending = [];
    }
    await this.run('radarr', async () => {
      const { data } = await this.call(this.api.POST('/api/v1/naming/schemes/from-settings-preview', {
        body: { name, acceptDefaults }
      }));
      this.radarrResult = data;
      this.radarrPending = [];
      this.notice = `Created ${quoted(data.scheme.name)} from the Radarr naming settings.`;
    }, (error) => {
      if (error instanceof APIError && error.status === 422 && error.problem?.code === 'naming_fields_manual') {
        this.radarrPending = error.problem.fields?.length
          ? error.problem.fields
          : [{ target: 'naming', status: 'manual', detail: describe(error) }];
        return true;
      }
      if (error instanceof APIError && error.status === 409) {
        this.radarrError = 'A scheme with this name already exists. Choose another name.';
        return true;
      }
      if (error instanceof APIError && error.status < 500 && error.status !== 401 && !unavailable(error)) {
        this.radarrError = describe(error);
        return true;
      }
      return false;
    });
  }

  cancelRadarrImport() {
    this.radarrPending = [];
    this.radarrResult = undefined;
    this.radarrError = '';
  }

  /** Forget everything, for example after sign-out. */
  clear() {
    this.generation++;
    clearTimeout(this.eventTimer);
    this.resetEditor();
    this.state = 'idle';
    this.busy = '';
    this.notice = '';
    this.error = '';
    this.loadErrors = [];
    this.schemes = [];
    this.assignment = undefined;
    this.selection = this.builtinId;
    this.confirmingDelete = '';
    this.deleteError = undefined;
    this.radarrResult = undefined;
    this.radarrPending = [];
    this.radarrError = '';
    this.plan = undefined;
    this.planError = '';
    this.applyResult = undefined;
    this.confirmingApply = false;
  }

  private draftFrom(scheme: Scheme, response: Response): Draft {
    return {
      mode: 'edit',
      id: scheme.id,
      etag: etagOf(response, scheme),
      version: scheme.version,
      name: scheme.name,
      templates: { ...scheme.templates },
      options: { ...scheme.options }
    };
  }

  private resetEditor() {
    clearTimeout(this.previewTimer);
    this.previewAbort?.abort();
    this.previewSeq++;
    this.draft = undefined;
    this.preview = undefined;
    this.previewState = 'idle';
    this.previewError = '';
    this.saveIssues = [];
    this.saveError = '';
    this.conflict = '';
    this.stale = '';
  }

  private checkStale() {
    const draft = this.draft;
    if (draft?.mode !== 'edit') return;
    const current = this.schemes.find((scheme) => scheme.id === draft.id);
    if (!current) {
      this.stale = 'This scheme was deleted in another tab or session.';
    } else if (current.version !== draft.version) {
      this.stale = 'This scheme was changed in another tab or session after you opened it. ' +
        'Saving now will be rejected; load the latest version first.';
    } else {
      this.stale = '';
    }
  }

  private async runPreview() {
    const draft = this.draft;
    if (!draft) return;
    this.previewAbort?.abort();
    const abort = new AbortController();
    this.previewAbort = abort;
    const sequence = ++this.previewSeq;
    const body: Schema['NamingPreviewRequest'] = {
      kind: this.kind,
      templates: requestTemplates(draft.templates, this.kind),
      options: requestOptions(draft.options, this.kind)
    };
    try {
      const { data } = await this.call(this.api.POST('/api/v1/naming/preview', { body, signal: abort.signal }));
      if (sequence !== this.previewSeq) return;
      this.preview = data;
      this.previewState = 'ready';
      this.previewError = '';
    } catch (error) {
      if (sequence !== this.previewSeq || abort.signal.aborted || aborted(error)) return;
      this.previewState = 'error';
      this.handle(error, (message) => { this.previewError = message; });
    }
  }

  private async run(action: string, work: () => Promise<void>, expected?: (error: unknown) => boolean) {
    if (this.busy) return;
    this.busy = action;
    this.notice = '';
    this.error = '';
    this.deleteError = undefined;
    try {
      await work();
    } catch (error) {
      if (!expected?.(error)) this.handle(error, (message) => { this.error = message; });
    } finally {
      this.busy = '';
    }
    void this.refresh();
  }

  private handle(error: unknown, show: (message: string) => void) {
    if (error instanceof APIError && error.status === 401) {
      this.unauthenticated();
    } else if (unavailable(error)) {
      this.state = 'unavailable';
    } else {
      show(describe(error));
    }
  }

  private async call<T>(pending: Promise<Result<T>>): Promise<{ data: T; response: Response }> {
    const { data, error, response } = await pending;
    if (!response.ok) throw new APIError(response.status, error);
    return { data: data as T, response };
  }
}
