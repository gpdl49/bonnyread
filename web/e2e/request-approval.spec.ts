import { rename } from 'node:fs/promises';
import type { APIRequestContext, Page, PlaywrightWorkerArgs } from '@playwright/test';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import {
  addHarborSignal, createUser, ownerAPI, saveMetadataKeys, scopeToEmptyGroup, setRequestPolicy, signInAs, type CreatedUser
} from './support/request-catalog';
import type { Stack } from './support/stack';
import { harborSignal } from './support/tv-catalog-fixtures';
import { region } from './support/workflow';

// The approver side of staged TV requests against the real staged adapter
// (internal/requestapi) in the stagedrequests build: approve, decline with a
// reason and retry a stopped fulfilment, with real roles, library-group scope,
// stale versions and idempotent replays. The published build serves none of
// these routes (requests.spec.ts).
test.use({ stagedRequests: true, tvMonitoring: true });

type Request = { id: string; status: string; requestedBy: string; fulfilment?: { state: string; reason?: string; jobId?: string } };

/** An API client signed in as one user; unsafe requests carry the configured Origin. */
async function userAPI(playwright: PlaywrightWorkerArgs['playwright'], stack: Stack, user: CreatedUser) {
  const api = await playwright.request.newContext({ baseURL: stack.origin, extraHTTPHeaders: { Origin: stack.origin } });
  const login = await api.post('/api/v1/auth/login', { data: { username: user.username, password: user.password } });
  expect(login.status(), await login.text()).toBe(204);
  return api;
}

/** Requests the whole of Harbor Signal as the user, through the discovery handoff a Requester uses. */
async function requestHarborSignal(api: APIRequestContext) {
  const handoff = await api.get('/api/v1/discover/tv/8101/request-target?slotId=tv-hd');
  expect(handoff.status(), await handoff.text()).toBe(200);
  const { status, target } = await handoff.json() as { status: string; target: { entityId: string } };
  expect(status).toBe('requestable');
  const created = await api.post('/api/v1/requests', {
    headers: { 'Idempotency-Key': crypto.randomUUID().replaceAll('-', '') },
    data: { target: { entityId: target.entityId }, slotId: 'tv-hd', includeSpecials: false, preset: 'all', searchOnFulfil: false }
  });
  expect(created.status(), await created.text()).toBe(201);
  const body = await created.json() as Request;
  expect(body.status).toBe('pending');
  return { ...body, etag: created.headers().etag ?? '' };
}

async function readRequest(api: APIRequestContext, id: string) {
  const response = await api.get(`/api/v1/requests/${id}`);
  expect(response.status(), await response.text()).toBe(200);
  return { ...(await response.json() as Request), etag: response.headers().etag ?? '' };
}

const reviewPanel = (page: Page) => region(page, 'Requests to review');
const queueItem = (page: Page, id: string) =>
  reviewPanel(page).getByRole('list', { name: 'Requests awaiting review' }).getByRole('listitem').filter({ hasText: `Request ${id} ` });

async function openRequests(page: Page) {
  await page.getByRole('link', { name: 'Requests', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'My requests', level: 1 })).toBeVisible();
}

/** Every request:approve write the page sends, as `METHOD path`. */
function recordDecisions(page: Page) {
  const calls: string[] = [];
  page.on('request', (request) => {
    const path = new URL(request.url()).pathname;
    if (/\/api\/v1\/requests\/[^/]+\/(approve|decline|retry)$/.test(path)) calls.push(`${request.method()} ${path}`);
  });
  return calls;
}

