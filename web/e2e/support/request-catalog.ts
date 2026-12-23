import { DatabaseSync } from 'node:sqlite';
import type { APIRequestContext, Browser, Page, PlaywrightWorkerArgs } from '@playwright/test';
import { expect } from './fixtures';
import type { Stack } from './stack';
import { harborSignal } from './tv-catalog-fixtures';
import { region } from './workflow';

// Shared steps for the request browser tests. Users, groups and series are
// invented; the metadata providers are the stack's local fakes.

/** Saves the fake TMDb and TheTVDB keys as the Owner. */
export async function saveMetadataKeys(page: Page, stack: Stack) {
  await page.getByRole('link', { name: 'Metadata sources', exact: true }).click();
  const credentials = region(page, 'Metadata sources');
  for (const [source, key] of [['TMDB', stack.tmdb.key], ['TheTVDB', stack.tvdb.acceptedKey]] as const) {
    const form = credentials.getByRole('form', { name: `${source} API key` });
    await form.getByLabel('API key').fill(key);
    await form.getByRole('button', { name: `Save ${source} API key` }).click();
    await expect(credentials.getByRole('status')).toHaveText(`${source} override API key saved.`);
  }
}

/** Adds Harbor Signal to the TV catalog as the Owner and opens it. */
export async function addHarborSignal(page: Page) {
  await page.getByRole('link', { name: 'TV', exact: true }).click();
  const add = region(page, 'Add TV series');
  await add.getByLabel('Series title').fill(harborSignal.name);
  await add.getByRole('button', { name: 'Search TMDb' }).click();
  await add.getByRole('list', { name: 'TMDb matches' })
    .getByRole('button', { name: `Add ${harborSignal.name} (${harborSignal.year})` }).click();
  await region(page, 'TV series').getByRole('button', { name: `Open ${harborSignal.name}` }).click();
  await expect(region(page, harborSignal.name).getByText('First Watch')).toBeVisible();
}

/** An API client signed in as the Owner. Unsafe requests need the configured Origin (CSRF check). */
export async function ownerAPI(playwright: PlaywrightWorkerArgs['playwright'], stack: Stack) {
  const api = await playwright.request.newContext({ baseURL: stack.origin, extraHTTPHeaders: { Origin: stack.origin } });
  const login = await api.post('/api/v1/auth/login', { data: { username: stack.username, password: stack.secrets.owner } });
  expect(login.status(), await login.text()).toBe(204);
  return api;
}

export type CreatedUser = { id: string; username: string; password: string };

let serial = 0;

/** Creates a user with one unscoped assignment of the role. */
export async function createUser(api: APIRequestContext, name: string, role: string): Promise<CreatedUser> {
  const username = `${name}${++serial}${Date.now().toString(36)}`;
  const password = `pw-${crypto.randomUUID()}`;
  const response = await api.post('/api/v1/users', { data: { username, password, role } });
  expect(response.status(), await response.text()).toBe(201);
  const { id } = (await response.json()) as { id: string };
  return { id, username, password };
}

/** Replaces a user's assignments with one assignment of the role scoped to a new, empty library group. */
export async function scopeToEmptyGroup(api: APIRequestContext, user: CreatedUser, role: string) {
  const group = await api.post('/api/v1/library-groups', { data: { name: `Empty ${user.username}`, rootFolderIds: [] } });
  expect(group.status(), await group.text()).toBe(201);
  const { id: groupId } = (await group.json()) as { id: string };
  const assigned = await api.post(`/api/v1/users/${user.id}/role-assignments`, { data: { role, libraryGroupIds: [groupId] } });
  expect(assigned.status(), await assigned.text()).toBe(201);
  const { id: scopedId } = (await assigned.json()) as { id: string };
  const listed = await api.get(`/api/v1/users/${user.id}/role-assignments`);
  for (const { id } of ((await listed.json()) as { items: { id: string }[] }).items) {
    if (id === scopedId) continue;
    const removed = await api.delete(`/api/v1/users/${user.id}/role-assignments/${id}`);
    expect(removed.status(), await removed.text()).toBe(204);
  }
}

/**
 * A separate browser for one user, confined to loopback like the default page.
 * `watch` sees the page before it loads, to record every call it makes.
 */
export async function signInAs(browser: Browser, stack: Stack, user: CreatedUser, watch?: (page: Page) => void) {
  const context = await browser.newContext({ baseURL: stack.origin });
  await context.route((url) => url.hostname !== '127.0.0.1', (route) => route.abort('blockedbyclient'));
  const page = await context.newPage();
  watch?.(page);
  await page.goto('/');
  await page.getByLabel('Username').fill(user.username);
  await page.getByLabel('Password').fill(user.password);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  return { context, page };
}

/**
 * Sets request policy that no published or staged route writes yet, straight in
 * the SQLite state database. The server reads it on every request.
 */
export function setRequestPolicy(stack: Stack, statements: { sql: string; params?: (string | number | null)[] }[]) {
  const db = new DatabaseSync(stack.database);
  try {
    db.exec('PRAGMA busy_timeout = 5000');
    for (const { sql, params = [] } of statements) db.prepare(sql).run(...params);
  } finally {
    db.close();
  }
}
