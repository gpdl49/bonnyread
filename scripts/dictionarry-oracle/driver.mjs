import { spawn } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import { createInterface } from 'node:readline';
import { pathToFileURL } from 'node:url';

const [source, dotnet, assembly] = process.argv.slice(2);
const root = pathToFileURL(source + '/');
const { releases, formats, patterns } = JSON.parse(readFileSync(0, 'utf8'));
// Original language metadata, keyed by Dictionarry entity kind and TMDb ID.
const originalLanguages = new Map([
    ['movie:122', 'English'],
    ['movie:155', 'English'],
    ['movie:19995', 'English'],
    ['movie:27205', 'English'],
    ['movie:299534', 'English'],
    ['movie:693134', 'English'],
    ['series:73586', 'English'],
    ['series:97951', 'English'],
    ['series:100088', 'English'],
    ['series:118357', 'English'],
    ['series:153312', 'English'],
    ['series:157741', 'English']
]);
const originals = new Map();
const declared = new WeakMap();
for (const release of releases) {
    const original = originalLanguages.get(`${release.type}:${release.tmdbId}`);
    if (!original) process.exit(1);
    if (originals.has(release.id) || release.languages.includes('Original')) process.exit(1);
    originals.set(release.id, original);
    const languages = release.languages;
    if (release.languages.includes(original)) {
        release.languages = [...languages, 'Original'];
    }
    declared.set(release.languages, languages);
}
const child = spawn(dotnet, [assembly], {
    stdio: ['pipe', 'pipe', 'ignore'],
    env: { ...process.env, DOTNET_EnableDiagnostics: '0' }
});
const pending = [];
let failed = false;
let parserFailure = "";
function abort() {
    failed = true;
    for (const { reject } of pending.splice(0)) reject(new Error('parser exited'));
}
child.on('error', abort);
child.stdin.on('error', abort);
child.on('exit', abort);
const output = createInterface({ input: child.stdout });
output.on('line', (line) => {
    const { resolve, reject } = pending.shift();
    try {
        const result = JSON.parse(line);
        if (result.status !== 200 || result.value == null) {
            if (result.failure === 'regex timeout') parserFailure ||= 'regex timeout';
            throw new Error('parser request failed');
        }
        resolve(result.value);
    } catch (error) {
        failed = true;
        reject(error);
    }
});

function call(path, body) {
    if (failed) return Promise.reject(new Error('parser request failed'));
    return new Promise((resolve, reject) => {
        pending.push({ resolve, reject });
        child.stdin.write(JSON.stringify({ path, body }) + '\n');
    });
}

// Adapt the app framework, persistence and HTTP transport. The upstream
// route, parser client, enum mapping, filters and evaluator run unchanged.
const shims = new Map(Object.entries({
    '@sveltejs/kit': 'export const json = v => v; export const error = () => new Error("route failed");',
    '$config': 'export const config = { parserUrl: "data:text/plain,oracle" };',
    '$logger/logger.ts': 'export const logger = { warn() {}, debug() {}, info() {}, error() {} };',
    '$db/queries/parsedReleaseCache.ts': 'export const parsedReleaseCacheQueries = { get() {}, set() {} };',
    '$db/queries/patternMatchCache.ts': 'export const patternMatchCacheQueries = { getBatch: () => new Map(), setBatch() {} };',
    '$pcd/core/manager.ts': 'export const pcdManager = { getCache: () => ({}) };',
    '$pcd/entities/customFormats/index.ts': `
        export * from ${JSON.stringify(new URL('src/lib/server/pcd/entities/customFormats/evaluator.ts', root).href)};
        export const evaluateCustomFormat = (...args) => globalThis.dictionarryOracle.evaluate(...args);
        export const getAllConditionsForEvaluation = () => globalThis.dictionarryOracle.formats;
    `,
    '../../http/client.ts': 'export const BaseHttpClient = globalThis.dictionarryOracle.BaseHttpClient;'
}));

