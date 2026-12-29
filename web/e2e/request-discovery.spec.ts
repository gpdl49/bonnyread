import type { Page, Response } from '@playwright/test';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { addHarborSignal, createUser, ownerAPI, saveMetadataKeys, scopeToEmptyGroup, setRequestPolicy, signInAs } from './support/request-catalog';
import { eveningAtlas, harborSignal } from './support/tv-catalog-fixtures';
import { region } from './support/workflow';

// Requester TV discovery and the catalog handoff against the real adapter
// (internal/api/requestadapter) in the shipped binary. The built-in
// tv-hd request slot exists once a TV library is configured.
test.use({ tvMonitoring: true });

const discoveryPanel = (page: Page) => region(page, 'Find TV series to request');

/** Every call the page makes, as `METHOD path`. */
function recordCalls(page: Page) {
  const calls: string[] = [];
  page.on('request', (request) => {
    const url = new URL(request.url());
    calls.push(`${request.method()} ${url.pathname}`);
  });
  return calls;
}

async function openRequests(page: Page) {
  await page.getByRole('link', { name: 'Requests', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'My requests', level: 1 })).toBeVisible();
  await expect(discoveryPanel(page)).toBeVisible();
}

/** Searches TMDb from the discovery panel and checks one match; returns the handoff response body. */
async function check(page: Page, title: string, year: string) {
  const panel = discoveryPanel(page);
  await panel.getByLabel('Series title').fill(title);
  await panel.getByRole('button', { name: 'Search TMDb' }).click();
  const answered = page.waitForResponse((response) => /\/api\/v1\/discover\/tv\/\d+\/request-target$/.test(new URL(response.url()).pathname));
  await panel.getByRole('list', { name: 'TMDb matches to request' }).getByRole('button', { name: `Check ${title} (${year})` }).click();
  const response = await answered;
  expect(response.status()).toBe(200);
  return response.json();
}