test('a Manager approves and declines with a reason, through stale versions and a lost response', async ({ page, stack, playwright, browser }) => {
  const owner = await ownerAPI(playwright, stack);
  const [rhea, remy, rosa] = [await createUser(owner, 'rhea', 'requester'), await createUser(owner, 'remy', 'requester'), await createUser(owner, 'rosa', 'requester')];
  const manager = await createUser(owner, 'mara', 'manager');
  await signIn(page, stack);
  await saveMetadataKeys(page, stack);
  await addHarborSignal(page);
  const [rheaAPI, remyAPI, rosaAPI] = [await userAPI(playwright, stack, rhea), await userAPI(playwright, stack, remy), await userAPI(playwright, stack, rosa)];
  const stale = await requestHarborSignal(rheaAPI);
  const replayed = await requestHarborSignal(remyAPI);
  const declined = await requestHarborSignal(rosaAPI);

  const { context, page: mara } = await signInAs(browser, stack, manager);
  await openRequests(mara);
  // The Manager's own list is separate from the review queue.
  await expect(mara.getByText('You have no requests.')).toBeVisible();
  for (const request of [stale, replayed, declined]) {
    await expect(queueItem(mara, request.id).getByText('Pending approval')).toBeVisible();
    await expect(queueItem(mara, request.id).getByText(`requested by user ${request.requestedBy}`)).toBeVisible();
    // The Manager reads the TV library, so the queue names the series.
    await expect(queueItem(mara, request.id).getByText(harborSignal.name)).toBeVisible();
  }
  await expectAccessible(mara, 'approval queue');

  // Stale: the requester withdraws between the Manager's read and the approval.
  // The server refuses the old version and the queue shows the current one.
  const approvePath = (id: string) => (url: URL) => url.pathname === `/api/v1/requests/${id}/approve`;
  await mara.route(approvePath(stale.id), async (route) => {
    const current = await readRequest(rheaAPI, stale.id);
    const withdrawn = await rheaAPI.post(`/api/v1/requests/${stale.id}/withdraw`, {
      headers: { 'Idempotency-Key': crypto.randomUUID().replaceAll('-', ''), 'If-Match': current.etag }
    });
    expect(withdrawn.status(), await withdrawn.text()).toBe(200);
    return route.fallback();
  });
  const refused = mara.waitForResponse((response) => approvePath(stale.id)(new URL(response.url())));
  await queueItem(mara, stale.id).getByRole('button', { name: `Approve request ${stale.id}` }).click();
  expect((await refused).status()).toBe(412);
  await expect(reviewPanel(mara).getByRole('alert'))
    .toHaveText('This request changed since it was loaded. Review its current status and try again.');
  await expect(queueItem(mara, stale.id).getByText('Withdrawn', { exact: true })).toBeVisible();
  await expect(queueItem(mara, stale.id).getByRole('button')).toHaveCount(0);
  await mara.unroute(approvePath(stale.id));
  expect((await readRequest(rheaAPI, stale.id)).status).toBe('withdrawn');

  // Replay: the server approves, the response is lost, and the second click
  // sends the same Idempotency-Key and If-Match and gets the stored result.
  const keys: string[] = [];
  const matches: string[] = [];
  let lost = false;
  await mara.route(approvePath(replayed.id), async (route) => {
    keys.push(route.request().headers()['idempotency-key'] ?? '');
    matches.push(route.request().headers()['if-match'] ?? '');
    if (lost) return route.fallback();
    lost = true;
    const stored = await route.fetch();
    expect(stored.status()).toBe(200);
    return route.abort('failed');
  });
  await queueItem(mara, replayed.id).getByRole('button', { name: `Approve request ${replayed.id}` }).click();
  await expect(reviewPanel(mara).getByRole('alert')).toBeVisible();
  const answer = mara.waitForResponse((response) => approvePath(replayed.id)(new URL(response.url())));
  await queueItem(mara, replayed.id).getByRole('button', { name: `Approve request ${replayed.id}` }).click();
  const reply = await answer;
  expect(reply.status()).toBe(200);
  expect(reply.headers()['idempotent-replayed']).toBe('true');
  expect(keys).toHaveLength(2);
  expect(keys[0]).toMatch(/^[a-f0-9]{32}$/);
  expect(keys[1]).toBe(keys[0]);
  expect(matches[1]).toBe(matches[0]);
  expect(matches[0]).toBe(replayed.etag);
  await mara.unroute(approvePath(replayed.id));
  await expect(reviewPanel(mara).getByRole('status')).toHaveText('Request approved.');
  await expect(queueItem(mara, replayed.id).getByText('Approved', { exact: true })).toBeVisible();
  await expect(queueItem(mara, replayed.id).getByText('Fulfilled', { exact: true })).toBeVisible();
  expect(await readRequest(remyAPI, replayed.id)).toMatchObject({ status: 'approved', fulfilment: { state: 'fulfilled' } });

  // Decline with a reason; the form trims it and the requester sees it.
  const reason = 'Already on the shelf as a box set.';
  await queueItem(mara, declined.id).getByRole('button', { name: `Decline request ${declined.id}` }).click();
  const form = reviewPanel(mara).getByRole('form', { name: `Decline request ${declined.id}` });
  await form.getByLabel('Reason shown to the requester (optional)').fill(`  ${reason}  `);
  await expect(form.getByText(`${reason.length} of 512 characters.`)).toBeVisible();
  await expectAccessible(mara, 'decline form');
  const declining = mara.waitForRequest((request) => request.url().endsWith(`/api/v1/requests/${declined.id}/decline`));
  await form.getByRole('button', { name: 'Confirm decline' }).click();
  expect((await declining).postDataJSON()).toEqual({ declineReason: reason });
  await expect(reviewPanel(mara).getByRole('status')).toHaveText('Request declined.');
  await expect(form).toHaveCount(0);
  await expect(queueItem(mara, declined.id).getByText(`Reason: ${reason}`)).toBeVisible();
  await expect(queueItem(mara, declined.id).getByText(`Decided by user ${manager.id}`)).toBeVisible();

  // A reload keeps only what still needs review.
  await reviewPanel(mara).getByRole('button', { name: 'Reload review queue' }).click();
  await expect(reviewPanel(mara).getByText('No requests need review.')).toBeVisible();
  await context.close();

  const { context: rosaContext, page: rosaPage } = await signInAs(browser, stack, rosa);
  await openRequests(rosaPage);
  const own = rosaPage.getByRole('list', { name: 'Your requests' }).getByRole('listitem');
  await expect(own.getByText('Declined', { exact: true })).toBeVisible();
  await expect(own.getByText(`Reason: ${reason}`)).toBeVisible();
  // A Requester cannot decide: no review queue.
  await expect(reviewPanel(rosaPage)).toHaveCount(0);
  await rosaContext.close();
});

