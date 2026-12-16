import { randomBytes } from 'node:crypto';
import type { Browser, Page } from '@playwright/test';
import { expect, signIn, test } from './support/fixtures';
import type { Stack } from './support/stack';

const breachedPasswordMessage =
  'This password appears in a list of breached passwords. Choose a different one.';

/** Bundled-list test fixture (`internal/app/auth_password_test.go`). */
const bundledBreachedFixture = '1qaz2wsx3edc';

let serial = 0;
const unique = (prefix: string) => `${prefix}-${Date.now().toString(36)}${(serial++).toString(36)}`;
const newPassword = () => `pw-${randomBytes(12).toString('hex')}`;

const identitySection = (page: Page) => page.getByRole('region', { name: 'Identity', exact: true });
const usersSection = (page: Page) => page.getByRole('region', { name: 'Users', exact: true });

async function signInAs(page: Page, username: string, password: string) {
  await page.goto('/');
  await page.getByLabel('Username').fill(username);
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
}

async function secondBrowser(browser: Browser, stack: Stack, username: string, password: string) {
  const context = await browser.newContext({ baseURL: stack.origin });
  const page = await context.newPage();
  await signInAs(page, username, password);
  return { context, page };
}

test('an Owner toggles the Have I Been Pwned check and it persists after reload', async ({ page, stack }) => {
  await signIn(page, stack);
  const identity = identitySection(page);
  await page.getByRole('link', { name: 'Identity', exact: true }).click();
  const form = identity.getByRole('form', { name: 'Identity settings' });
  const toggle = form.getByRole('checkbox', { name: 'Check new and changed passwords with Have I Been Pwned' });
  await expect(toggle).not.toBeChecked();

  await toggle.check();
  const save = page.waitForResponse((reply) => reply.request().method() === 'PUT'
    && new URL(reply.url()).pathname === '/api/v1/settings/identity');
  await form.getByRole('button', { name: 'Save identity settings' }).click();
  expect((await save).status()).toBe(200);
  await expect(identity.getByRole('status')).toHaveText('Identity settings saved.');
  await expect(toggle).toBeChecked();

  await page.reload();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  await expect(identitySection(page).getByRole('checkbox', { name: 'Check new and changed passwords with Have I Been Pwned' })).toBeChecked();
});

test('a non-Owner does not see the Identity section', async ({ page, stack, browser, playwright }) => {
  await signIn(page, stack);
  const adminName = unique('quinn');
  const adminPassword = newPassword();
  const api = await playwright.request.newContext({
    baseURL: stack.origin,
    extraHTTPHeaders: { Origin: stack.origin }
  });
  const login = await api.post('/api/v1/auth/login', { data: { username: stack.username, password: stack.secrets.owner } });
  expect(login.status()).toBe(204);
  const created = await api.post('/api/v1/users', { data: { username: adminName, password: adminPassword, role: 'admin' } });
  expect(created.status(), await created.text()).toBe(201);
  await api.dispose();

  const admin = await secondBrowser(browser, stack, adminName, adminPassword);
  try {
    await expect(identitySection(admin.page)).toHaveCount(0);
    await expect(admin.page.getByRole('link', { name: 'Identity', exact: true })).toHaveCount(0);
  } finally {
    await admin.context.close();
  }
});

test('creating a user with a bundled breached password shows the field message', async ({ page, stack }) => {
  await signIn(page, stack);
  const users = usersSection(page);
  const form = users.getByRole('form', { name: 'Create a user' });
  const username = unique('breached-user');
  await form.getByLabel('Username').fill(username);
  await form.getByLabel('Initial password').fill(bundledBreachedFixture);
  await form.getByRole('button', { name: 'Create user' }).click();
  await expect(form.getByRole('alert')).toHaveText(breachedPasswordMessage);
  await expect(form.getByLabel('Initial password')).toHaveValue(bundledBreachedFixture);
  await expect(userRow(users, username)).toHaveCount(0);
});

function userRow(scope: ReturnType<typeof usersSection>, username: string) {
  return scope.getByRole('row').filter({ has: scope.page().getByRole('rowheader', { name: username, exact: true }) });
}