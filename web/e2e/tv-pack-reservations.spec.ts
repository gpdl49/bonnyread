import type { Page } from '@playwright/test';
import type { Schema } from '../src/lib/api';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

const path = '/api/v1/tv/pack-reservations';
const panelName = 'TV pack reservations';

async function openTV(page: Page) {
  await page.getByRole('link', { name: 'TV', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'TV library' })).toBeVisible();
  await expect(region(page, 'Wanted episodes').getByText('No episodes are wanted.')).toBeVisible();
  return region(page, panelName);
}

test('reads the empty reservation list from the server', async ({ page, stack }) => {
  await signIn(page, stack);
  const read = page.waitForResponse((response) => new URL(response.url()).pathname === path);
  const panel = await openTV(page);
  await expect(panel.getByRole('status')).toHaveText('No TV pack reservations.');
  const response = await read;
  expect(response.status()).toBe(200);
  expect(await response.json()).toEqual({ items: [], nextCursor: null });
});

test('shows holds and recovery guidance, pages by cursor and fits a narrow viewport', async ({ page, stack }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const held: Schema['TVPackReservation'] = {
    id: '0193b0c4-0000-7000-8000-000000000001',
    createdAt: '2026-12-01T08:30:00Z',
    titleSlotId: '1111111111111111111',
    seasonId: '22',
    rootFolderId: '0193b0c4-0000-7000-8000-000000000123',
    fullSeason: true,
    phase: 'submission_unknown',
    version: 2,
    recoveryReason: 'conflicting_history',
    heldClaims: [{ episode: 1, itemSlotId: '301', gain: true }, { episode: 2, itemSlotId: '302', gain: false }]
  };
  const imported: Schema['TVPackReservation'] = {
    ...held, id: '0193b0c4-0000-7000-8000-000000000002', fullSeason: false, phase: 'imported',
    recoveryReason: undefined, heldClaims: [], targetEpisodes: [1, 2],
    torrent: {
      retention: 'seeding', private: true, ratio: 0.5, seedingSeconds: 60, dataDeleted: false, noProgressSeconds: 0,
      obligation: { mode: 'time_only', minRatio: 0, minSeconds: 3600, source: 'indexer' }, obligationMet: false, remainingSeconds: 3540
    }
  };
  const pending: Schema['TVPackReservation'] = {
    ...held, id: '0193b0c4-0000-7000-8000-000000000003', phase: 'payload_ready', recoveryReason: 'import_cleanup_pending'
  };
  const reads: { method: string; cursor: string | null; limit: string | null }[] = [];
  const cursor = 'synthetic+cursor/2=';
  await page.route((url) => url.pathname === path, (route) => {
    const query = new URL(route.request().url()).searchParams;
    const after = query.get('cursor');
    reads.push({ method: route.request().method(), cursor: after, limit: query.get('limit') });
    const data: Schema['TVPackReservationPage'] = after === cursor
      ? { items: [pending, imported], nextCursor: null }
      : { items: [held], nextCursor: cursor };
    return route.fulfill({ json: data });
  });
  await signIn(page, stack);
  const panel = await openTV(page);
  const cards = panel.getByRole('list', { name: 'Reservations', exact: true }).locator(':scope > li');
  const first = cards.first();
  await expect(first).toContainText('Submission unconfirmed');
  await expect(first).toContainText('Full season pack');
  await expect(first).toContainText('reconcile the download client’s queue and history');
  await expect(first.getByRole('list', { name: 'Held episode claims' }).getByRole('listitem')).toHaveText([
    'Episode 1 · Gain · Slot 301', 'Episode 2 · No gain · Slot 302'
  ]);
  expect(reads).toEqual([{ method: 'GET', cursor: null, limit: '20' }]);

  const more = panel.getByRole('button', { name: 'Load more reservations' });
  await more.press('Enter');
  await expect(cards).toHaveCount(3);
  await expect(cards.nth(1)).toContainText('Library placement was recorded and cleanup is pending.');
  await expect(cards.nth(2)).toContainText('Partial season pack');
  await expect(cards.nth(2)).toContainText('Imported');
  await expect(cards.nth(2)).toContainText('Torrent');
  await expect(cards.nth(2)).toContainText('Target episodes: E01, E02');
  await expect(cards.nth(2).getByRole('group', { name: 'Seeding progress' })).toContainText('from the indexer');
  await expect(cards.nth(2)).toContainText('No episode claims held.');
  await expect(panel.getByRole('status')).toBeFocused();
  // Unfinished packs offer the download actions; the imported one does not.
  for (const index of [0, 1]) {
    await expect(cards.nth(index).getByRole('button')).toHaveText(['Fail pack', 'Remove pack', 'Ignore pack']);
  }
  await expect(cards.nth(2).getByRole('button')).toHaveCount(0);
  await expect(panel.getByRole('button', { name: /reservations$/ })).toHaveText(['Reload reservations']);
  await expect(panel).not.toContainText(/conflicting_history|import_cleanup_pending/);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
  expect(await panel.evaluate((element) => element.scrollWidth)).toBeLessThanOrEqual((await panel.boundingBox())!.width);
  await expectAccessible(page, 'TV pack reservations at 390px');

  await panel.getByRole('button', { name: 'Reload reservations' }).click();
  await expect(cards).toHaveCount(1);
  expect(reads).toEqual([
    { method: 'GET', cursor: null, limit: '20' },
    { method: 'GET', cursor, limit: '20' },
    { method: 'GET', cursor: null, limit: '20' }
  ]);
  expect(stack.nzbfast.adds).toEqual([]);
});

