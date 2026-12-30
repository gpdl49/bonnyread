import type { APIRequestContext, Locator, Page, PlaywrightWorkerArgs } from '@playwright/test';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { addHarborSignal, createUser, ownerAPI, saveMetadataKeys, scopeToEmptyGroup, signInAs, type CreatedUser } from './support/request-catalog';
import type { Stack } from './support/stack';
import { region } from './support/workflow';

// Request quota and slot rights administration against the real
// adapter (internal/api/requestadapter) in the shipped
// build, with real roles, ambiguous-default conflicts (409), restored
// inheritance and server refusals (403).
test.use({ tvMonitoring: true });

const policyPath = /\/api\/v1\/(request-quota-defaults\/|users\/[^/]+\/quota-overrides\/|slot-definitions\/[^/]+\/request-rights$)/;

/** Every policy call the page sends, as `METHOD path`. */
function recordPolicy(page: Page) {
  const calls: string[] = [];
  page.on('request', (request) => {
    const path = new URL(request.url()).pathname;
    if (policyPath.test(path)) calls.push(`${request.method()} ${path}`);
  });
  return calls;
}

async function userAPI(playwright: PlaywrightWorkerArgs['playwright'], stack: Stack, user: CreatedUser) {
  const api = await playwright.request.newContext({ baseURL: stack.origin, extraHTTPHeaders: { Origin: stack.origin } });
  const login = await api.post('/api/v1/auth/login', { data: { username: user.username, password: user.password } });
  expect(login.status(), await login.text()).toBe(204);
  return api;
}

async function configuredDefault(api: APIRequestContext, subject: string, kind = 'tv') {
  const response = await api.get(`/api/v1/request-quota-defaults/${subject}/${kind}`);
  expect(response.status(), await response.text()).toBe(200);
  return ((await response.json()) as { configured: unknown }).configured;
}

async function configuredOverride(api: APIRequestContext, user: CreatedUser, kind = 'tv') {
  const response = await api.get(`/api/v1/users/${user.id}/quota-overrides/${kind}`);
  expect(response.status(), await response.text()).toBe(200);
  return ((await response.json()) as { configured: unknown }).configured;
}

async function tvQuota(api: APIRequestContext) {
  const response = await api.get('/api/v1/users/me/quota');
  expect(response.status(), await response.text()).toBe(200);
  return ((await response.json()) as { tv?: { limit: number | null; days: number } }).tv;
}

async function slotRights(api: APIRequestContext) {
  const response = await api.get('/api/v1/slot-definitions/tv-hd/request-rights');
  expect(response.status(), await response.text()).toBe(200);
  return response.json() as Promise<{ configured: Record<string, string[] | null>; effective: Record<string, string[]> }>;
}

async function openPolicy(page: Page) {
  await page.getByRole('link', { name: 'Requests', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'My requests', level: 1 })).toBeVisible();
  return region(page, 'Request policy');
}

const defaultRow = (panel: Locator, label: string) => panel.getByRole('list', { name: 'Quota defaults' })
  .getByRole('listitem').filter({ has: panel.page().locator('strong', { hasText: new RegExp(`^${label}$`) }) });

async function editDefault(panel: Locator, label: string, setting: { limit: number | null; days: number }) {
  const row = defaultRow(panel, label);
  await row.getByRole('button', { name: `Edit ${label} quota` }).click();
  const form = row.getByRole('form', { name: `${label} quota` });
  const unlimited = form.getByLabel('No limit');
  if (setting.limit === null) await unlimited.check();
  else {
    await unlimited.uncheck();
    await form.getByLabel(/^Limit/).fill(String(setting.limit));
  }
  await form.getByLabel('Rolling window (days)').fill(String(setting.days));
  const answer = panel.page().waitForResponse((response) => response.request().method() === 'PUT' &&
    new URL(response.url()).pathname.endsWith(`/request-quota-defaults/${label === 'Everyone' ? 'global' : label.toLowerCase()}/tv`));
  await form.getByRole('button', { name: 'Save quota' }).click();
  return (await answer).status();
}

