import type { Page, Request } from '@playwright/test';
import type { Schema } from '../src/lib/api';
import { FakeRequests, assertAdvertisedMatchesDrafts, isRequestPath } from './support/fake-requests';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { addHarborSignal, createUser, ownerAPI, saveMetadataKeys, signInAs } from './support/request-catalog';
import type { Stack } from './support/stack';
import { harborSignal } from './support/tv-catalog-fixtures';
import { region } from './support/workflow';

function recordRequestCalls(page: Page) {
  const seen: string[] = [];
  page.on('request', (request: Request) => {
    const url = new URL(request.url());
    if (isRequestPath(url.pathname)) seen.push(`${request.method()} ${url.pathname}`);
  });
  return seen;
}

/** Every request and discovery operation of the published contract (api/openapi.yaml). */
const requestOperations = [
  'approveUserRequest', 'createUserRequest', 'declineUserRequest', 'deleteRequestQuotaDefault', 'deleteUserQuotaOverride',
  'discoverMovies', 'discoverTV', 'getMyRequestQuota', 'getRequestQuotaDefault', 'getSlotRequestRights', 'getTVRequestTarget',
  'getUserQuotaOverride', 'getUserRequest', 'getUserRequestQuota', 'listMovieDiscovery', 'listMyRequestSlots', 'listRelatedMovies', 'listRelatedTV',
  'listTVDiscovery', 'listUserRequests', 'putRequestQuotaDefault', 'putSlotRequestRights', 'putUserQuotaOverride', 'retryUserRequest',
  'searchRequestableTV', 'withdrawUserRequest'
];
const httpMethods = new Set(['get', 'put', 'post', 'delete', 'options', 'head', 'patch', 'trace']);

async function openHarborSignal(page: Page, stack: Stack) {
  await signIn(page, stack);
  await saveMetadataKeys(page, stack);
  await addHarborSignal(page);
}

test('the published app serves the request operations and shows request controls by permission', async ({ page, stack, playwright, browser }) => {
  // The real binary advertises every request operation in its live document.
  await openHarborSignal(page, stack);
  const contract = await (await page.request.get('/api/v1/openapi.json')).json() as
    { paths: Record<string, Record<string, { operationId?: string }>>; webhooks?: Record<string, unknown> };
  const advertised = Object.entries(contract.paths).filter(([path]) => isRequestPath(path))
    .flatMap(([, item]) => Object.entries(item).filter(([method]) => httpMethods.has(method))
      .map(([, operation]) => operation.operationId)).sort();
  expect(advertised).toEqual(requestOperations);
  expect(Object.keys(contract.webhooks ?? {})).toContain('requestFulfilmentFailed');

  // The Owner gets requests, the review queue and the policy panel.
  await page.getByRole('link', { name: 'Requests', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'My requests', level: 1 })).toBeVisible();
  await expect(page.getByText('Requests are not available on this server.')).toHaveCount(0);
  await expect(region(page, 'Requests to review')).toBeVisible();
  await expect(region(page, 'Request policy')).toBeVisible();
  const quota = await page.request.get('/api/v1/users/me/quota');
  expect(quota.status(), await quota.text()).toBe(200);

  // A Requester, who has no library access, gets requests and discovery, but
  // no review queue or policy panel, and the server refuses those reads.
  const owner = await ownerAPI(playwright, stack);
  const requester = await createUser(owner, 'rowan', 'requester');
  let theirs: string[] = [];
  const { context, page: other } = await signInAs(browser, stack, requester, (watched) => { theirs = recordRequestCalls(watched); });
  await other.getByRole('link', { name: 'Requests', exact: true }).click();
  await expect(other.getByRole('heading', { name: 'My requests', level: 1 })).toBeVisible();
  await expect(region(other, 'Find TV series to request')).toBeVisible();
  await expect(other.getByText('You have no requests.')).toBeVisible();
  await expect(region(other, 'Requests to review')).toHaveCount(0);
  await expect(region(other, 'Request policy')).toHaveCount(0);
  expect(theirs).toContain('GET /api/v1/requests');
  for (const path of ['/api/v1/request-quota-defaults/global/tv', `/api/v1/users/${requester.id}/quota-overrides/tv`]) {
    const denied = await other.request.get(path);
    expect(denied.status(), path).toBe(403);
    expect((await denied.json()).code).toBe('forbidden');
  }
  const approval = await other.request.post('/api/v1/requests/1/approve',
    { headers: { Origin: stack.origin, 'If-Match': '"x"', 'Idempotency-Key': 'denied-approval' } });
  expect(approval.status()).toBe(403);
  await context.close();

  // Without credentials every request operation answers 401.
  const anonymous = await playwright.request.newContext({ baseURL: stack.origin });
  for (const path of ['/api/v1/requests', '/api/v1/users/me/quota', '/api/v1/discover/tv/search?q=harbor']) {
    expect((await anonymous.get(path)).status(), path).toBe(401);
  }
  await anonymous.dispose();
  await owner.dispose();
});