const parsed = new Map();
const releasesByParseKey = new Map(releases.map(r => [`${r.title}:${r.type}`, r]));
const traces = new WeakMap();
let evaluateCustomFormat;
const formatIds = new Map(formats.flatMap(({id, conditions}) => conditions.map(c => [c, id])));
globalThis.dictionarryOracle = {
    formats,
    evaluate(conditions, fields, title, matches, languages) {
        const result = evaluateCustomFormat(conditions, fields, title, matches, languages);
        if (languages.includes('Original')) {
            const control = evaluateCustomFormat(conditions, fields, title, matches, declared.get(languages));
            result.conditions.forEach((c,i) => {
                if (c.passes !== control.conditions[i].passes && !conditions[i].languages?.some(({name}) => name === 'Original')) {
                    throw new Error('Original changed an unrelated condition');
                }
            });
        }
        const byFormat = traces.get(languages) ?? new Map();
        byFormat.set(formatIds.get(conditions[0]), result.conditions.map(({passes}) => passes ? '1' : '0').join(''));
        traces.set(languages, byFormat);
        return result;
    },
    BaseHttpClient: class {
        async get(path) {
            if (path !== '/health') throw new Error('unexpected parser route');
            return { status: 'healthy', version: 'pinned' };
        }
        async post(path, body) {
            try {
                const result = await call(path, body);
                if (path === '/parse') {
                    if (result.title !== body.title || result.type !== body.type || !Array.isArray(result.movieTitles)) {
                        throw new Error('missing parse result');
                    }
                    parsed.set(`${body.title}:${body.type}`, result);
                } else if (path === '/match/batch') {
                    for (const text of body.texts) {
                        for (const pattern of body.patterns) {
                            if (typeof result.results?.[text]?.[pattern] !== 'boolean') {
                                throw new Error('missing pattern result');
                            }
                        }
                    }
                } else {
                    throw new Error('unexpected parser route');
                }
                return result;
            } catch (error) {
                failed = true;
                const release = releasesByParseKey.get(`${body.title}:${body.type}`);
                parserFailure ||= release ? `release ${release.id}` : 'batch pattern matching';
                throw error;
            }
        }
    }
};

registerHooks({
    resolve(specifier, context, nextResolve) {
        if (shims.has(specifier)) return { url: 'data:text/javascript,' + encodeURIComponent(shims.get(specifier)), shortCircuit: true };
        if (specifier.startsWith('$lib/')) return nextResolve(new URL('src/lib/' + specifier.slice(5), root).href, context);
        return nextResolve(specifier, context);
    }
});

let stage = 'pattern validation';
try {
    for (const [id, pattern] of patterns) {
        stage = `pattern ${id} validation`;
        if ((await call('/validate/regex', { pattern })).valid !== true) {
            throw new Error('pattern did not compile');
        }
    }
    stage = 'entity evaluation';
    ({ evaluateCustomFormat } = await import(new URL('src/lib/server/pcd/entities/customFormats/evaluator.ts', root)));
    const { POST } = await import(new URL('src/routes/quality-profiles/entity-testing/[databaseId]/evaluate/+server.ts', root));
    const { parserAvailable, evaluations } = await POST({
        params: { databaseId: '1' },
        request: { json: () => ({ releases }) }
    });
    if (failed || !parserAvailable || evaluations.length !== releases.length) {
        throw new Error('incomplete evaluation');
    }
    const byRelease = new Map(evaluations.map((evaluation) => [evaluation.releaseId, evaluation]));
    const result = [];
    for (const release of releases) {
        stage = `release ${release.id}`;
        const fields = parsed.get(`${release.title}:${release.type}`);
        const matches = byRelease.get(release.id)?.cfMatches;
        if (!fields || !matches || Object.keys(matches).length !== formats.length) {
            throw new Error('incomplete release');
        }
        const matched = [];
        for (const { id, name } of formats) {
            if (!Object.hasOwn(matches, name) || typeof matches[name] !== 'boolean') throw new Error('missing format');
            if (matches[name]) matched.push(id);
        }
        result.push({
            id: release.id,
            missingMovieTitle: release.type === 'movie' && fields.movieTitles.length === 0,
            matched,
            originalLanguage: originals.get(release.id),
            fields: byRelease.get(release.id).parsed,
            traces: Object.fromEntries(traces.get(release.languages) ?? [])
        });
    }
    process.stdout.write(JSON.stringify(result));
} catch {
    process.stdout.write(JSON.stringify({ failure: parserFailure || stage }));
    process.exitCode = 1;
} finally {
    child.stdin.end();
}
