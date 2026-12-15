import { randomBytes } from 'node:crypto';
import type { APIRequestContext, Browser, Locator, Page, PlaywrightWorkerArgs } from '@playwright/test';
import { expect, expectAccessible, markDocument, signIn, test } from './support/fixtures';
import type { Stack } from './support/stack';

// Each test has its own stack; names are still unique so a failure never
// trips the per-username login throttle (5 failures in 15 minutes) elsewhere.
let serial = 0;
const unique = (prefix: string) => `${prefix}-${Date.now().toString(36)}${(serial++).toString(36)}`;
const newPassword = () => `pw-${randomBytes(12).toString('hex')}`;

const usersSection = (page: Page) => page.getByRole('region', { name: 'Users', exact: true });
const auditSection = (page: Page) => page.getByRole('region', { name: 'Audit log', exact: true });
const securitySection = (page: Page) => page.getByRole('region', { name: 'Security', exact: true });
const sessionEndedMessage = 'Your session ended. Sign in again.';
/** The server closes a changed principal's streams about 1–2 s after `principal.changed`. */
const signOutWithin = 10_000;

function userRow(scope: Locator, username: string) {
  return scope.getByRole('row').filter({ has: scope.page().getByRole('rowheader', { name: username, exact: true }) });
}

/** An API client signed in as the Owner. Unsafe requests need the configured Origin (CSRF check). */
async function ownerAPI(playwright: PlaywrightWorkerArgs['playwright'], stack: Stack) {
  const api = await playwright.request.newContext({ baseURL: stack.origin, extraHTTPHeaders: { Origin: stack.origin } });
  const login = await api.post('/api/v1/auth/login', { data: { username: stack.username, password: stack.secrets.owner } });
  expect(login.status(), await login.text()).toBe(204);
  return api;
}

async function createUser(api: APIRequestContext, username: string, password: string, role = 'member') {
  const response = await api.post('/api/v1/users', { data: { username, password, role } });
  expect(response.status(), await response.text()).toBe(201);
  return (await response.json()) as { id: string; username: string };
}

async function submitSignIn(page: Page, username: string, password: string) {
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  await page.getByLabel('Username').fill(username);
  await page.getByLabel('Password').fill(password);
  const response = page.waitForResponse((reply) => new URL(reply.url()).pathname === '/api/v1/auth/login');
  await page.getByRole('button', { name: 'Sign in' }).click();
  return (await response).status();
}

async function signInAs(page: Page, username: string, password: string) {
  await page.goto('/');
  expect(await submitSignIn(page, username, password)).toBe(204);
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  await expect(page.getByRole('status').filter({ hasText: 'Live updates' })).toBeVisible();
}

async function expectSignInRejected(page: Page, username: string, password: string) {
  const status = await submitSignIn(page, username, password);
  expect(status).toBeGreaterThanOrEqual(400);
  await expect(page.getByRole('alert')).toBeVisible();
  await expect(page.getByRole('alert')).not.toHaveText(sessionEndedMessage);
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toHaveCount(0);
}

/** A second, independent browser (its own cookies) on the same stack. */
async function secondBrowser(browser: Browser, stack: Stack) {
  const context = await browser.newContext({ baseURL: stack.origin });
  return { context, page: await context.newPage() };
}