test('roles and library-group scope decide who sees and decides a request', async ({ page, stack, playwright, browser }) => {
  const owner = await ownerAPI(playwright, stack);
  const requester = await createUser(owner, 'rhea', 'requester');
  const member = await createUser(owner, 'mel', 'member');
  const scoped = await createUser(owner, 'sam', 'manager');
  await scopeToEmptyGroup(owner, scoped, 'manager');
  await signIn(page, stack);
  await saveMetadataKeys(page, stack);
  await addHarborSignal(page);
  const pending = await requestHarborSignal(await userAPI(playwright, stack, requester));

  // A Member holds request:read but not request:approve: no queue and no decision calls.
  const { context: memberContext, page: mel } = await signInAs(browser, stack, member);
  const memberCalls = recordDecisions(mel);
  await openRequests(mel);
  await expect(mel.getByRole('heading', { name: 'My requests', level: 2 })).toBeVisible();
  await expect(reviewPanel(mel)).toHaveCount(0);
  expect(memberCalls).toEqual([]);
  await memberContext.close();

  // A Manager scoped to an empty library group gets the queue, but the request
  // is outside the scope: it is not listed, and deciding it looks absent.
  const { context: scopedContext, page: sam } = await signInAs(browser, stack, scoped);
  await openRequests(sam);
  await expect(reviewPanel(sam).getByText('No requests need review.')).toBeVisible();
  const samAPI = await userAPI(playwright, stack, scoped);
  const hidden = await samAPI.post(`/api/v1/requests/${pending.id}/approve`, {
    headers: { 'Idempotency-Key': crypto.randomUUID().replaceAll('-', ''), 'If-Match': pending.etag }, data: {}
  });
  expect(hidden.status(), await hidden.text()).toBe(404);
  await scopedContext.close();

  // The Owner sees and approves it from the same page.
  await openRequests(page);
  await queueItem(page, pending.id).getByRole('button', { name: `Approve request ${pending.id}` }).click();
  await expect(reviewPanel(page).getByRole('status')).toHaveText('Request approved.');
});