test('a Requester without library access finds, requests and withdraws a TV series through the request routes', async ({ page, stack, playwright, browser }) => {
  const owner = await ownerAPI(playwright, stack);
  const requester = await createUser(owner, 'rhea', 'requester');
  await signIn(page, stack);
  await saveMetadataKeys(page, stack);
  // A one-season TV quota for this Requester; no route sets per-user quotas yet.
  setRequestPolicy(stack, [{ sql: "INSERT INTO request_quota (media_kind, days, unit_limit, user_id) VALUES ('tv', 7, 1, ?)", params: [requester.id] }]);

  let calls: string[] = [];
  const { context, page: rhea } = await signInAs(browser, stack, requester, (watched) => { calls = recordCalls(watched); });
  // The Requester holds no library:read: no TV library, but requests and discovery are linked.
  await expect(rhea.getByRole('link', { name: 'TV', exact: true })).toHaveCount(0);
  await openRequests(rhea);
  await expect(rhea.getByText('TV quota: 1 of 1 season left in a 7-day window')).toBeVisible();
  await expect(rhea.getByText('You have no requests.')).toBeVisible();

  // Not yet in the catalog: no handoff, and no catalog data.
  const absent = await check(rhea, harborSignal.name, harborSignal.year);
  expect(absent).toEqual({ tmdbId: '8101', slotId: 'tv-hd', status: 'not_in_catalog' });
  await expect(discoveryPanel(rhea).getByRole('status'))
    .toHaveText(`${harborSignal.name} (${harborSignal.year}): This series is not in the TV library yet. You can request it below.`);
  // Only a whole-series request by TMDb id is offered; no catalog data.
  const byProvider = region(rhea, `Request ${harborSignal.name} (${harborSignal.year})`);
  await expect(byProvider.getByRole('button', { name: 'Submit request' })).toBeVisible();

  // TMDb names no unique TheTVDB series for this one.
  expect(await check(rhea, eveningAtlas.name, eveningAtlas.year)).toMatchObject({ status: 'selection_required' });
  await expect(discoveryPanel(rhea).getByRole('status')).toContainText('An administrator must choose it before it can be requested.');

  // Once the Owner adds the series, the same check hands it off.
  await addHarborSignal(page);
  const handoff = await check(rhea, harborSignal.name, harborSignal.year);
  expect(handoff).toMatchObject({ status: 'requestable', target: { title: harborSignal.name, seasons: [{ number: 1 }] } });
  const form = region(rhea, `Request ${harborSignal.name}`);
  await expect(form.getByText('1 season counted against your quota.')).toBeVisible();
  await expect(form.getByText('1 of 1 season left in a 7-day window')).toBeVisible();

  // Replay: the first response is lost after the server stored the request; the
  // retry sends the same Idempotency-Key and gets the stored response back.
  const keys: string[] = [];
  let lost = false;
  const createPath = (url: URL) => url.pathname === '/api/v1/requests';
  await rhea.route(createPath, async (route) => {
    if (route.request().method() !== 'POST') return route.fallback();
    keys.push(route.request().headers()['idempotency-key'] ?? '');
    if (lost) return route.fallback();
    lost = true;
    const stored = await route.fetch();
    expect(stored.status()).toBe(201);
    return route.abort('failed');
  });
  await form.getByRole('button', { name: 'Submit request' }).click();
  await expect(form.getByRole('alert')).toBeVisible();
  const replayed = rhea.waitForResponse((response: Response) => response.request().method() === 'POST' && new URL(response.url()).pathname === '/api/v1/requests');
  await form.getByRole('button', { name: 'Submit request' }).click();
  const reply = await replayed;
  expect(reply.status()).toBe(201);
  expect(reply.headers()['idempotent-replayed']).toBe('true');
  expect(keys).toHaveLength(2);
  expect(keys[0]).toMatch(/^[a-f0-9]{32}$/);
  expect(keys[1]).toBe(keys[0]);
  const created = await reply.json() as { id: string; target: { entityId: string }; status: string; quotaUnits: number };
  expect(created).toMatchObject({ target: { entityId: handoff.target.entityId }, status: 'pending', quotaUnits: 1, slotId: 'tv-hd' });
  await rhea.unroute(createPath);
  await expect(form.getByRole('status').filter({ hasText: 'Request submitted for approval.' })).toBeVisible();
  await expect(form.getByText('0 of 1 season left in a 7-day window')).toBeVisible();
  const mine = form.getByRole('list', { name: `Your requests for ${harborSignal.name}` });
  await expect(mine.getByRole('listitem')).toHaveCount(1);
  await expect(mine.getByRole('listitem').getByText('Pending approval')).toBeVisible();

  // Overlap is warned before submitting and refused by the server before quota.
  await expect(form.getByRole('alert').filter({ hasText: 'You already have an active request covering some of these seasons.' })).toBeVisible();
  await expect(form.getByRole('alert').filter({ hasText: 'only 0 are left in your quota' })).toBeVisible();
  await form.getByRole('button', { name: 'Submit request' }).click();
  await expect(form.getByRole('alert').filter({ hasText: 'You already have a pending or approved request for some of these seasons.' })).toBeVisible();
  await expect(mine.getByText('Overlaps the seasons you selected.')).toBeVisible();

  // The list names the series from the handoff, without the library read.
  const list = rhea.getByRole('list', { name: 'Your requests' });
  await expect(list.getByRole('listitem').filter({ hasText: harborSignal.name }).getByText('Pending approval')).toBeVisible();
  await expectAccessible(rhea, 'requester discovery with the request form');

  // Withdrawing frees the quota.
  await form.getByRole('button', { name: `Withdraw request ${created.id}` }).click();
  await expect(form.getByRole('status').filter({ hasText: 'Request withdrawn.' })).toBeVisible();
  await expect(form.getByText('1 of 1 season left in a 7-day window')).toBeVisible();

  // Quota: with no seasons allowed, the server refuses with its figures.
  setRequestPolicy(stack, [{ sql: 'UPDATE request_quota SET unit_limit = 0 WHERE user_id = ?', params: [requester.id] }]);
  await form.getByRole('button', { name: 'Submit request' }).click();
  await expect(form.getByRole('alert').filter({ hasText: 'This request exceeds your TV quota: 0 of 0 seasons used, 0 left.' })).toBeVisible();

  // A slot that does not list the Requester's role.
  setRequestPolicy(stack, [{ sql: "UPDATE slot_definitions SET requestable_by = '[\"member\"]' WHERE id = 'tv-hd'" }]);
  expect(await check(rhea, harborSignal.name, harborSignal.year)).toEqual({ tmdbId: '8101', slotId: 'tv-hd', status: 'slot_not_requestable' });
  await expect(discoveryPanel(rhea).getByRole('status')).toContainText('Your role cannot request TV series in this quality slot.');
  await expect(rhea.getByRole('button', { name: 'Submit request' })).toHaveCount(0);

  // Discovery never touched the TV library routes.
  expect(calls.filter((call) => /^\w+ \/api\/v1\/tv\//.test(call))).toEqual([]);
  expect(calls).toContain('GET /api/v1/discover/tv/search');
  await context.close();
});

test('a hidden scope looks absent and a principal without request:create gets no discovery', async ({ page, stack, playwright, browser }) => {
  const owner = await ownerAPI(playwright, stack);
  const scoped = await createUser(owner, 'sol', 'requester');
  await scopeToEmptyGroup(owner, scoped, 'requester');
  const viewer = await createUser(owner, 'vic', 'viewer');
  await signIn(page, stack);
  await saveMetadataKeys(page, stack);

  // Before the series exists, then after: the scoped Requester gets the same answer.
  const { context: solContext, page: sol } = await signInAs(browser, stack, scoped);
  await openRequests(sol);
  const absent = await check(sol, harborSignal.name, harborSignal.year);
  await addHarborSignal(page);
  const hidden = await check(sol, harborSignal.name, harborSignal.year);
  expect(hidden).toEqual(absent);
  expect(hidden).toEqual({ tmdbId: '8101', slotId: 'tv-hd', status: 'not_in_catalog' });
  // The offer to request by TMDb id is the same one an absent series gets.
  await expect(region(sol, `Request ${harborSignal.name} (${harborSignal.year})`).getByText('The whole series is requested.')).toBeVisible();
  await solContext.close();

  // A Viewer can read requests but not create them: no discovery panel and no discovery calls.
  let calls: string[] = [];
  const { context: vicContext, page: vic } = await signInAs(browser, stack, viewer, (watched) => { calls = recordCalls(watched); });
  await vic.getByRole('link', { name: 'Requests', exact: true }).click();
  await expect(vic.getByRole('heading', { name: 'My requests', level: 2 })).toBeVisible();
  await expect(discoveryPanel(vic)).toHaveCount(0);
  expect(calls.filter((call) => call.includes('/api/v1/discover/'))).toEqual([]);
  await vicContext.close();
});