test('an Owner creates a user in the UI, and disabling them signs out their open dashboard without a reload', async ({ page, stack, browser }) => {
  await signIn(page, stack);
  const users = usersSection(page);
  const ownerRow = userRow(users, `${stack.username} (you)`);
  await expect(ownerRow).toContainText('Owner');
  // Your own row has no disable or set-password action.
  await expect(ownerRow.getByRole('button', { name: /^(Disable|Set password)/ })).toHaveCount(0);

  const username = unique('morgan');
  const password = newPassword();
  const form = users.getByRole('form', { name: 'Create a user' });
  await form.getByLabel('Username').fill(username);
  await form.getByLabel('Initial password').fill(password);
  await form.getByLabel('Role', { exact: true }).selectOption('member');
  await form.getByRole('button', { name: 'Create user' }).click();
  await expect(users.getByRole('status')).toHaveText(`Created ${username}.`);
  const row = userRow(users, username);
  await expect(row).toContainText('Member');
  await expect(row.getByText('Active', { exact: true })).toBeVisible();
  await expect(row).toContainText('Never');
  await expect(form.getByLabel('Username')).toHaveValue('');
  await expect(form.getByLabel('Initial password')).toHaveValue('');
  await expectAccessible(page, 'users panel');

  // A taken name is refused with the server's explanation.
  await form.getByLabel('Username').fill(username);
  await form.getByLabel('Initial password').fill(newPassword());
  await form.getByRole('button', { name: 'Create user' }).click();
  await expect(users.getByRole('alert')).toBeVisible();

  const member = await secondBrowser(browser, stack);
  try {
    await signInAs(member.page, username, password);
    const sameDocument = await markDocument(member.page);
    // A Member manages neither users nor the audit log, but can change their password.
    await expect(usersSection(member.page)).toHaveCount(0);
    await expect(auditSection(member.page)).toHaveCount(0);
    await expect(securitySection(member.page).getByRole('form', { name: 'Change password' })).toBeVisible();

    await row.getByRole('button', { name: `Disable ${username}`, exact: true }).click();
    await expect(row.getByText(`Disable ${username}? Their sessions and API keys stop working immediately.`)).toBeVisible();
    await expectAccessible(page, 'disable confirmation');
    await row.getByRole('button', { name: `Confirm disable ${username}`, exact: true }).click();
    await expect(users.getByRole('status')).toContainText(`Disabled ${username}.`);
    await expect(row.getByText('Disabled', { exact: true })).toBeVisible();

    // principal.changed reaches the member's stream, the refetch gets 401 and the tab returns to sign-in.
    await expect(member.page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible({ timeout: signOutWithin });
    await expect(member.page.getByRole('alert')).toHaveText(sessionEndedMessage);
    await sameDocument();
    await expectSignInRejected(member.page, username, password);

    // Enabling restores sign-in.
    await row.getByRole('button', { name: `Enable ${username}`, exact: true }).click();
    await row.getByRole('button', { name: `Confirm enable ${username}`, exact: true }).click();
    await expect(users.getByRole('status')).toHaveText(`Enabled ${username}.`);
    await expect(row.getByText('Active', { exact: true })).toBeVisible();
    await signInAs(member.page, username, password);
  } finally {
    await member.context.close();
  }
});

test('a user changes their own password: the session stays, the old password stops working', async ({ page, stack, playwright }) => {
  const api = await ownerAPI(playwright, stack);
  const username = unique('casey');
  const old = newPassword();
  const next = newPassword();
  await createUser(api, username, old);
  await api.dispose();

  await signInAs(page, username, old);
  const form = securitySection(page).getByRole('form', { name: 'Change password' });
  await expectAccessible(page, 'change password panel');

  // The confirmation is checked before anything is sent.
  let sent = 0;
  page.on('request', (request) => { if (new URL(request.url()).pathname === '/api/v1/auth/password') sent++; });
  await form.getByLabel('Current password').fill(old);
  await form.getByLabel('New password', { exact: true }).fill(next);
  await form.getByLabel('Confirm new password').fill(`${next}-typo`);
  await form.getByRole('button', { name: 'Change password' }).click();
  await expect(form.getByRole('alert')).toHaveText('The new passwords do not match.');
  expect(sent).toBe(0);

  // One wrong current password (it counts towards the login throttle).
  await form.getByLabel('Current password').fill('not-the-current-password');
  await form.getByLabel('New password', { exact: true }).fill(next);
  await form.getByLabel('Confirm new password').fill(next);
  await form.getByRole('button', { name: 'Change password' }).click();
  await expect(form.getByRole('alert')).toHaveText('The current password is incorrect.');
  await expect(form.getByLabel('Current password')).toHaveValue('');
  await expectAccessible(page, 'change password error');

  await form.getByLabel('Current password').fill(old);
  await form.getByLabel('New password', { exact: true }).fill(next);
  await form.getByLabel('Confirm new password').fill(next);
  await form.getByRole('button', { name: 'Change password' }).click();
  await expect(form.getByRole('status')).toHaveText('Your password is changed. Your other sessions are signed out.');
  await expect(form.getByLabel('New password', { exact: true })).toHaveValue('');

  // The calling session stays valid.
  await page.getByRole('button', { name: 'Refresh' }).click();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  await expect(page.getByRole('alert')).toHaveCount(0);

  await page.getByRole('button', { name: 'Sign out' }).click();
  await expectSignInRejected(page, username, old);
  expect(await submitSignIn(page, username, next)).toBe(204);
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
});

test("an Owner sets another user's password and that user's open session is signed out", async ({ page, stack, browser, playwright }) => {
  const api = await ownerAPI(playwright, stack);
  const username = unique('riley');
  const old = newPassword();
  const next = newPassword();
  await createUser(api, username, old);
  await api.dispose();

  const member = await secondBrowser(browser, stack);
  try {
    await signInAs(member.page, username, old);
    const sameDocument = await markDocument(member.page);

    await signIn(page, stack);
    const users = usersSection(page);
    await expect(userRow(users, `${stack.username} (you)`).getByRole('button', { name: /^Set password/ })).toHaveCount(0);
    await userRow(users, username).getByRole('button', { name: `Set password for ${username}`, exact: true }).click();
    const form = users.getByRole('form', { name: `Set a password for ${username}` });
    await expect(form.getByRole('heading', { name: `Set a password for ${username}` })).toBeFocused();
    await expectAccessible(page, 'set password form');
    await form.getByLabel('New password', { exact: true }).fill(next);
    await form.getByRole('button', { name: 'Set password', exact: true }).click();
    await expect(users.getByRole('status')).toHaveText(`Set a new password for ${username}. Their sessions are signed out.`);
    await expect(form).toHaveCount(0);

    await expect(member.page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible({ timeout: signOutWithin });
    await expect(member.page.getByRole('alert')).toHaveText(sessionEndedMessage);
    await sameDocument();
    await expectSignInRejected(member.page, username, old);
    expect(await submitSignIn(member.page, username, next)).toBe(204);
    await expect(member.page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  } finally {
    await member.context.close();
  }
});

test('the audit log lists user changes, filters by action and target, and pages with a cursor', async ({ page, stack, playwright }) => {
  // More user.created events than one page of 25.
  const api = await ownerAPI(playwright, stack);
  const created: { id: string; username: string }[] = [];
  for (let batch = 0; batch < 6; batch++) {
    created.push(...await Promise.all(Array.from({ length: 5 }, () => createUser(api, unique('audit'), newPassword()))));
  }
  await api.dispose();
  const target = created[0]!;

  await signIn(page, stack);
  const users = usersSection(page);
  const row = userRow(users, target.username);
  await row.getByRole('button', { name: `Disable ${target.username}`, exact: true }).click();
  await row.getByRole('button', { name: `Confirm disable ${target.username}`, exact: true }).click();
  await expect(row.getByText('Disabled', { exact: true })).toBeVisible();

  const audit = auditSection(page);
  const table = audit.getByRole('table');
  const rows = table.locator('tbody tr');
  const page1 = audit.getByText('Page 1', { exact: true });
  // The first page reloads after a change made in the Users panel.
  const disabled = table.locator('tbody tr[data-action="user.disabled"]');
  await expect(disabled).toHaveCount(1);
  await expect(disabled).toContainText(stack.username);
  await expect(disabled).toContainText(target.username);
  await expect(table.getByRole('columnheader')).toHaveText(['Time', 'Actor', 'Action', 'Target', 'Outcome', 'IP address']);
  await expectAccessible(page, 'audit log');

  const filters = audit.getByRole('form', { name: 'Audit log filters' });
  const apply = () => filters.getByRole('button', { name: 'Apply' }).click();
  const others = (action: string) => table.locator(`tbody tr:not([data-action="${action}"])`);

  await filters.getByLabel('Action').fill('user.created');
  await apply();
  await expect(rows).toHaveCount(25);
  await expect(others('user.created')).toHaveCount(0);
  await expect(page1).toBeVisible();
  const firstPage = await rows.allTextContents();

  await audit.getByRole('button', { name: 'Next page' }).click();
  await expect(audit.getByText('Page 2', { exact: true })).toBeVisible();
  await expect(others('user.created')).toHaveCount(0);
  const secondPage = await rows.allTextContents();
  // 30 created here, plus the bootstrap Owner if the server audits it.
  expect(secondPage.length).toBeGreaterThanOrEqual(5);
  expect(secondPage.length).toBeLessThanOrEqual(25);
  expect(secondPage.filter((text) => firstPage.includes(text))).toEqual([]);
  await expect(audit.getByRole('button', { name: 'Next page' })).toBeDisabled();
  await expectAccessible(page, 'audit log page 2');

  await audit.getByRole('button', { name: 'First page' }).click();
  await expect(page1).toBeVisible();
  await expect(rows).toHaveCount(25);
  expect(await rows.allTextContents()).toEqual(firstPage);

  // Changing the filters starts again from the first page.
  await audit.getByRole('button', { name: 'Next page' }).click();
  await expect(audit.getByText('Page 2', { exact: true })).toBeVisible();
  await filters.getByLabel('Action').fill('user.disabled');
  await apply();
  await expect(page1).toBeVisible();
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toContainText(target.username);
  await expect(audit.getByRole('button', { name: 'First page' })).toBeDisabled();
  await expect(audit.getByRole('button', { name: 'Next page' })).toBeDisabled();

  // Target user: everything that happened to one account.
  await filters.getByLabel('Action').fill('');
  await filters.getByLabel('Target user').selectOption({ label: target.username });
  await apply();
  await expect(table.locator('tbody tr[data-action="user.disabled"]')).toHaveCount(1);
  await expect(table.locator('tbody tr[data-action="user.created"]')).toHaveCount(1);

  // A time range that ends before anything happened matches nothing.
  await filters.getByLabel('Target user').selectOption({ label: 'Any target' });
  await filters.getByLabel('From').fill('2000-01-01T00:00');
  await filters.getByLabel('To').fill('2000-01-02T00:00');
  await apply();
  await expect(audit.getByText('No audit events match these filters.')).toBeVisible();
});