test('shows covered episodes and fails, removes or ignores a pack as a download', async ({ page, stack }) => {
  const pack: Schema['TVPackReservation'] = {
    id: '0193b0c4-0000-7000-8000-000000000005', createdAt: '2026-12-01T08:30:00Z',
    titleSlotId: '11', seasonId: '22', rootFolderId: 'synthetic-root', fullSeason: true,
    phase: 'downloading', version: 3, heldClaims: [{ episode: 1, itemSlotId: '301', gain: true }], coveredEpisodes: [2, 3]
  };
  let current = pack;
  await page.route((url) => url.pathname === path, (route) => route.fulfill({ json: { items: [current], nextCursor: null } }));
  const actions: { path: string; key: string; body: unknown }[] = [];
  let reply: (action: string) => { status: number; json: unknown } = () => ({ status: 200, json: {} });
  await page.route((url) => /^\/api\/v1\/downloads\/[^/]+\/(fail|remove|ignore)$/.test(url.pathname), (route) => {
    const request = route.request();
    const target = new URL(request.url()).pathname;
    actions.push({ path: target, key: request.headers()['idempotency-key']!, body: request.postDataJSON() });
    const { status, json } = reply(target.split('/').at(-1)!);
    return route.fulfill(status >= 400 ? { status, contentType: 'application/problem+json', json } : { status, json });
  });
  await signIn(page, stack);
  const panel = await openTV(page);
  const card = panel.getByRole('list', { name: 'Reservations', exact: true }).locator(':scope > li').first();
  await expect(card).toContainText('Covered by this pack, already satisfied: E02, E03');
  const group = card.getByRole('group', { name: `Actions for reservation ${pack.id}` });
  await expect(group.getByRole('button')).toHaveText(['Fail pack', 'Remove pack', 'Ignore pack']);

  // Failing blocklists the release without searching again; the list reloads.
  current = { ...pack, phase: 'failed', version: 4 };
  await group.getByRole('button', { name: 'Fail pack' }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Season pack failed.' })).toBeVisible();
  await expect(card.getByRole('group')).toHaveCount(0);
  expect(actions[0]).toEqual({ path: `/api/v1/downloads/${pack.id}/fail`, key: expect.stringMatching(/^[a-f0-9]{32}$/),
    body: { version: 3, blocklist: true, search: false } });

  // Removing deletes data; a stale version and a finished pack are reported in plain words.
  current = pack;
  await panel.getByRole('button', { name: 'Reload reservations' }).click();
  reply = () => ({ status: 412, json: { code: 'precondition_failed', detail: 'synthetic-private-version' } });
  await group.getByRole('button', { name: 'Remove pack' }).click();
  await expect(panel.getByRole('alert')).toHaveText('This season pack changed. Reload reservations and try again.');
  expect(actions[1]).toMatchObject({ path: `/api/v1/downloads/${pack.id}/remove`, body: { version: 3, deleteData: true } });
  reply = () => ({ status: 409, json: { code: 'conflict', detail: 'synthetic-private-phase' } });
  await group.getByRole('button', { name: 'Ignore pack' }).click();
  await expect(panel.getByRole('alert')).toHaveText('This season pack is importing or already finished. Reload to see its current state.');
  expect(actions[2]).toMatchObject({ path: `/api/v1/downloads/${pack.id}/ignore`, body: { version: 3 } });
  await expect(page.getByText(/synthetic-private/)).toHaveCount(0);
  await expectAccessible(page, 'TV pack reservation actions');
  expect(stack.nzbfast.adds).toEqual([]);
});

test('hides the panel when the server does not advertise the endpoint', async ({ page, stack }) => {
  await signIn(page, stack);
  await page.route('**/api/v1/openapi.json', (route) => route.fulfill({ json: { paths: {} } }));
  const capabilities = page.waitForResponse('**/api/v1/openapi.json');
  let reservationRequests = 0;
  page.on('request', (request) => { if (new URL(request.url()).pathname === path) reservationRequests++; });
  const panel = await openTV(page);
  await capabilities;
  await expect(panel).toHaveCount(0);
  expect(reservationRequests).toBe(0);
});

test('hides the panel without TV activity access', async ({ page, stack }) => {
  await signIn(page, stack);
  await page.route('**/api/v1/auth/me', async (route) => {
    const response = await route.fetch();
    const principal: Schema['Principal'] = await response.json();
    await route.fulfill({ response, json: { ...principal, permissions: ['library:read'] } });
  });
  let reservationRequests = 0;
  page.on('request', (request) => { if (new URL(request.url()).pathname === path) reservationRequests++; });
  const panel = await openTV(page);
  await expect(panel).toHaveCount(0);
  expect(reservationRequests).toBe(0);
});

test('clears earlier pages when the server denies a later page', async ({ page, stack }) => {
  await signIn(page, stack);
  const reservation: Schema['TVPackReservation'] = {
    id: '0193b0c4-0000-7000-8000-000000000004',
    createdAt: '2026-12-01T08:30:00Z',
    titleSlotId: '11', seasonId: '22', rootFolderId: 'synthetic-root', fullSeason: true,
    phase: 'duplicate_held', version: 1, recoveryReason: 'duplicate_unresolved', heldClaims: []
  };
  const diagnostic = 'synthetic-private-downloader-diagnostic';
  await page.route((url) => url.pathname === path, (route) => {
    if (new URL(route.request().url()).searchParams.has('cursor')) {
      return route.fulfill({ status: 403, contentType: 'application/problem+json',
        json: { code: 'forbidden', detail: diagnostic } });
    }
    return route.fulfill({ json: { items: [reservation], nextCursor: 'synthetic-next' } });
  });
  const panel = await openTV(page);
  await expect(panel.getByText('Duplicate held', { exact: true })).toBeVisible();
  await panel.getByRole('button', { name: 'Load more reservations' }).click();
  await expect(panel.getByRole('alert')).toHaveText('TV pack reservations are unavailable or outside your access.');
  await expect(panel.getByRole('list', { name: 'Reservations', exact: true })).toHaveCount(0);
  await expect(panel.getByRole('button')).toHaveCount(0);
  await expect(page.getByText(diagnostic)).toHaveCount(0);
});