test('advertised operations stay hidden without request permissions', async ({ page, stack }) => {
  const seen = recordRequestCalls(page);
  await page.route('**/api/v1/auth/me', async (route) => {
    const response = await route.fetch();
    const principal: Schema['Principal'] = await response.json();
    await route.fulfill({ response, json: { ...principal, permissions: ['library:*', 'credential:*', 'settings:read'] } });
  });
  const fake = new FakeRequests('unused', () => []);
  await fake.install(page);
  await openHarborSignal(page, stack);
  await expect(region(page, `Request ${harborSignal.name}`)).toHaveCount(0);
  await expect(page.getByRole('link', { name: 'Requests', exact: true })).toHaveCount(0);
  expect(seen).toEqual([]);
});

test.describe('TV requests against the contract fake', () => {
  test.beforeAll(assertAdvertisedMatchesDrafts);

  test('request seasons, see quota and overlap feedback, follow fulfilment and withdraw', async ({ page, stack }) => {
    // Invented extra seasons so that selection, specials and quota units are exercised.
    let seasons: Schema['TVSeason'][] = [];
    await page.route(/\/api\/v1\/tv\/series\/\d+$/, async (route) => {
      const response = await route.fetch();
      const details: Schema['TVSeriesDetails'] = await response.json();
      seasons = [
        { id: '990000', title: 'Specials', number: 0, episodes: [] },
        ...details.seasons,
        { id: '990002', title: 'Season 2', number: 2, episodes: [] }
      ];
      await route.fulfill({ response, json: { ...details, seasons } });
    });
    const fake = new FakeRequests('', () => seasons);
    await fake.install(page);

    await openHarborSignal(page, stack);
    const owner: Schema['Principal'] = await (await page.request.get('/api/v1/auth/me')).json();
    fake.userId = owner.user.id;
    const form = region(page, `Request ${harborSignal.name}`);
    const season1 = seasons.find(({ number }) => number === 1)!;
    await expect(form.getByText('3 of 3 seasons left in a 7-day window')).toBeVisible();
    await expect(form.getByText('2 seasons counted against your quota.')).toBeVisible();
    await form.getByLabel('Include specials').check();
    await expect(form.getByText('3 seasons counted against your quota.')).toBeVisible();

    // Submit one season.
    await form.getByLabel('Selected seasons').check();
    await form.getByLabel(season1.title, { exact: true }).check();
    const created = page.waitForRequest((request) => request.method() === 'POST' && new URL(request.url()).pathname.endsWith('/api/v1/requests'));
    await form.getByRole('button', { name: 'Submit request' }).click();
    const body = (await created).postDataJSON();
    expect(body).toEqual({ target: { entityId: expect.stringMatching(/^\d+$/), childEntityIds: [season1.id] }, slotId: 'tv-hd',
      includeSpecials: false, preset: 'all', searchOnFulfil: false });
    expect((await created).headers()['idempotency-key']).toMatch(/^[a-f0-9]{32}$/);
    await expect(form.getByRole('status').filter({ hasText: 'Request submitted for approval.' })).toBeVisible();
    const mine = form.getByRole('list', { name: `Your requests for ${harborSignal.name}` });
    const first = mine.getByRole('listitem').filter({ hasText: season1.title });
    await expect(first.getByText('Pending approval')).toBeVisible();
    await expect(form.getByText('2 of 3 seasons left in a 7-day window')).toBeVisible();
    const [request] = fake.requests;

    // Overlap: warned before submitting, refused by the server, and the overlapping request is marked.
    await form.getByLabel(season1.title, { exact: true }).check();
    await expect(form.getByRole('alert').filter({ hasText: 'You already have an active request covering some of these seasons.' })).toBeVisible();
    await form.getByRole('button', { name: 'Submit request' }).click();
    await expect(form.getByRole('alert').filter({ hasText: 'You already have a pending or approved request for some of these seasons.' })).toBeVisible();
    await expect(first.getByText('Overlaps the seasons you selected.')).toBeVisible();
    await form.getByLabel(season1.title, { exact: true }).uncheck();

    // Quota: warned before submitting and refused with the server's figures.
    fake.quota = { ...fake.quota, used: 2, remaining: 1, resetsAt: '2026-12-29T10:00:00Z' };
    await page.reload();
    await region(page, 'TV series').getByRole('button', { name: `Open ${harborSignal.name}` }).click();
    await expect(form.getByText('1 of 3 seasons left in a 7-day window')).toBeVisible();
    await form.getByLabel('Selected seasons').check();
    await form.getByLabel('Season 2', { exact: true }).check();
    await form.getByLabel('Specials', { exact: true }).check();
    await expect(form.getByRole('alert').filter({ hasText: 'only 1 are left in your quota' })).toBeVisible();
    await form.getByRole('button', { name: 'Submit request' }).click();
    await expect(form.getByRole('alert').filter({ hasText: 'This request exceeds your TV quota: 2 of 3 seasons used, 1 left.' })).toBeVisible();

    // A transient failure keeps the Idempotency-Key for the retry.
    fake.quota = { ...fake.quota, used: 1, remaining: 2 };
    fake.failNextCreate = { status: 503, code: 'service_unavailable', detail: 'Try again.' };
    const keysBefore = fake.createKeys.length;
    await form.getByRole('button', { name: 'Submit request' }).click();
    await expect(form.getByRole('alert').filter({ hasText: 'Try again.' })).toBeVisible();
    await form.getByRole('button', { name: 'Submit request' }).click();
    await expect(form.getByRole('status').filter({ hasText: 'Request submitted for approval.' })).toBeVisible();
    const retried = fake.createKeys.slice(keysBefore);
    expect(retried).toHaveLength(2);
    expect(retried[0]).toBe(retried[1]);
    await expect(mine.getByRole('listitem')).toHaveCount(2);

    // Fulfilment status follows the request's ETag.
    fake.approve(request!.id, { state: 'waiting', reason: 'storage_unavailable', jobId: '41' });
    await form.getByRole('button', { name: `Refresh status of request ${request!.id}` }).click();
    await expect(first.getByText('Approved', { exact: true })).toBeVisible();
    await expect(first.getByText('Waiting to be fulfilled')).toBeVisible();
    await expect(first.getByText('Waiting for the library folder to become available.')).toBeVisible();
    const revalidated = page.waitForRequest((sent) => sent.method() === 'GET' && sent.url().endsWith(`/api/v1/requests/${request!.id}`));
    await form.getByRole('button', { name: `Refresh status of request ${request!.id}` }).click();
    expect((await revalidated).headers()['if-none-match']).toBe(`"r${request!.id}v2"`);
    await expect(form.getByRole('status').filter({ hasText: 'Request status is unchanged.' })).toBeVisible();
    await expectAccessible(page, 'TV series with the request form');

    // Withdraw: a stale ETag is refused, the current one is used next time.
    fake.staleBeforeWithdraw.add(request!.id);
    await form.getByRole('button', { name: `Withdraw request ${request!.id}` }).click();
    await expect(form.getByRole('alert').filter({ hasText: 'This request changed since it was loaded.' })).toBeVisible();
    await form.getByRole('button', { name: `Withdraw request ${request!.id}` }).click();
    await expect(form.getByRole('status').filter({ hasText: 'Request withdrawn.' })).toBeVisible();
    await expect(first.getByText('Withdrawn', { exact: true }).first()).toBeVisible();
    await expect(form.getByRole('button', { name: `Withdraw request ${request!.id}` })).toHaveCount(0);
    expect(fake.withdrawals.map(({ ifMatch }) => ifMatch)).toEqual([`"r${request!.id}v2"`, `"r${request!.id}v3"`]);
    expect(fake.withdrawals[0]!.key).toMatch(/^[a-f0-9]{32}$/);

    // The requests view lists the same requests with their series title and quota.
    await page.getByRole('link', { name: 'Requests', exact: true }).click();
    await expect(page.getByRole('heading', { name: 'My requests', level: 1 })).toBeVisible();
    const list = page.getByRole('list', { name: 'Your requests' });
    await expect(list.getByRole('listitem')).toHaveCount(2);
    await expect(list.getByRole('listitem').filter({ hasText: `${harborSignal.name} · 2 seasons` }).getByText('Pending approval')).toBeVisible();
    await expect(page.getByText('TV quota: 1 of 3 seasons left in a 7-day window')).toBeVisible();
    // The fake advertises no discovery operations, so the page offers no TMDb search.
    await expect(region(page, 'Find TV series to request')).toHaveCount(0);
    await expectAccessible(page, 'My requests');
    expect(fake.calls.every((call) => /^(GET|POST) \/api\/v1\/(requests|users\/me\/(quota|request-slots\/tv$))/.test(call))).toBe(true);
  });
});
