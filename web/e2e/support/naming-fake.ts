import type { BrowserContext, Route } from '@playwright/test';
import type { components } from '../../src/lib/schema';

type Schema = components['schemas'];
type Scheme = Schema['NamingScheme'];
type Issue = Schema['NamingIssue'];

const builtin: Scheme = {
  id: 'builtin:movie', kind: 'movie', name: 'Built-in', builtin: true, version: 1,
  templates: { containerFolder: '{Movie Title} ({Release Year})', file: '{Movie Title} ({Release Year})' },
  options: { rename: true, colonMode: 'smart', illegalMode: 'replace' }
};

const tvBuiltin: Scheme = {
  id: 'builtin:tv', kind: 'tv', name: 'Built-in', builtin: true, version: 1,
  templates: { containerFolder: '{Series Title}', file: '{Series Title} - S{season:00}E{episode:00} - {Episode Title}' },
  options: { rename: true, colonMode: 'smart', illegalMode: 'replace' }
};

const samples = [
  { title: 'Lantern Harbor', year: 2024, source: 'sample' as const },
  { title: 'Signal: Northbound', year: 2019, source: 'sample' as const }
];

const fileTokens = new Set(['qualityfull', 'qualitytitle', 'mediainfovideocodec', 'originaltitle', 'originalfilename']);
const colon: Record<Schema['NamingOptions']['colonMode'], string> = {
  delete: '', dash: '-', space_dash: ' -', space_dash_space: ' - ', smart: ' - ', custom: ''
};

function key(token: string) {
  return token.toLowerCase().replace(/[^a-z0-9]/g, '');
}

/**
 * An in-memory stand-in for the naming API (docs/design/naming-schemes-increment.md),
 * routed in the browser so the naming UI can be exercised before the Go backend
 * lands. It renders a small token subset; it is not the renderer.
 */
export class FakeNamingAPI {
  readonly requests: string[] = [];
  private schemes = new Map<string, Scheme>();
  private assigned: string | null = null;
  private next = 1;
  /** Media file ids renamed by apply, mapped to their new path. */
  private renamed = new Map<number, string>();

  constructor(private readonly radarrOrigin: string) {}

  async install(context: BrowserContext, origin: string) {
    await context.route(`${origin}/api/v1/naming/**`, (route) => this.handle(route));
  }

  add(input: Schema['NamingSchemeInput'], sourcePreset?: Schema['NamingPresetSource']) {
    const now = new Date().toISOString();
    const scheme: Scheme = {
      id: `ns_fake${this.next++}`, kind: input.kind ?? 'movie', builtin: false, version: 1, createdAt: now, updatedAt: now,
      name: input.name, templates: { ...input.templates }, options: { ...input.options },
      ...(sourcePreset ? { sourcePreset } : {})
    };
    this.schemes.set(scheme.id, scheme);
    return scheme;
  }

  private list(kind: Scheme['kind'] = 'movie') {
    const stored = [...this.schemes.values()].filter((scheme) => scheme.kind === kind);
    return [kind === 'tv' ? tvBuiltin : builtin, ...stored.sort((a, b) => a.name.localeCompare(b.name))];
  }

  private effective() {
    return (this.assigned && this.schemes.get(this.assigned)) || builtin;
  }

  private plan(): Schema['RenamePlan'] {
    const scheme = this.effective();
    const entry = (base: Schema['RenamePlanEntry']): Schema['RenamePlanEntry'] => {
      if (base.status === 'blocked') return base;
      const currentPath = this.renamed.get(base.mediaFileId) ?? base.currentPath;
      return { ...base, currentPath, status: currentPath === base.proposedPath ? 'unchanged' : 'rename' };
    };
    return {
      schemeId: scheme.id,
      entries: [
        { mediaFileId: 1, movieId: 1, kind: 'movie', rootId: 'library', currentPath: 'Harbor Light (2019)/Harbor Light.mkv', proposedPath: 'Harbor Light (2019)/Harbor Light (2019).mkv', status: 'blocked', reason: 'adopted_read_only' },
        entry({ mediaFileId: 2, movieId: 2, kind: 'movie', rootId: 'library', schemeId: scheme.id, currentPath: 'Lantern Harbor (2024)/Lantern Harbor (2024).mp4', proposedPath: this.render(scheme, samples[0]!, '.mp4').path, status: 'rename' }),
        entry({ mediaFileId: 3, movieId: 0, kind: 'tv', rootId: 'tv', seriesId: 7, episodeIds: [71], schemeId: 'builtin:tv', currentPath: 'tvdb-101/Harbor.Signal.S01E02.mkv', proposedPath: 'tvdb-101/Season 1/Harbor Signal - S01E02 - Low Tide.mkv', status: 'rename' }),
        { mediaFileId: 4, movieId: 0, kind: 'tv', rootId: 'tv', seriesId: 7, episodeIds: [72], currentPath: 'tvdb-101/Harbor.Signal.S01E03.mkv', proposedPath: '', status: 'blocked', reason: 'missing' }
      ]
    };
  }