async function restoreDefault(panel: Locator, label: string) {
  const answer = panel.page().waitForResponse((response) => response.request().method() === 'DELETE' &&
    new URL(response.url()).pathname.endsWith(`/request-quota-defaults/${label === 'Everyone' ? 'global' : label.toLowerCase()}/tv`));
  await defaultRow(panel, label).getByRole('button', { name: label === 'Everyone' ? 'Clear quota for everyone' : `Restore inherited ${label} quota` }).click();
  return (await answer).status();
}

test('an Admin sets, resets and is refused quota defaults and overrides; ambiguous role windows return 409', async ({ page, stack, playwright, browser }) => {
  const owner = await ownerAPI(playwright, stack);
  const admin = await createUser(owner, 'ada', 'admin');
  const requester = await createUser(owner, 'rae', 'requester');
  const requesterAPI = await userAPI(playwright, stack, requester);
  expect(await tvQuota(requesterAPI)).toMatchObject({ limit: null, days: 7 });

  const { context, page: ada } = await signInAs(browser, stack, admin);
  const calls = recordPolicy(ada);
  const panel = await openPolicy(ada);
  const defaults = region(ada, 'TV quota defaults');
  await expect(defaultRow(defaults, 'Requester').getByText('Inherits the limit for everyone')).toBeVisible();
  // IAM-073: an Admin reads the Owner default but cannot change it.
  await expect(defaultRow(defaults, 'Owner').getByRole('button')).toHaveCount(0);
  await expect(defaults.getByText('Only an Owner can change the Owner default.')).toBeVisible();
  await expectAccessible(ada, 'request policy');

  await expect(defaultRow(defaults, 'Everyone').getByText('No limit (default)', { exact: true })).toBeVisible();
  expect(await editDefault(defaults, 'Everyone', { limit: 2, days: 14 })).toBe(200);
  await expect(defaults.getByRole('status')).toHaveText('Saved the TV quota for everyone.');
  expect(await configuredDefault(owner, 'global')).toEqual({ limit: 2, days: 14 });
  expect(await tvQuota(requesterAPI)).toMatchObject({ limit: 2, days: 14 });

  // A configured role takes precedence over the limit for everyone.
  expect(await editDefault(defaults, 'Requester', { limit: 4, days: 7 })).toBe(200);
  await expect(defaults.getByRole('status')).toHaveText('Saved the Requester TV quota.');
  await expect(defaultRow(defaults, 'Requester').getByText('4 seasons per 7 days')).toBeVisible();
  expect(await configuredDefault(owner, 'requester')).toEqual({ limit: 4, days: 7 });
  expect(await tvQuota(requesterAPI)).toMatchObject({ limit: 4, days: 7 });

  // 409: 20 seasons per 30 days for Members cannot be compared with 4 per 7
  // days for Requesters, so a user holding both roles would have no single
  // window. The server refuses and the row shows what it still holds.
  expect(await editDefault(defaults, 'Member', { limit: 20, days: 30 })).toBe(409);
  await expect(defaults.getByRole('alert')).toContainText('Not saved: Quota defaults for roles');
  await expect(defaults.getByRole('alert')).toContainText('cannot be combined');
  await expect(defaultRow(defaults, 'Member').getByText('Inherits the limit for everyone')).toBeVisible();
  expect(await configuredDefault(owner, 'member')).toBeNull();

  // Clearing the role setting restores the limit for everyone.
  expect(await restoreDefault(defaults, 'Requester')).toBe(204);
  await expect(defaults.getByRole('status')).toHaveText('Requester now inherits its TV quota.');
  await expect(defaultRow(defaults, 'Requester').getByText('Inherits the limit for everyone')).toBeVisible();
  await expect(defaultRow(defaults, 'Requester').getByRole('button', { name: 'Restore inherited Requester quota' })).toHaveCount(0);
  expect(await configuredDefault(owner, 'requester')).toBeNull();
  expect(await tvQuota(requesterAPI)).toMatchObject({ limit: 2, days: 14 });

  // Clearing a role setting leaves the other role's configuration available.
  expect(await editDefault(defaults, 'Requester', { limit: 20, days: 30 })).toBe(200);
  expect(await editDefault(defaults, 'Member', { limit: 20, days: 30 })).toBe(200);
  await expect(defaultRow(defaults, 'Member').getByText('20 seasons per 30 days')).toBeVisible();
  expect(await restoreDefault(defaults, 'Requester')).toBe(204);
  expect(await configuredDefault(owner, 'requester')).toBeNull();
  expect(await configuredDefault(owner, 'member')).toEqual({ limit: 20, days: 30 });
  expect(await restoreDefault(defaults, 'Member')).toBe(204);
  expect(await configuredDefault(owner, 'member')).toBeNull();

  // Movie defaults are separate settings.
  await panel.getByRole('radio', { name: 'Movies' }).check();
  const movies = region(ada, 'Movies quota defaults');
  await expect(defaultRow(movies, 'Everyone').getByText('No limit (default)', { exact: true })).toBeVisible();
  await panel.getByRole('radio', { name: 'TV' }).check();
  await expect(defaultRow(region(ada, 'TV quota defaults'), 'Requester')).toBeVisible();

  // Override: one user's quota wins over their roles, and removing it restores them.
  const override = region(ada, 'TV quota override for one user');
  await override.getByLabel('User').selectOption({ label: `${requester.username} (Requester)` });
  await expect(override.getByLabel('Current override')).toHaveText(`${requester.username}: Inherits from role settings or the limit for everyone`);
  await override.getByRole('button', { name: 'Set override' }).click();
  const form = override.getByRole('form', { name: `Quota override for ${requester.username}` });
  await form.getByLabel(/^Limit/).fill('1');
  await form.getByLabel('Rolling window (days)').fill('7');
  await form.getByRole('button', { name: 'Save quota' }).click();
  await expect(override.getByLabel('Current override')).toHaveText(`${requester.username}: 1 season per 7 days`);
  expect(await tvQuota(requesterAPI)).toMatchObject({ limit: 1, days: 7 });

  await override.getByRole('button', { name: 'Edit override' }).click();
  await form.getByLabel('No limit').check();
  await form.getByLabel('Rolling window (days)').fill('14');
  await form.getByRole('button', { name: 'Save quota' }).click();
  await expect(override.getByRole('status')).toHaveText(`Saved the TV quota override for ${requester.username}.`);
  await expect(override.getByLabel('Current override')).toHaveText(`${requester.username}: No limit, reported over 14 days`);
  expect(await configuredOverride(owner, requester)).toEqual({ limit: null, days: 14 });
  expect(await tvQuota(requesterAPI)).toMatchObject({ limit: null, days: 14 });
  await override.getByRole('button', { name: 'Remove override' }).click();
  await expect(override.getByRole('status')).toHaveText(`${requester.username} now inherits their TV quota.`);
  expect(await configuredOverride(owner, requester)).toBeNull();
  expect(await tvQuota(requesterAPI)).toMatchObject({ limit: 2, days: 14 });

  const { context: requesterContext, page: rae } = await signInAs(browser, stack, requester);
  await openPolicy(rae);
  await expect(rae.getByText('TV quota: 2 of 2 seasons left in a 14-day window.')).toBeVisible();
  expect(await restoreDefault(defaults, 'Everyone')).toBe(204);
  await expect(defaultRow(defaults, 'Everyone').getByText('No limit (default)', { exact: true })).toBeVisible();
  expect(await configuredDefault(owner, 'global')).toBeNull();
  expect(await tvQuota(requesterAPI)).toMatchObject({ limit: null, days: 7 });
  const refreshed = rae.waitForResponse((response) => new URL(response.url()).pathname.endsWith('/users/me/quota'));
  await rae.getByRole('button', { name: 'Reload requests' }).click();
  expect((await refreshed).status()).toBe(200);
  await expect(rae.getByText(/^TV quota:/)).toHaveCount(0);
  await expect(rae.getByText('You cannot request TV series.')).toHaveCount(0);
  await requesterContext.close();

  // An Owner's override is read-only to an Admin.
  await override.getByLabel('User').selectOption({ label: `${stack.username} (Owner)` });
  await expect(override.getByText("Only an Owner can change an Owner's quota.")).toBeVisible();
  await expect(override.getByRole('button')).toHaveCount(0);

  // Refusal: the Owner narrows the Admin to one library group while the page
  // is open. The UI still offers the edit; the server refuses it (403) and
  // nothing changes.
  await scopeToEmptyGroup(owner, admin, 'admin');
  expect(await editDefault(region(ada, 'TV quota defaults'), 'Requester', { limit: 1, days: 7 })).toBe(403);
  await expect(region(ada, 'TV quota defaults').getByRole('alert')).toContainText('Refused:');
  expect(await configuredDefault(owner, 'requester')).toBeNull();
  // A reload re-reads with the narrowed scope and is refused as well.
  await panel.getByRole('button', { name: 'Reload policy' }).click();
  await expect(region(ada, 'TV quota defaults').getByRole('alert')).toContainText('Refused:');
  // The page never tried to write the Owner default.
  expect(calls.filter((call) => /^(PUT|DELETE) .*\/request-quota-defaults\/owner\//.test(call))).toEqual([]);
  await context.close();

  // The Owner may change the Owner default.
  await signIn(page, stack);
  const ownerDefaults = region(page, 'TV quota defaults');
  await openPolicy(page);
  expect(await editDefault(ownerDefaults, 'Owner', { limit: null, days: 7 })).toBe(200);
  await expect(defaultRow(ownerDefaults, 'Owner').getByText('No limit, reported over 7 days')).toBeVisible();
  expect(await configuredDefault(owner, 'owner')).toEqual({ limit: null, days: 7 });
});

test('a Manager edits and restores TV request rights; a Requester gets no policy controls', async ({ page, stack, playwright, browser }) => {
  const owner = await ownerAPI(playwright, stack);
  const manager = await createUser(owner, 'mara', 'manager');
  const requester = await createUser(owner, 'rio', 'requester');
  await signIn(page, stack);
  await saveMetadataKeys(page, stack);
  await addHarborSignal(page);

  const { context, page: mara } = await signInAs(browser, stack, manager);
  const calls = recordPolicy(mara);
  const panel = await openPolicy(mara);
  // A Manager holds library:update but not user:*, so only the slot rights show.
  await expect(region(mara, 'TV quota defaults')).toHaveCount(0);
  await expect(region(mara, 'TV quota override for one user')).toHaveCount(0);
  await expect(panel.getByRole('group', { name: 'Quota media kind' })).toHaveCount(0);
  const rights = region(mara, 'TV request rights');
  const effective = rights.getByRole('definition');
  await expect(effective.nth(0)).toHaveText('Owner, Admin, Manager, Member, Requester (built-in)');
  await expect(effective.nth(1)).toHaveText('Owner, Admin, Manager, Member (built-in)');
  await expectAccessible(mara, 'request rights');

  // Set: Requesters may no longer request on this slot, and nobody is auto-approved.
  await rights.getByRole('button', { name: 'Edit request rights' }).click();
  const form = rights.getByRole('form', { name: 'TV request rights' });
  const canRequest = form.getByRole('group', { name: 'Can request' });
  await canRequest.getByRole('radio', { name: 'Chosen roles' }).check();
  await canRequest.getByRole('checkbox', { name: 'Can request: Requester' }).uncheck();
  const autoApprove = form.getByRole('group', { name: 'Approved automatically' });
  await autoApprove.getByRole('radio', { name: 'Chosen roles' }).check();
  for (const role of ['Owner', 'Admin', 'Manager', 'Member']) {
    await autoApprove.getByRole('checkbox', { name: `Approved automatically: ${role}` }).uncheck();
  }
  await expect(autoApprove.getByText('No role will have this right.')).toBeVisible();
  await form.getByRole('button', { name: 'Save request rights' }).click();
  await expect(rights.getByRole('status')).toHaveText('Saved the TV request rights.');
  await expect(effective.nth(0)).toHaveText('Owner, Admin, Manager, Member');
  await expect(effective.nth(1)).toHaveText('No roles');
  expect((await slotRights(owner)).configured).toEqual({ requestableBy: ['owner', 'admin', 'manager', 'member'], autoApproveFor: [] });

  // The server enforces it: the Requester's request for the catalog entry is refused.
  const handoff = await owner.get('/api/v1/discover/tv/8101/request-target?slotId=tv-hd');
  expect(handoff.status(), await handoff.text()).toBe(200);
  const { target } = await handoff.json() as { target: { entityId: string } };
  const requesterAPI = await userAPI(playwright, stack, requester);
  const created = await requesterAPI.post('/api/v1/requests', {
    headers: { 'Idempotency-Key': crypto.randomUUID().replaceAll('-', '') },
    data: { target: { entityId: target.entityId }, slotId: 'tv-hd', includeSpecials: false, preset: 'all', searchOnFulfil: false }
  });
  expect(created.status(), await created.text()).toBe(403);
  expect((await created.json() as { code: string }).code).toBe('slot_not_requestable');

  // Reset: both lists inherit the built-in roles again.
  await rights.getByRole('button', { name: 'Edit request rights' }).click();
  await form.getByRole('group', { name: 'Can request' }).getByRole('radio', { name: 'Built-in roles' }).check();
  await form.getByRole('group', { name: 'Approved automatically' }).getByRole('radio', { name: 'Built-in roles' }).check();
  await form.getByRole('button', { name: 'Save request rights' }).click();
  await expect(rights.getByRole('status')).toHaveText('Saved the TV request rights.');
  await expect(effective.nth(0)).toHaveText('Owner, Admin, Manager, Member, Requester (built-in)');
  expect((await slotRights(owner)).configured).toEqual({ requestableBy: null, autoApproveFor: null });

  // Refusal: narrowed to one library group mid-session, the Manager's save is
  // refused. Slot rights affect every group, so the slot now reads as absent
  // (404); the rights shown and stored stay as they were.
  await scopeToEmptyGroup(owner, manager, 'manager');
  await rights.getByRole('button', { name: 'Edit request rights' }).click();
  await form.getByRole('group', { name: 'Can request' }).getByRole('radio', { name: 'Chosen roles' }).check();
  const refused = mara.waitForResponse((response) => response.request().method() === 'PUT' && policyPath.test(new URL(response.url()).pathname));
  await form.getByRole('button', { name: 'Save request rights' }).click();
  expect((await refused).status()).toBe(404);
  await expect(rights.getByRole('alert')).toContainText('Refused: this user or slot is not available to you.');
  await expect(effective.nth(0)).toHaveText('Owner, Admin, Manager, Member, Requester (built-in)');
  expect((await slotRights(owner)).configured).toEqual({ requestableBy: null, autoApproveFor: null });
  expect(calls.filter((call) => call.startsWith('PUT '))).toEqual(Array(3).fill('PUT /api/v1/slot-definitions/tv-hd/request-rights'));
  await context.close();

  // A Requester holds none of the grants: no panel and no policy calls.
  let theirs: string[] = [];
  const { context: requesterContext, page: rio } = await signInAs(browser, stack, requester, (watched) => { theirs = recordPolicy(watched); });
  await rio.getByRole('link', { name: 'Requests', exact: true }).click();
  await expect(rio.getByRole('heading', { name: 'My requests', level: 1 })).toBeVisible();
  await expect(rio.getByRole('heading', { name: 'My requests', level: 2 })).toBeVisible();
  await expect(region(rio, 'Request policy')).toHaveCount(0);
  expect(theirs).toEqual([]);
  await requesterContext.close();
});
