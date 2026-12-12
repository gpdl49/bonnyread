import assert from 'node:assert/strict';
import { once } from 'node:events';
import { readFile } from 'node:fs/promises';
import { createServer } from 'node:http';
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
const contentTypes = { css: 'text/css', js: 'text/javascript', json: 'application/json' };

function needsIdempotency(path, method) {
  return method === 'POST' &&
    path !== '/api/v1/auth/login' &&
    path !== '/api/v1/library/adoption/scan' &&
    path !== '/api/v1/library/adoption/confirm';
}

function fixture(base, live) {
  let sequence = 0;
  let stream;
  let monitored = false;
  let downloads = [];
  let files = [];
  let sessionActive = true;
  let origin;
  let searchKey;
  let submissions = 0;
  const replayHeaders = [];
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
        apiVersion: '1', minClientApiVersion: '1', setupComplete: true, signInMethods: ['password'] });
    }
    if (request.method === 'POST') assert.equal(request.headers.origin, origin);
    if (path === '/api/v1/auth/login') {
      const login = await body();
      if (login.username !== 'owner' || login.password !== 'fixture-password') {
        return problem(response, 401, 'invalid_credentials', 'Invalid credentials.');
      }
      response.writeHead(204, { 'Set-Cookie': `bonnyread_session=smoke; HttpOnly; SameSite=Lax; Path=${base}/` });
      return response.end();
    }
    if (!sessionActive || request.headers.cookie !== 'bonnyread_session=smoke') {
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
    if (path === '/api/v1/items') {
      const item = { id: itemId, title, year: 2024, slot: '1080p', monitored, files };
      if (request.method === 'POST') {
        assert.deepEqual(await body(), { metadataId: 'fixture:lantern-harbor' });
        monitored = true;
        return json({ ...item, monitored }, 201);
      }
      const items = [...adoptedItems];
      if (monitored) items.unshift(item);
      return json({ items, nextCursor: null });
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
    failures, replayHeaders,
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

async function signIn(page) {
  await page.getByRole('heading', { name: 'Owner sign-in' }).waitFor();
  await page.getByLabel('Username').fill('owner');
  await page.getByLabel('Password').fill('wrong-password');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByText('Invalid credentials.').waitFor();
  await page.getByLabel('Password').fill('fixture-password');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.getByRole('heading', { name: 'Movie operations' }).waitFor();
  assert.equal(await page.evaluate(() => document.cookie), '');
  assert((await page.context().cookies()).some((cookie) => cookie.name === 'bonnyread_session' && cookie.httpOnly));
}

const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_EXECUTABLE });
try {
  const api = fixture('/media/bonnyread', true);
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  try {
    const page = await context.newPage();
    const errors = [];
    page.on('pageerror', (error) => errors.push(error));
    await page.goto(await api.start());
    await signIn(page);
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

  const fallback = fixture('', false);
  const mobile = await browser.newContext({ viewport: { width: 390, height: 844 } });
  try {
    fallback.seed();
    const page = await mobile.newPage();
    await page.goto(await fallback.start());
    await signIn(page);
    await page.getByText('Polling', { exact: true }).waitFor();
    await page.getByText('No download or import activity yet.').waitFor();
    fallback.completeImport();
    await page.getByText('journal_committed', { exact: true }).waitFor({ timeout: 10_000 });
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    fallback.expire();
    await page.getByText('Your session ended. Sign in again.').waitFor({ timeout: 10_000 });
    assert.deepEqual(fallback.failures, []);
  } finally {
    await mobile.close();
    fallback.stop();
  }
} finally {
  await browser.close();
}
console.log('Chromium smoke passed at the root and under /media/bonnyread.');