  private validate(input: Schema['NamingPreviewRequest']): Issue[] {
    const issues: Issue[] = [];
    for (const field of ['containerFolder', 'file'] as const) {
      const template = input.templates[field];
      if (!template.trim()) {
        issues.push({ code: 'empty_template', severity: 'error', field });
        continue;
      }
      if ((template.match(/\{/g) ?? []).length !== (template.match(/\}/g) ?? []).length) {
        issues.push({ code: 'stray_brace', severity: 'error', field });
      }
      for (const [, token] of template.matchAll(/\{([^{}]+)\}/g)) {
        const name = key(token!.split(':')[0]!);
        if (!['movietitle', 'releaseyear', 'moviecleantitle', 'edition', 'editiontags', 'imdbid', ...fileTokens].includes(name)) {
          issues.push({ code: 'unknown_token', severity: 'error', field, detail: `{${token}}` });
        } else if (field === 'containerFolder' && fileTokens.has(name)) {
          issues.push({ code: 'file_token_in_container', severity: 'error', field, detail: `{${token}}` });
        }
      }
    }
    const options = input.options;
    if (options.colonMode === 'custom' && (!options.colonCustom || /[/\\:]/.test(options.colonCustom))) {
      issues.push({ code: 'invalid_custom_colon', severity: 'error', field: 'options' });
    }
    return issues;
  }

  private render(input: Schema['NamingPreviewRequest'], movie: { title: string; year: number }, extension: string) {
    const warnings: string[] = [];
    const replacement = input.options.colonMode === 'custom' ? input.options.colonCustom ?? '' : colon[input.options.colonMode];
    const one = (template: string) => template.replace(/\{([^{}]+)\}/g, (_, token: string) => {
      const name = key(token.split(':')[0]!);
      const values: Record<string, string> = {
        movietitle: movie.title, moviecleantitle: movie.title.replace(/[^\w\s]/g, ''), releaseyear: String(movie.year),
        qualityfull: 'WEBDL-1080p', qualitytitle: 'WEBDL-1080p', imdbid: 'tt0000001'
      };
      const value = values[name] ?? '';
      if (!value) warnings.push('missing_value');
      return value.replaceAll(':', replacement);
    }).replace(/\s+/g, ' ').trim();
    const folder = one(input.templates.containerFolder);
    const file = input.options.rename ? one(input.templates.file) : 'Original.Release.Name';
    return { path: folder && file ? `${folder}/${file}${extension}` : '', warnings: [...new Set(warnings)] };
  }

