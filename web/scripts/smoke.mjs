import assert from 'node:assert/strict';
import { once } from 'node:events';
import { readFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import AxeBuilder from '@axe-core/playwright';
import { chromium } from 'playwright-core';

const build = new URL('../build/', import.meta.url);
const shell = await readFile(new URL('index.html', build), 'utf8');
const marker = '/__BONNYREAD_BASE_PATH__';
assert(shell.includes(marker), 'Expected a build with the runtime base-path marker.');

const searchId = '00000000-0000-4000-8000-000000000001';
const itemId = 'movie-1';
const releaseId = 'accepted:1';
const title = 'Lantern Harbor';
const releaseTitle = 'Lantern Harbor 2024 1080p';
const waitingTitle = 'Winter Lighthouse';
const contentTypes = { css: 'text/css', js: 'text/javascript', json: 'application/json' };
// GET /api/v1/auth/me on a loopback-only server, where TOTP is optional (IAM-024). Permissions are the
// built-in role grants of internal/app/auth_roles.go: the desktop run signs in as an Owner (`*`, which
// the settings preview needs) and the mobile run as a Member.
function principalFor(role, id, permissions) {
  const user = { id, username: role, kind: 'human', role };
  return {
    user,
    assignments: [{ id: id.replace(/.$/, 'f'), role, source: 'manual', kinds: [], libraryGroupIds: [],
      ownership: null, createdAt: '2026-12-01T00:00:00Z' }],
    credentialKind: 'session',
    permissions,
    loopbackOnly: true,
    totp: { enrolled: false, required: false, enrolmentRequired: false, recoveryCodesRemaining: 0 }
  };
}
const principals = {
  owner: principalFor('owner', '00000000-0000-4000-8000-0000000000a1', ['*']),
  member: principalFor('member', '00000000-0000-4000-8000-0000000000b1', [
    'library:read', 'library:execute:search', 'discover:read', 'request:create', 'request:read', 'request:update',
    'issue:create', 'issue:read', 'activity:read', 'system:read:health'
  ])
};
const healthIssue = {
  id: 'downloads.client_unreachable:nzbfast', checkId: 'downloads.client', code: 'downloads.client_unreachable',
  severity: 'warning', subject: 'nzbfast', args: { client: 'nzbfast' },
  firstSeen: '2026-12-12T00:00:00Z', lastSeen: '2026-12-12T00:05:00Z'
};

const removedIssue = {
  id: 'metadata.removed_upstream:tmdb:movie:99101', checkId: 'metadata.removed_upstream',
  code: 'metadata.removed_upstream', severity: 'warning', subject: 'tmdb:movie:99101',
  args: { kind: 'movie', providerId: '99101' }, firstSeen: healthIssue.firstSeen, lastSeen: healthIssue.lastSeen
};
const relinkPreview = {
  from: '99101', to: '99102', fromTitle: title, toTitle: 'Lantern Harbour',
  fold: true, blocked: false, applied: false, preview: 'a'.repeat(64), episodes: []
};

// Mirrors the UI's permission check (src/lib/security/permissions.ts, internal/api/auth_principal.go).
function allows(grants, permission) {
  const split = (value) => {
    const [resource = '', action = '', ...facet] = value.split(':');
    return { resource, action, facet: facet.join(':') };
  };
  const wanted = split(permission);
  return grants.some((grant) => {
    if (grant === '*') return true;
    const held = split(grant);
    return held.resource === wanted.resource && (held.action === '*' || held.action === wanted.action) &&
      (held.facet === '' || held.facet === wanted.facet);
  });
}

// Every GET the dashboard issues at load, keyed by path, with the condition under which the UI may send
// it and the minimal state of a fresh movie-only install (shapes follow api/openapi/first-live.yaml).
// A request outside this table and the workflow handlers fails the smoke, and so does one the principal's
// permissions should have hidden. A new panel that reads at load must add its fixture here, or read only
// when opened.
function dashboardReads(principal) {
  const user = principal.user;
  const owner = (p) => p.user.role === 'owner' || p.permissions.includes('*');
  const grant = (permission) => (p) => allows(p.permissions, permission);
  const anyone = () => true;
  return {
    '/api/v1/auth/me': [anyone, principal],
    '/api/v1/health': [anyone, { issues: [healthIssue, removedIssue] }],
    '/api/v1/api-keys': [anyone, { items: [{
      id: `key-${user.username}`, name: 'Fixture automation', hint: 'k3y1', permissions: ['library:read'], owner: user,
      createdAt: '2026-12-01T00:00:00Z', lastUsedAt: null, expiresAt: '2027-12-01T00:00:00Z', revokedAt: null
    }] }],
    // Read by the requests probe for principals who may request. It advertises no request or TV command
    // operations, so those controls stay hidden.
    '/api/v1/openapi.json': [anyone, { openapi: '3.1.0', info: { title: 'Bonnyread', version: '0.1.0' }, paths: {} }],
    '/api/v1/users': [grant('user:read'), {
      items: [{ ...user, assignments: principal.assignments, disabled: false, createdAt: '2026-12-01T00:00:00Z',
        lastLoginAt: '2026-12-12T00:00:00Z' }]
    }],
    '/api/v1/audit-events': [grant('audit:read'), { items: [{
      id: '00000000-0000-4000-8000-0000000000c1', at: '2026-12-12T00:00:00Z',
      actor: { userId: user.id, username: user.username, credentialKind: 'session' }, action: 'auth.login',
      operationId: 'login', target: { type: 'user', id: user.id, name: user.username }, ip: '127.0.0.1',
      requestId: 'req-fixture-1', outcome: 'ok'
    }], nextCursor: null }],
    '/api/v1/library-groups': [grant('media_management:read'), { items: [] }],
    '/api/v1/root-folders': [grant('media_management:read'), { roots: [] }],
    '/api/v1/backups': [grant('system:manage'), { archives: [] }],
    '/api/v1/plugins': [grant('system:manage'), { policy: 'signed', plugins: [] }],
    '/api/v1/plugin-trust-keys': [grant('system:manage'), []],
    '/api/v1/indexers': [grant('indexer:read'), { items: [], nextCursor: null }],
    '/api/v1/indexer-catalogue': [grant('indexer:create'), {
      feedAvailable: true, feedEnabled: true, totalCount: 1,
      items: [{ id: 'harbor-fixture', name: 'Harbor Fixture', language: 'en-US', type: 'public',
        supported: true, baseUrl: 'https://tracker.invalid/', extraSearchOrigin: 'https://search.tracker.invalid',
        categories: [2000], requiredSettings: [] }]
    }],
    '/api/v1/indexer-drivers': [grant('indexer:read'), []],
    '/api/v1/irc/networks': [grant('indexer:read'), { items: [] }],
    '/api/v1/irc/definitions': [grant('indexer:read'), { items: [] }],
    '/api/v1/system/lan-access': [grant('system:read'), {
      available: false, enabled: false, port: 8787, urls: ['http://127.0.0.1:8787'], advertising: false, firewallRuleName: 'Bonnyread'
    }],
    '/api/v1/notification-event-types': [grant('notification:read'), {
      items: [{ id: 'download.grabbed', version: 'bonnyread.event/1', description: 'A release was sent to the download client.',
        dataSchema: 'https://bonnyread.invalid/schemas/download.grabbed.json', audience: 'media' }]
    }],
    '/api/v1/notification-targets': [grant('notification:read'), { items: [], nextCursor: null }],
    '/api/v1/notification-templates': [grant('notification:read'), { items: [] }],
    '/api/v1/settings/proxies': [grant('settings:read'), []],
    '/api/v1/settings/solvers': [grant('settings:read'), []],
    // Shared by Download client settings and the torrent indexer’s preferred-client picker.
    '/api/v1/settings/download-client': [grant('settings:read'), { configured: false }],
    '/api/v1/settings/download-client/path-mappings': [grant('settings:read'), { items: [] }],
    '/api/v1/settings/identity': [owner, { breachedPasswordOnlineCheck: false, bundledBreachedPasswords: 100_000, version: 1 }],
    '/api/v1/auth/oidc-providers': [owner, { items: [] }],
    '/api/v1/media-servers': [owner, { items: [] }],
    '/api/v1/auth/forward-auth': [owner, {
      enabled: false, userHeader: 'Remote-User', groupsHeader: 'Remote-Groups', emailHeader: 'Remote-Email', nameHeader: 'Remote-Name',
      matchByUsername: false, jit: false, groupRules: [], trustedProxies: [], version: 1
    }],
    '/api/v1/settings/backup': [grant('settings:read'), { externalBackupAcknowledged: false, externalBackupRequired: false, version: 1 }],
    '/api/v1/metadata/credentials': [grant('credential:read'), { sources: [] }],
    '/api/v1/library/scans': [grant('library:read'), { roots: [] }],
    '/api/v1/library/missing-files': [grant('library:read'), { files: [] }],
    '/api/v1/wanted/missing': [grant('library:read'), { items: [{
      itemSlotId: '42', itemId: '42', titleId: '42', itemKind: 'movie', mediaKind: 'movie',
      title: waitingTitle, slot: '1080p', coverage: 'none', reasons: ['awaiting_availability'],
      availabilityPending: true, minimumAvailability: 'released', availableOn: '2031-06-05T00:00:00Z'
    }], nextCursor: null }],
    '/api/v1/library/unmapped-files': [grant('library:read'), { files: [] }],
    '/api/v1/tv/library-import/proposals': [grant('library:read'), { proposals: [] }],
    [`/api/v1/items/${itemId}/grab-decisions`]: [grant('library:read'), { holds: [], decisions: [] }],
    '/api/v1/download-targets': [grant('activity:read'), { items: [], nextCursor: null }]
  };
}

function needsIdempotency(path, method) {
  return method === 'POST' &&
    path !== '/api/v1/auth/login' &&
    path !== '/api/v1/library/item-slots/17/search-again' &&
    path !== '/api/v1/metadata/relink' &&
    path !== '/api/v1/library/adoption/scan' &&
    path !== '/api/v1/library/adoption/confirm';
}

function fixture(base, live, role, insecureSessionCookie = false) {
  const cookieName = insecureSessionCookie ? 'br_session' : '__Host-br_session';
  const principal = principals[role];
  const reads = dashboardReads(principal);
  let sequence = 0;
  let stream;
  let monitored = false;
  let searchHold = true;
  let downloads = [];
  let files = [];
  let sessionActive = true;
  let origin;
  let searchKey;
  let submissions = 0;
  const replayHeaders = [];
  const readCounts = new Map();
  const jobs = new Map();
  const adoptedItems = [];
  const adoptedCandidateIds = new Set();
  const adoptionScan = {
    candidates: [
      {
        id: 'adopt-external',
        rootId: 'movies-readonly',
        path: 'Harbor Light (2019)/Harbor Light.mkv',
        sizeBytes: 2_097_152,
        title: 'Harbor Light',
        year: 2019,
        slot: '1080p',
        metadataId: 'tmdb:99101',
        match: 'external_id',
        extras: [
          { path: 'Harbor Light (2019)/Harbor Light.en.srt', kind: 'subtitle', managed: true },
          { path: 'Harbor Light (2019)/movie.nfo', kind: 'nfo', managed: false }
        ]
      },
      {
        id: 'adopt-ambiguous',
        rootId: 'movies-readonly',
        path: 'Twin Titles (2020)/Twin Titles.mkv',
        sizeBytes: 1_572_864,
        title: 'Twin Titles',
        year: 2020,
        slot: '1080p',
        match: 'ambiguous',
        metadataIds: ['tmdb:220044', 'tmdb:220045'],
        extras: []
      }
    ],
    issues: [{ rootId: 'movies-readonly', path: 'locked/read-only.mkv', code: 'unreadable' }]
  };
  const settingsPreview = {
    radarr: {
      source: 'radarr',
      version: '6.4.4.10684',
      issues: [{ endpoint: '/api/v3/qualityprofile', code: 'upstream_auth_failed' }],
      fields: [
        {
          endpoint: '/api/v3/rootfolder',
          field: 'path',
          target: 'library.roots[0].path',
          value: '/media/movies',
          status: 'mapped'
        },
        {
          endpoint: '/api/v3/notification',
          field: 'name',
          target: 'alerts.webhook.name',
          value: '(redacted)',
          status: 'manual',
          requiresCredential: true
        },
        {
          endpoint: '/api/v3/config/host',
          field: 'analyticsEnabled',
          status: 'unsupported'
        }
      ]
    },
    sonarr: {
      source: 'sonarr',
      version: '4.0.13.2931',
      issues: [{ endpoint: '/api/v3/qualityprofile', code: 'unavailable' }],
      fields: [
        {
          endpoint: '/api/v3/rootfolder',
          field: 'path',
          target: 'library.roots[0].path',
          value: '/media/tv',
          status: 'mapped'
        }
      ]
    }
  };

  function send(event) {
    if (stream) {
      stream.write(`id: ${++sequence}\nevent: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`);
    }
  }

  function createJob(type) {
    const job = {
      id: `${type}-1`, type, state: 'queued', createdAt: '2026-12-12T00:00:00Z', createdBy: 'owner',
      target: { type: 'item', id: itemId }, progress: {}, startedAt: null, finishedAt: null
    };
    jobs.set(job.id, job);
    return job;
  }

  function problem(response, status, code, detail) {
    response.writeHead(status, { 'Content-Type': 'application/problem+json' });
    response.end(JSON.stringify({ status, code, detail, title: 'Fixture request failed', type: 'about:blank', instance: '/' }));
  }

  async function serve(request, response) {
    const url = new URL(request.url, origin);
    if (url.pathname === '/favicon.ico' && request.method === 'GET') {
      response.writeHead(204);
      return response.end();
    }
    const path = url.pathname.slice(base.length);
    assert(url.pathname.startsWith(`${base}/`), `Request escaped mounted path: ${url.pathname}`);
    function json(data, status = 200, headers = {}) {
      response.writeHead(status, { 'Content-Type': 'application/json', ...headers });
      response.end(JSON.stringify(data));
    }
    async function body() {
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      return JSON.parse(Buffer.concat(chunks));
    }

    if (path === '/') {
      response.writeHead(200, { 'Content-Type': 'text/html' });
      return response.end(shell.replaceAll(marker, base));
    }
    if (path.startsWith('/_app/')) {
      const bytes = await readFile(new URL(path.slice(1), build));
      response.writeHead(200, { 'Content-Type': contentTypes[path.split('.').at(-1)] });
      return response.end(bytes);
    }
    if (path === '/api/v1/meta') {
      return json({ serverId: searchId, name: 'Bonnyread smoke', version: '0.1.0',
        apiVersion: '1', minClientApiVersion: '1', setupComplete: true, signInMethods: ['password'], insecureSessionCookie });
    }
    if (request.method === 'POST') assert.equal(request.headers.origin, origin);
    if (path === '/api/v1/auth/login') {
      const login = await body();
      if (login.username !== principal.user.username || login.password !== 'fixture-password') {
        return problem(response, 401, 'invalid_credentials', 'Invalid credentials.');
      }
      response.writeHead(204, { 'Set-Cookie': `${cookieName}=smoke; HttpOnly; SameSite=Lax; Path=/${insecureSessionCookie ? '' : '; Secure'}` });
      return response.end();
    }
    if (!sessionActive || request.headers.cookie !== `${cookieName}=smoke`) {
      return problem(response, 401, 'unauthenticated', 'Sign in required.');
    }
    if (needsIdempotency(path, request.method)) assert(request.headers['idempotency-key']);

    if (path === '/api/v1/events') {
      if (!live) return response.writeHead(503).end();
      replayHeaders.push(request.headers['last-event-id']);
      stream = response;
      response.on('close', () => { if (stream === response) stream = undefined; });
      response.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache' });
      response.write('retry: 200\n\n');
      if (request.headers['last-event-id']) send({ type: 'reset' });
      return;
    }
    if (request.method === 'GET' && Object.hasOwn(reads, path)) {
      const [visible, data] = reads[path];
      assert(visible(principal), `The UI read ${path} although the ${role} principal cannot see it`);
      if (path === '/api/v1/wanted/missing') {
        assert.equal(url.searchParams.get('awaitingAvailability'), 'true');
        assert.equal(url.searchParams.get('mediaKind'), 'movie');
        assert.equal(url.searchParams.get('limit'), '25');
      }
      readCounts.set(path, (readCounts.get(path) ?? 0) + 1);
      return json(data);
    }
    if (path === '/api/v1/metadata/relink' && request.method === 'POST') {
      assert.equal(role, 'owner');
      const input = await body();
      const apply = input.preview !== undefined;
      assert.deepEqual(input, { kind: 'movie', from: '99101', to: '99102',
        ...(apply ? { preview: relinkPreview.preview, confirmed: [] } : {}) });
      readCounts.set(path, (readCounts.get(path) ?? 0) + 1);
      return json({ ...relinkPreview, applied: apply });
    }
    if (path === '/api/v1/items') {
      const item = { id: itemId, title, year: 2024, slot: '1080p', monitored, searchHold, itemSlotId: 17, files };
      if (request.method === 'POST') {
        assert.deepEqual(await body(), { metadataId: 'fixture:lantern-harbor' });
        monitored = true;
        return json({ ...item, monitored }, 201);
      }
      const items = [...adoptedItems];
      if (monitored) items.unshift(item);
      return json({ items, nextCursor: null });
    }
    if (path === '/api/v1/library/item-slots/17/search-again' && request.method === 'POST') {
      searchHold = false;
      return response.writeHead(204).end();
    }
    if (path === '/api/v1/library/adoption/scan' && request.method === 'POST') {
      return json({
        candidates: adoptionScan.candidates.filter((candidate) => !adoptedCandidateIds.has(candidate.id)),
        issues: adoptionScan.issues
      });
    }
    if (path === '/api/v1/library/adoption/confirm' && request.method === 'POST') {
      const confirmation = await body();
      const candidate = adoptionScan.candidates.find((entry) => entry.id === confirmation.candidateId);
      assert(candidate, `Unknown adoption candidate ${confirmation.candidateId}`);
      if (candidate.match === 'ambiguous') {
        assert(candidate.metadataIds.includes(confirmation.metadataId), 'Ambiguous adoption requires a reviewed metadataId');
      }
      const adopted = {
        id: `adopted-${candidate.id}`,
        title: confirmation.title,
        year: confirmation.year,
        slot: confirmation.slot,
        monitored: false,
        slotPath: candidate.path.slice(0, candidate.path.lastIndexOf('/')),
        files: [{
          path: candidate.path,
          sizeBytes: candidate.sizeBytes,
          source: 'library_import',
          rootId: candidate.rootId,
          transfer: 'in_place',
          extras: candidate.extras
        }]
      };
      adoptedItems.push(adopted);
      adoptedCandidateIds.add(candidate.id);
      return json(adopted);
    }
    if (path.startsWith('/api/v1/settings/preview/')) {
      const source = path.split('/').at(-1);
      const preview = settingsPreview[source];
      if (!preview) return problem(response, 404, 'not_found', 'Unknown settings source.');
      return json(preview);
    }
    if (path === '/api/v1/searches') {
      assert.deepEqual(await body(), { itemId });
      submissions++;
      if (submissions === 1) {
        searchKey = request.headers['idempotency-key'];
        return problem(response, 503, 'provider_unavailable', 'Indexer temporarily unavailable.');
      }
      assert.equal(request.headers['idempotency-key'], searchKey);
      json({ searchId }, 202);
      send({ type: 'search.indexer_completed', searchId, indexerId: 'fixture', outcome: 'success', count: 2 });
      return;
    }
    if (path === `/api/v1/searches/${searchId}/results`) {
      if (url.searchParams.get('cursor') === 'rejected') {
        return json({ items: [{ id: 'rejected', title: 'Lantern Harbor 2024 CAM', accepted: false,
          reasons: ['quality_rejected'], slot: 'movie' }], nextCursor: null });
      }
      return json({ items: [{ id: releaseId, title: releaseTitle, accepted: true, reasons: ['profile_match'],
        slot: 'movie' }], nextCursor: 'rejected' });
    }
    if (decodeURIComponent(path) === `/api/v1/searches/${searchId}/results/${releaseId}/grab`) {
      const job = createJob('grab');
      downloads = [{ id: searchId, itemId, releaseTitle, phase: 'importing', detail: 'journal_pending', version: 1 }];
      return json(job, 202, { Location: `${base}/api/v1/jobs/${job.id}` });
    }
    if (path === '/api/v1/activity') return json({ items: downloads, nextCursor: null });
    if (request.method === 'POST' && path === `/api/v1/downloads/${searchId}/retry-import`) {
      assert(allows(principal.permissions, 'library:execute:import'));
      assert.deepEqual(await body(), { version: 3 });
      const job = createJob('retire_clean');
      job.target = { type: 'download', id: searchId };
      downloads = [{ id: searchId, itemId, releaseTitle, phase: 'imported', detail: 'journal_committed', version: 4 }];
      json(job, 202, { Location: `${base}/api/v1/jobs/${job.id}` });
      send({ type: 'resource.changed', resource: 'download', id: searchId, action: 'updated', version: 4 });
      return;
    }
    if (path === '/api/v1/library/reindex') {
      const job = createJob('reindex');
      return json(job, 202, { Location: `${base}/api/v1/jobs/${job.id}` });
    }
    if (path.startsWith('/api/v1/jobs/')) return json(jobs.get(path.split('/').at(-1)));
    throw new Error(`Unexpected request: ${request.method} ${path}`);
  }

  const failures = [];
  const server = createServer((request, response) => {
    void serve(request, response).catch((error) => {
      failures.push(error);
      if (!response.headersSent) response.writeHead(500);
      response.end();
    });
  });

  return {
    failures, replayHeaders, readCounts, principal,
    get origin() { return origin; },
    cookieName,
    async start() {
      server.listen(0, '127.0.0.1');
      await once(server, 'listening');
      origin = `http://127.0.0.1:${server.address().port}`;
      return `${origin}${base}/`;
    },
    seed() { monitored = true; },
    establishCursor() {
      send({ type: 'resource.changed', resource: 'download', id: searchId, action: 'updated', version: 1 });
      return String(sequence);
    },
    disconnect() { stream?.end(); },
    completeImport() {
      downloads = [{ id: searchId, itemId, releaseTitle, phase: 'imported', detail: 'journal_committed', version: 2 }];
    },
    blockCleanup() {
      downloads = [{ id: searchId, itemId, releaseTitle, phase: 'imported', detail: 'library_cleanup_conflict', version: 3 }];
      send({ type: 'resource.changed', resource: 'download', id: searchId, action: 'updated', version: 3 });
    },
    completeReindex() {
      Object.assign(jobs.get('reindex-1'), {
        state: 'succeeded', startedAt: '2026-12-12T00:00:01Z', finishedAt: '2026-12-12T00:00:02Z'
      });
      files = [{ path: 'Lantern Harbor (2024)/Lantern Harbor.mkv', sizeBytes: 1_048_576, source: 'reindex' }];
      send({ type: 'job', id: 'reindex-1', state: 'succeeded' });
    },
    expire() { sessionActive = false; },
    stop() { server.close(); server.closeAllConnections(); }
  };
}

// Fails the run on any browser request that leaves the fixture origin (fonts, analytics, CDNs).
async function confine(context, api, failures) {
  await context.route('**/*', (route) => {
    const url = route.request().url();
    if (new URL(url).origin === api.origin) return route.continue();
    failures.push(new Error(`Request left the fixture origin: ${route.request().method()} ${url}`));
    return route.abort('blockedbyclient');
  });
}

// The dashboard has loaded the panels that read at boot for the principal, and only those.
async function expectDashboard(page, api) {
  const health = page.locator('#health');
  await health.getByText('NZBFast is unreachable', { exact: true }).waitFor();
  await health.getByText('2 active issues', { exact: true }).waitFor();
  const keys = page.getByRole('list', { name: 'API keys' });
  await keys.locator('strong').getByText('Fixture automation', { exact: true }).waitFor();
  await keys.getByText('k3y1', { exact: true }).waitFor();
  await page.getByRole('button', { name: 'Revoke Fixture automation' }).waitFor();
  const waitingMovies = page.getByRole('region', { name: 'Wanted movies awaiting availability' });
  await waitingMovies.getByText(waitingTitle, { exact: true }).waitFor();
  await waitingMovies.getByText(/^Available on .*2031$/).waitFor();
  const owner = api.principal.user.role === 'owner';
  const expected = ['/api/v1/auth/me', '/api/v1/health', '/api/v1/api-keys', '/api/v1/openapi.json', '/api/v1/library/scans', '/api/v1/wanted/missing'];
  if (owner) {
    await page.getByRole('link', { name: 'Users', exact: true }).waitFor();
    await page.getByRole('region', { name: 'User accounts' }).getByText('owner (you)').waitFor();
    expected.push('/api/v1/users', '/api/v1/settings/identity', '/api/v1/auth/oidc-providers', '/api/v1/auth/forward-auth', '/api/v1/media-servers', '/api/v1/backups', '/api/v1/plugins', '/api/v1/plugin-trust-keys', '/api/v1/indexers');
  } else {
    assert.equal(await page.getByRole('link', { name: 'Users', exact: true }).count(), 0);
    assert.equal(await health.getByRole('button', { name: 'Re-link to another ID' }).count(), 0);
  }
  for (const path of expected) assert(api.readCounts.get(path) > 0, `Expected the dashboard to read ${path}`);
}

// Nothing may widen the page past a phone viewport, including visually-hidden text in scrolling tables.
async function expectReflow(page) {
  const overflow = await page.evaluate(() => ({ scrollWidth: document.documentElement.scrollWidth, innerWidth }));
  assert(overflow.scrollWidth <= overflow.innerWidth, `The page scrolls horizontally: ${JSON.stringify(overflow)}`);
}

async function signIn(page, username, cookieName) {
  await page.getByRole('heading', { name: 'Owner sign-in' }).waitFor();
  await page.getByLabel('Username').fill(username);
  await page.getByLabel('Password').fill('wrong-password');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByText('Invalid credentials.').waitFor();
  await page.getByLabel('Password').fill('fixture-password');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('heading', { name: 'Movie operations' }).waitFor();
  assert.equal(await page.evaluate(() => document.cookie), '');
  assert((await page.context().cookies()).some((cookie) => cookie.name === cookieName && cookie.httpOnly && cookie.path === '/' && cookie.secure === (cookieName === '__Host-br_session')));
}

const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_EXECUTABLE });
try {
  const api = fixture('/media/bonnyread', true, 'owner');
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  try {
    const entry = await api.start();
    await confine(context, api, api.failures);
    const page = await context.newPage();
    const errors = [];
    page.on('pageerror', (error) => errors.push(error));
    await page.goto(entry);
    await signIn(page, 'owner', api.cookieName);
    await expectDashboard(page, api);
    await page.getByRole('button', { name: 'Re-link to another ID' }).click();
    await page.getByLabel('Replacement TMDb ID').fill('99102');
    await page.getByRole('button', { name: 'Preview re-link' }).click();
    await page.getByText(/Media files will stay in their current locations/).waitFor();
    await page.getByRole('button', { name: 'Confirm re-link' }).click();
    await page.getByText('Re-linked to Lantern Harbour.').waitFor();
    assert.equal(api.readCounts.get('/api/v1/metadata/relink'), 2);
    await page.getByText('Live updates').waitFor();
    await page.getByRole('button', { name: 'Scan read-only roots', exact: true }).click();
    await page.getByText('unreadable', { exact: true }).waitFor();
    await page.getByText('External ID match', { exact: true }).waitFor();
    await page.getByText('Ambiguous match', { exact: true }).waitFor();
    await page.getByText('Re-entry required', { exact: true }).waitFor({ state: 'hidden' });
    await page.getByRole('button', { name: 'Radarr', exact: true }).click();
    await page.getByText('upstream_auth_failed', { exact: true }).waitFor();
    await page.getByText('Re-entry required', { exact: true }).waitFor();
    await page.getByRole('button', { name: 'Sonarr', exact: true }).click();
    await page.getByText('unavailable', { exact: true }).waitFor();
    await page.getByRole('button', { name: 'Confirm adoption', exact: true }).first().click();
    await page.getByText('Adopted Harbor Light in place.', { exact: true }).waitFor();
    await page.getByLabel('Metadata ID', { exact: false }).last().selectOption('tmdb:220044');
    await page.getByRole('button', { name: 'Confirm adoption', exact: true }).click();
    await page.getByText('Adopted Twin Titles in place.', { exact: true }).waitFor();
    await page.locator('#files').getByText('Twin Titles (2020)/Twin Titles.mkv', { exact: true }).waitFor();
    await page.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
    const resume = page.getByRole('button', { name: 'Resume automatic search' });
    await resume.click();
    await page.getByText('Automatic search resumed.', { exact: true }).waitFor();
    assert.equal(await resume.count(), 0);
    const search = page.getByRole('button', { name: 'Search releases' });
    await search.click();
    await page.getByText('Indexer temporarily unavailable.').waitFor();
    await search.click();
    await page.getByText('profile_match', { exact: true }).waitFor();
    await page.getByText('quality_rejected', { exact: true }).waitFor();
    assert.equal(await page.getByRole('button', { name: 'Grab release' }).count(), 1);
    await page.getByRole('button', { name: 'Grab release' }).click();
    await page.getByText('journal_pending', { exact: true }).waitFor();

    // The event-driven refresh proves that Chromium consumed the frame before disconnecting.
    const eventRefresh = page.waitForRequest((request) => request.url().includes('/api/v1/activity'));
    const expectedCursor = api.establishCursor();
    await eventRefresh;
    api.disconnect();
    api.completeImport();
    await page.getByText('journal_committed', { exact: true }).waitFor();
    await page.waitForFunction(() => document.querySelector('.connection')?.textContent.includes('Live updates'));
    assert.deepEqual(api.replayHeaders.slice(0, 2), [undefined, expectedCursor]);

    api.blockCleanup();
    await page.getByRole('button', { name: 'Retry cleanup', exact: true }).click();
    await page.getByText('Import retry queued.').waitFor();
    await page.getByText('journal_committed', { exact: true }).waitFor();

    await page.getByRole('button', { name: 'Reindex', exact: true }).click();
    const job = page.locator('details').filter({ hasText: 'Library reindex' });
    await job.locator('summary').click();
    await job.getByText('reindex-1', { exact: true }).waitFor();
    api.completeReindex();
    await job.getByText('succeeded', { exact: true }).waitFor();
    await page.getByText('Lantern Harbor (2024)/Lantern Harbor.mkv', { exact: true }).waitFor();

    await page.reload();
    await page.getByText('quality_rejected', { exact: true }).waitFor();
    await page.getByText('Library reindex', { exact: true }).waitFor();
    await page.getByRole('textbox', { name: 'Look up a job' }).fill('grab-1');
    await page.getByRole('button', { name: 'Look up', exact: true }).click();
    const grab = page.locator('details').filter({ hasText: 'Grab' });
    await grab.locator('summary').click();
    await grab.getByText('grab-1', { exact: true }).waitFor();
    assert.deepEqual(errors, []);
    assert.deepEqual(api.failures, []);
    if (process.env.SMOKE_SCREENSHOT) {
      await page.screenshot({ path: process.env.SMOKE_SCREENSHOT, fullPage: true });
    }
  } finally {
    await context.close();
    api.stop();
  }

  // A Member on a phone: polling fallback, import completion and session expiry.
  const fallback = fixture('', false, 'member', true);
  const mobile = await browser.newContext({ viewport: { width: 390, height: 844 } });
  try {
    fallback.seed();
    const entry = await fallback.start();
    await confine(mobile, fallback, fallback.failures);
    const page = await mobile.newPage();
    const errors = [];
    page.on('pageerror', (error) => errors.push(error));
    await page.goto(entry);
    const warning = page.getByRole('note', { name: 'Connection security' });
    await warning.waitFor();
    assert.match(await warning.textContent(), /Open Bonnyread using HTTPS/);
    await signIn(page, 'member', fallback.cookieName);
    await warning.waitFor();
    await expectDashboard(page, fallback);
    await page.getByText('Polling', { exact: true }).waitFor();
    await page.getByText('No download or import activity yet.').waitFor();
    fallback.completeImport();
    await page.getByText('journal_committed', { exact: true }).waitFor({ timeout: 10_000 });
    await expectReflow(page);
    fallback.expire();
    await page.getByText('Your session ended. Sign in again.').waitFor({ timeout: 10_000 });
    assert.deepEqual(errors, []);
    assert.deepEqual(fallback.failures, []);
  } finally {
    await mobile.close();
    fallback.stop();
  }

  // An Owner on a phone: every admin panel, including the scrolling Users and Audit tables, fits the
  // viewport and passes the e2e suite's WCAG rules.
  const ownerPhone = fixture('', false, 'owner');
  const phone = await browser.newContext({ viewport: { width: 390, height: 844 } });
  try {
    const entry = await ownerPhone.start();
    await confine(phone, ownerPhone, ownerPhone.failures);
    const page = await phone.newPage();
    const errors = [];
    page.on('pageerror', (error) => errors.push(error));
    await page.goto(entry);
    await signIn(page, 'owner', ownerPhone.cookieName);
    await expectDashboard(page, ownerPhone);
    const indexers = page.getByRole('region', { name: 'Indexers' });
    await indexers.getByRole('button', { name: 'Browse public trackers' }).click();
    const catalogue = indexers.getByRole('region', { name: 'Public tracker catalogue' });
    await catalogue.getByText('Extra search origin: https://search.tracker.invalid').waitFor();
    await catalogue.getByRole('button', { name: 'Configure Harbor Fixture' }).click();
    await catalogue.getByText('Searches also contact https://search.tracker.invalid.').waitFor();
    await catalogue.getByRole('button', { name: 'Close catalogue' }).click();
    await indexers.getByRole('button', { name: 'Add indexer' }).click();
    assert.equal(await indexers.getByText('Torrent settings', { exact: true }).count(), 0);
    const [clientSettings] = await Promise.all([
      page.waitForResponse((response) => response.request().method() === 'GET' &&
        new URL(response.url()).pathname.endsWith('/api/v1/settings/download-client')),
      indexers.getByRole('combobox', { name: 'Protocol', exact: true }).selectOption('torznab')
    ]);
    assert.equal(clientSettings.status(), 200);
    await indexers.getByText('Torrent settings', { exact: true }).click();
    const preferredClient = indexers.getByRole('combobox', { name: 'Preferred download client' });
    assert.deepEqual(await preferredClient.getByRole('option').allTextContents(), ['No preference']);
    const audit = page.getByRole('region', { name: 'Audit events' });
    await audit.getByText('auth.login', { exact: true }).waitFor();
    await expectReflow(page);
    for (const region of [page.getByRole('region', { name: 'User accounts' }), audit]) {
      assert(await region.evaluate((node) => node.scrollWidth > node.clientWidth), 'Expected the table to scroll inside its region');
    }
    const axe = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa']).analyze();
    assert.deepEqual(axe.violations.map(({ id, nodes }) => ({ id, targets: nodes.map((node) => node.target.join(' ')) })), []);
    assert.deepEqual(errors, []);
    assert.deepEqual(ownerPhone.failures, []);
  } finally {
    await phone.close();
    ownerPhone.stop();
  }
} finally {
  await browser.close();
}
console.log('Chromium smoke passed at the root and under /media/bonnyread, on desktop and phone viewports.');