test('an approver retries a stopped fulfilment once the library is back', async ({ page, stack, playwright }) => {
  const owner = await ownerAPI(playwright, stack);
  const requester = await createUser(owner, 'rhea', 'requester');
  await signIn(page, stack);
  await saveMetadataKeys(page, stack);
  await addHarborSignal(page);
  const requesterAPI = await userAPI(playwright, stack, requester);
  const pending = await requestHarborSignal(requesterAPI);

  // With the TV root unavailable, approval stores the request without
  // fulfilling it and queues a job.
  const offline = `${stack.dirs.tvLibrary}.offline`;
  await rename(stack.dirs.tvLibrary, offline);
  await openRequests(page);
  await queueItem(page, pending.id).getByRole('button', { name: `Approve request ${pending.id}` }).click();
  await expect(reviewPanel(page).getByRole('status')).toHaveText('Request approved; it will be fulfilled when the library is ready.');
  await expect(queueItem(page, pending.id).getByText('Waiting to be fulfilled')).toBeVisible();
  await expect(queueItem(page, pending.id).getByRole('button')).toHaveCount(0);
  const waiting = await readRequest(requesterAPI, pending.id);
  expect(waiting).toMatchObject({ status: 'approved', fulfilment: { state: 'waiting' } });
  const jobId = waiting.fulfilment?.jobId;
  expect(jobId).toMatch(/^\d+$/);

  // The job is discarded: the fulfilment has stopped and only a retry helps.
  setRequestPolicy(stack, [{
    sql: "UPDATE river_job SET state = 'discarded', attempt = max_attempts, finalized_at = CURRENT_TIMESTAMP WHERE id = ?",
    params: [Number(jobId)]
  }]);
  await rename(offline, stack.dirs.tvLibrary);
  await reviewPanel(page).getByRole('button', { name: 'Reload review queue' }).click();
  const item = queueItem(page, pending.id);
  await expect(item.getByText('Fulfilment stopped')).toBeVisible();
  await expect(item.getByText('The fulfilment job was discarded. An approver can retry it.')).toBeVisible();
  await expect(item.getByRole('button', { name: `Approve request ${pending.id}` })).toHaveCount(0);
  await expectAccessible(page, 'stopped fulfilment');

  const stopped = await readRequest(requesterAPI, pending.id);
  expect(stopped.fulfilment).toMatchObject({ state: 'stopped', reason: 'job_discarded' });

  // Retry queues one replacement job; the request keeps its decision.
  const retried = page.waitForResponse((response) => new URL(response.url()).pathname === `/api/v1/requests/${pending.id}/retry`);
  await item.getByRole('button', { name: `Retry fulfilment of request ${pending.id}` }).click();
  const reply = await retried;
  expect(reply.status(), await reply.text()).toBe(200);
  expect(reply.request().headers()['if-match']).toMatch(/^".+"$/);
  await expect(reviewPanel(page).getByRole('status')).toHaveText('Fulfilment queued again.');
  await expect(item.getByText('Fulfilment stopped')).toHaveCount(0);
  await expect(item.getByRole('button')).toHaveCount(0);
  const after = await readRequest(requesterAPI, pending.id);
  expect(after.status).toBe('approved');
  expect(after.fulfilment).toMatchObject({ state: 'waiting', reason: 'queued' });
  expect(after.fulfilment?.jobId).not.toBe(jobId);
  await expect(item.getByText('Waiting to be fulfilled')).toBeVisible();
  await expect(item.getByText('Queued; not checked yet.')).toBeVisible();

  // A second retry with the version from before is stale, and queues nothing.
  const again = await owner.post(`/api/v1/requests/${pending.id}/retry`, {
    headers: { 'Idempotency-Key': crypto.randomUUID().replaceAll('-', ''), 'If-Match': stopped.etag }
  });
  expect(again.status(), await again.text()).toBe(412);
  expect((await readRequest(requesterAPI, pending.id)).fulfilment?.jobId).toBe(after.fulfilment?.jobId);

  // With the root back, the new job fulfils the request. Jobs wait at least a
  // minute before their first run; move this one's schedule forward.
  setRequestPolicy(stack, [{ sql: 'UPDATE river_job SET scheduled_at = CURRENT_TIMESTAMP WHERE id = ?', params: [Number(after.fulfilment?.jobId)] }]);
  await expect.poll(async () => (await readRequest(requesterAPI, pending.id)).fulfilment?.state, { timeout: 60_000 }).toBe('fulfilled');
});