  private async handle(route: Route) {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname.replace(/^.*\/api\/v1\/naming/, '');
    const method = request.method();
    this.requests.push(`${method} ${path}`);
    const json = (status: number, body: unknown, headers: Record<string, string> = {}) =>
      route.fulfill({ status, contentType: 'application/json', headers, body: JSON.stringify(body) });
    const problem = (status: number, code: string, detail: string, extra: Record<string, unknown> = {}) =>
      route.fulfill({
        status, contentType: 'application/problem+json',
        body: JSON.stringify({ type: `https://bonnyread.dev/problems/${code}`, title: code, status, detail, instance: 'fake', code, ...extra })
      });
    const body = () => request.postDataJSON();
    const etag = (scheme: Scheme) => ({ ETag: `"${scheme.version}"` });

    const kind = url.searchParams.get('kind') === 'tv' ? 'tv' : 'movie';
    if (path === '/schemes' && method === 'GET') return json(200, { schemes: this.list(kind) });
    if (path === '/schemes' && method === 'POST') {
      const input: Schema['NamingSchemeInput'] = body();
      const issues = this.validate(input);
      if (issues.some((issue) => issue.severity === 'error')) {
        return problem(422, 'invalid_naming_scheme', 'The scheme has validation errors.', { issues });
      }
      if (this.list(input.kind ?? 'movie').some((scheme) => scheme.name === input.name)) return problem(409, 'conflict', 'A scheme with this name exists.');
      const scheme = this.add(input);
      return json(201, scheme, etag(scheme));
    }
    if (path === '/schemes/from-settings-preview' && method === 'POST') {
      const input: Schema['NamingSchemeFromPreview'] = body();
      const manual = { target: 'naming.colonReplacementFormat', detail: 'Radarr colon format has no equivalent.' };
      if (!input.acceptDefaults) {
        return problem(422, 'naming_fields_manual', 'Some Radarr naming fields need a decision.', {
          fields: [{ target: 'naming.renameMovies', status: 'mapped' }, { ...manual, status: 'manual' }]
        });
      }
      const scheme = this.add({ name: input.name, templates: builtin.templates, options: builtin.options }, {
        source: 'radarr_settings_preview', originHost: new URL(this.radarrOrigin).host,
        appVersion: '6.4.4.10684', capturedAt: new Date().toISOString()
      });
      return json(201, {
        scheme,
        fields: [{ target: 'naming.renameMovies', status: 'mapped' }, { ...manual, status: 'defaulted', detail: 'Smart replace' }]
      }, etag(scheme));
    }
    const match = path.match(/^\/schemes\/([^/]+)$/);
    if (match) {
      const id = decodeURIComponent(match[1]!);
      const scheme = id === builtin.id ? builtin : id === tvBuiltin.id ? tvBuiltin : this.schemes.get(id);
      if (!scheme) return problem(404, 'not_found', 'No such scheme.');
      if (method === 'GET') return json(200, scheme, etag(scheme));
      if (scheme.builtin) return problem(405, 'method_not_allowed', 'The built-in scheme is read-only.');
      if (method === 'PUT') {
        if (request.headers()['if-match'] !== `"${scheme.version}"`) {
          return problem(412, 'precondition_failed', 'The scheme changed since it was read.');
        }
        const input: Schema['NamingSchemeInput'] = body();
        const issues = this.validate(input);
        if (issues.some((issue) => issue.severity === 'error')) {
          return problem(422, 'invalid_naming_scheme', 'The scheme has validation errors.', { issues });
        }
        Object.assign(scheme, {
          name: input.name, templates: input.templates, options: input.options,
          version: scheme.version + 1, updatedAt: new Date().toISOString()
        });
        return json(200, scheme, etag(scheme));
      }
      if (method === 'DELETE') {
        if (this.assigned === id) return problem(409, 'naming_scheme_assigned', 'The scheme is assigned to the library root.');
        this.schemes.delete(id);
        return route.fulfill({ status: 204 });
      }
    }
    if (path === '/preview' && method === 'POST') {
      const input: Schema['NamingPreviewRequest'] = body();
      const issues = this.validate(input);
      const valid = !issues.some((issue) => issue.severity === 'error');
      return json(200, {
        issues,
        samples: samples.map((movie) => ({ ...movie, ...(valid ? this.render(input, movie, '.mkv') : { path: '', warnings: [] }) }))
      });
    }
    if (path === '/assignment' && kind === 'tv') {
      return json(200, { scope: 'root_folder', schemeId: null, effectiveSchemeId: tvBuiltin.id });
    }
    if (path === '/assignment') {
      if (method === 'PUT') {
        const { schemeId }: Schema['NamingAssignmentInput'] = body();
        if (schemeId !== null && !this.schemes.has(schemeId)) return problem(422, 'validation_failed', 'Unknown scheme.');
        this.assigned = schemeId;
      }
      return json(200, { scope: 'root_folder', schemeId: this.assigned, effectiveSchemeId: this.effective().id });
    }
    if (path === '/rename-plan' && method === 'GET') return json(200, this.plan());
    if (path === '/rename-plan/apply' && method === 'POST') {
      const result: Schema['RenamePlanApplyResult'] = { renamed: [], skipped: [] };
      for (const entry of this.plan().entries) {
        if (entry.status !== 'rename') continue;
        this.renamed.set(entry.mediaFileId, entry.proposedPath);
        result.renamed.push({ mediaFileId: entry.mediaFileId, rootId: entry.rootId, from: entry.currentPath, to: entry.proposedPath, extras: 1 });
      }
      return json(200, result);
    }
    return problem(404, 'not_found', `Fake naming API has no ${method} ${path}.`);
  }
}
