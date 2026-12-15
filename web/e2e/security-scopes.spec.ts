import { randomBytes } from 'node:crypto';
import type { APIRequestContext, Browser, Locator, Page } from '@playwright/test';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import type { Stack } from './support/stack';
import { region } from './support/workflow';

let serial = 0;
const unique = (prefix: string) => `${prefix}-${Date.now().toString(36)}${(serial++).toString(36)}`;
const newPassword = () => `pw-${randomBytes(12).toString('hex')}`;

const adoptedVideo = 'Lantern Harbor (2024)/Lantern Harbor (2024) [1080p].mp4';
const unlimitedViewer = 'Viewer · All media kinds · All library groups';

type Movie = { id: string; title: string; slotPath?: string; files: { path: string; rootId?: string }[] };

function tableRow(scope: Locator, name: string) {
  return scope.getByRole('row').filter({ has: scope.page().getByRole('rowheader', { name, exact: true }) });
}

/** The movies the signed-in browser context may list. */
async function visibleMovies(request: APIRequestContext) {
  const response = await request.get('/api/v1/items');
  expect(response.status(), await response.text()).toBe(200);
  return ((await response.json()) as { items: Movie[] }).items;
}

/** The fixture movie, monitored into the default import root. */
async function monitorFixture(page: Page) {
  const movie = region(page, 'Lantern Harbor');
  await movie.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
  await expect(movie.getByText('Monitored', { exact: true })).toBeVisible();
}

/** A second movie, adopted in place in the read-only adoption root. */
async function adoptFixture(page: Page) {
  const adoption = region(page, 'Library adoption');
  await adoption.getByRole('button', { name: 'Scan read-only roots' }).click();
  await adoption.locator('li.record').filter({ hasText: adoptedVideo }).getByRole('button', { name: 'Confirm adoption' }).click();
  await expect(page.getByRole('status').filter({ hasText: 'Adopted Lantern Harbor in place.' })).toBeVisible();
}

async function createUserInUI(page: Page, username: string, password: string, role: string) {
  const users = region(page, 'Users');
  const form = users.getByRole('form', { name: 'Create a user' });
  await form.getByLabel('Username').fill(username);
  await form.getByLabel('Initial password').fill(password);
  await form.getByLabel('Role', { exact: true }).selectOption(role);
  await form.getByRole('button', { name: 'Create user' }).click();
  await expect(users.getByRole('status')).toHaveText(`Created ${username}.`);
}

/** Opens a user's assignments; the heading takes focus. */
async function openAssignments(page: Page, username: string) {
  const users = region(page, 'Users');
  await tableRow(users, username).getByRole('button', { name: `Assignments for ${username}`, exact: true }).click();
  await expect(users.getByRole('heading', { name: `Role assignments for ${username}` })).toBeFocused();
  return {
    list: users.getByRole('list', { name: `Assignments for ${username}` }),
    form: users.getByRole('form', { name: 'Add an assignment' })
  };
}

/** A second, independent browser (its own cookies) signed in as another user. */
async function signInElsewhere(browser: Browser, stack: Stack, username: string, password: string) {
  const context = await browser.newContext({ baseURL: stack.origin });
  const page = await context.newPage();
  await page.goto('/');
  await page.getByLabel('Username').fill(username);
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  await expect(page.getByRole('status').filter({ hasText: 'Live updates' })).toBeVisible();
  return { context, page };
}

test('an Owner limits a Viewer to one library group in the UI, and the Viewer lists only the movies in it', async ({ page, stack, browser }) => {
  await signIn(page, stack);
  await monitorFixture(page);
  await adoptFixture(page);
  const ownerMovies = await visibleMovies(page.request);
  expect(ownerMovies).toHaveLength(2);
  const adopted = ownerMovies.find((movie) => movie.slotPath)!;
  const adoptionRoot = adopted.files[0]!.rootId!;
  const rootsReply = await page.request.get('/api/v1/root-folders');
  const roots = ((await rootsReply.json()) as { roots: { id: string; path: string }[] }).roots;
  expect(roots.length).toBeGreaterThanOrEqual(2);
  const adoptionPath = roots.find((root) => root.id === adoptionRoot)!.path;

  // A library group holding only the adoption root: created, then renamed (PUT with If-Match).
  const groups = region(page, 'Library groups');
  const create = groups.getByRole('form', { name: 'Create a library group' });
  await expect(create.getByRole('checkbox')).toHaveCount(roots.length);
  await create.getByLabel('Name').fill('Adopted');
  await create.getByRole('checkbox', { name: adoptionPath, exact: true }).check();
  await create.getByRole('button', { name: 'Create library group' }).click();
  await expect(groups.getByRole('status')).toHaveText('Created library group Adopted.');
  await expect(create.getByLabel('Name')).toHaveValue('');
  // Names are unique after case folding; the server's explanation is shown.
  await create.getByLabel('Name').fill('ADOPTED');
  await create.getByRole('button', { name: 'Create library group' }).click();
  await expect(groups.getByRole('alert')).toHaveText('A library group with this name already exists.');

  await tableRow(groups, 'Adopted').getByRole('button', { name: 'Edit Adopted', exact: true }).click();
  const edit = groups.getByRole('form', { name: 'Edit Adopted' });
  await expect(edit.getByRole('heading', { name: 'Edit Adopted' })).toBeFocused();
  await expect(edit.getByRole('checkbox', { name: adoptionPath, exact: true })).toBeChecked();
  await edit.getByLabel('Name').fill('Adopted shelf');
  await edit.getByRole('button', { name: 'Save library group' }).click();
  await expect(groups.getByRole('status')).toHaveText('Saved library group Adopted shelf.');
  await expect(edit).toHaveCount(0);
  const groupRow = tableRow(groups, 'Adopted shelf');
  await expect(groupRow).toContainText(adoptionPath);
  await expectAccessible(page, 'library groups panel');

  // A Viewer, created with one unlimited assignment.
  const username = unique('vic');
  const password = newPassword();
  await createUserInUI(page, username, password, 'viewer');
  const users = region(page, 'Users');
  const userRow = tableRow(users, username);
  await expect(userRow).toContainText(unlimitedViewer);

  const { list, form } = await openAssignments(page, username);
  await expect(list.getByRole('listitem')).toHaveText([unlimitedViewer]);
  // The last assignment cannot be removed; the panel suggests disabling the user instead.
  await expect(list.getByRole('button', { name: /^Remove/ })).toHaveCount(0);
  await expect(users.getByText('A user keeps at least one assignment. To take away all access, disable the user.')).toBeVisible();
  await expect(form.getByRole('checkbox', { name: 'Adopted shelf', exact: true })).toBeVisible();
  await expectAccessible(page, 'role assignments panel');

  // Add the scoped assignment, then remove the unlimited one.
  await form.getByLabel('Role', { exact: true }).selectOption('viewer');
  await form.getByRole('checkbox', { name: 'Adopted shelf', exact: true }).check();
  await form.getByRole('button', { name: 'Add assignment' }).click();
  await expect(users.getByRole('status')).toContainText(`Added a Viewer assignment for ${username}.`);
  const scoped = 'Viewer · All media kinds · Adopted shelf';
  await expect(list.getByRole('listitem')).toHaveCount(2);
  await expect(list.getByRole('listitem').filter({ hasText: scoped })).toHaveCount(1);
  await expect(form.getByRole('checkbox', { name: 'Adopted shelf', exact: true })).not.toBeChecked();

  // The same assignment twice is a conflict the server explains.
  await form.getByRole('checkbox', { name: 'Adopted shelf', exact: true }).check();
  await form.getByRole('button', { name: 'Add assignment' }).click();
  await expect(users.getByRole('alert')).toHaveText('The user already holds this assignment.');

  await list.getByRole('button', { name: `Remove ${unlimitedViewer} from ${username}`, exact: true }).click();
  await expect(users.getByRole('status')).toContainText(`Removed a Viewer assignment from ${username}.`);
  await expect(list.getByRole('listitem')).toHaveText([scoped]);
  await expect(userRow.getByRole('listitem')).toHaveText([scoped]);
  await expectAccessible(page, 'role assignments after changes');

  // A group in use by an assignment cannot be deleted.
  await groupRow.getByRole('button', { name: 'Delete Adopted shelf', exact: true }).click();
  await groupRow.getByRole('button', { name: 'Confirm delete Adopted shelf', exact: true }).click();
  await expect(groups.getByRole('alert')).toHaveText('A role assignment is scoped to this library group.');
  await expect(groupRow).toBeVisible();

  // The Viewer signs in after the change and sees only the adopted movie.
  const viewer = await signInElsewhere(browser, stack, username, password);
  try {
    const movies = await visibleMovies(viewer.page.request);
    expect(movies.map((movie) => movie.id)).toEqual([adopted.id]);
    const files = region(viewer.page, 'Library files');
    await expect(files.locator('li.record')).toHaveCount(1);
    await expect(files.locator('li.record')).toContainText(adoptedVideo);
    // The monitored fixture movie lives in the default import root, outside the group.
    await expect(region(viewer.page, 'Lantern Harbor').getByText('Ready to monitor', { exact: true })).toBeVisible();
    await expect(region(viewer.page, 'Users')).toHaveCount(0);
    await expectAccessible(viewer.page, 'scoped viewer dashboard');
  } finally {
    await viewer.context.close();
  }
  // The Owner still lists both.
  expect(await visibleMovies(page.request)).toHaveLength(2);
});

test('an assignment limited to a media kind without movies lists no movies', async ({ page, stack, browser }) => {
  await signIn(page, stack);
  await monitorFixture(page);
  expect(await visibleMovies(page.request)).toHaveLength(1);

  const username = unique('mia');
  const password = newPassword();
  await createUserInUI(page, username, password, 'viewer');
  const users = region(page, 'Users');
  const { list, form } = await openAssignments(page, username);
  await form.getByLabel('Role', { exact: true }).selectOption('viewer');
  await form.getByRole('checkbox', { name: 'Music', exact: true }).check();
  await form.getByRole('checkbox', { name: 'Include adult content' }).check();
  await form.getByRole('button', { name: 'Add assignment' }).click();
  const music = 'Viewer · Music · All library groups · Adult content';
  await expect(list.getByRole('listitem').filter({ hasText: music })).toHaveCount(1);
  await list.getByRole('button', { name: `Remove ${unlimitedViewer} from ${username}`, exact: true }).click();
  await expect(list.getByRole('listitem')).toHaveText([music]);
  await expect(users.getByRole('status')).toContainText(`Removed a Viewer assignment from ${username}.`);

  // An Owner assignment cannot be scoped, so the form drops the scope fields.
  await form.getByLabel('Role', { exact: true }).selectOption('owner');
  await expect(form.getByRole('group', { name: 'Media kinds' })).toHaveCount(0);
  await expect(form.getByText('An Owner assignment covers every media kind, library group and adult content.')).toBeVisible();
  await users.getByRole('button', { name: `Close assignments for ${username}`, exact: true }).click();
  await expect(list).toHaveCount(0);

  const viewer = await signInElsewhere(browser, stack, username, password);
  try {
    expect(await visibleMovies(viewer.page.request)).toEqual([]);
    await expect(region(viewer.page, 'Library files').getByText('No files in the catalog.')).toBeVisible();
    await expect(region(viewer.page, 'Lantern Harbor').getByText('Ready to monitor', { exact: true })).toBeVisible();
  } finally {
    await viewer.context.close();
  }

  // Save role replaces every manual assignment with one unlimited assignment.
  const row = tableRow(users, username);
  await row.getByLabel(`Role for ${username}`).selectOption('member');
  await row.getByRole('button', { name: `Save role for ${username}`, exact: true }).click();
  await expect(users.getByRole('status')).toHaveText(`${username} is now Member.`);
  await expect(row.getByRole('listitem')).toHaveText(['Member · All media kinds · All library groups']);
});

test('a Viewer signed in before an assignment change stays signed in and gets the narrower, then wider, rights at once', async ({ page, stack, browser }) => {
  await signIn(page, stack);
  await monitorFixture(page);
  await adoptFixture(page);
  const ownerMovies = await visibleMovies(page.request);
  expect(ownerMovies).toHaveLength(2);
  const adopted = ownerMovies.find((movie) => movie.slotPath)!;
  const rootsReply = await page.request.get('/api/v1/root-folders');
  const roots = ((await rootsReply.json()) as { roots: { id: string; path: string }[] }).roots;
  const adoptionPath = roots.find((root) => root.id === adopted.files[0]!.rootId)!.path;
  const group = unique('Shelf');
  const groups = region(page, 'Library groups');
  const create = groups.getByRole('form', { name: 'Create a library group' });
  await create.getByLabel('Name').fill(group);
  await create.getByRole('checkbox', { name: adoptionPath, exact: true }).check();
  await create.getByRole('button', { name: 'Create library group' }).click();
  await expect(groups.getByRole('status')).toHaveText(`Created library group ${group}.`);

  const username = unique('liv');
  const password = newPassword();
  await createUserInUI(page, username, password, 'viewer');
  const users = region(page, 'Users');
  const viewer = await signInElsewhere(browser, stack, username, password);
  try {
    expect(await visibleMovies(viewer.page.request)).toHaveLength(2);
    const stillSignedIn = async () => {
      await expect(viewer.page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
      await expect(viewer.page.getByRole('button', { name: 'Sign in' })).toHaveCount(0);
    };

    // Narrower: one group only. The Viewer's open dashboard is not signed out;
    // the same session lists only the adopted movie at once.
    const { list, form } = await openAssignments(page, username);
    await expect(users.getByText(`${username}'s sessions and API keys keep working and get the new rights from their next request.`)).toBeVisible();
    await form.getByLabel('Role', { exact: true }).selectOption('viewer');
    await form.getByRole('checkbox', { name: group, exact: true }).check();
    await form.getByRole('button', { name: 'Add assignment' }).click();
    await expect(users.getByRole('status')).toHaveText(
      `Added a Viewer assignment for ${username}. ${username}'s sessions and API keys keep working with the new rights.`);
    await list.getByRole('button', { name: `Remove ${unlimitedViewer} from ${username}`, exact: true }).click();
    await expect(list.getByRole('listitem')).toHaveText([`Viewer · All media kinds · ${group}`]);
    expect((await visibleMovies(viewer.page.request)).map((movie) => movie.id)).toEqual([adopted.id]);
    await stillSignedIn();
    // The stream closed on principal.changed and reconnects with the same session.
    await expect(viewer.page.getByRole('status').filter({ hasText: 'Live updates' })).toBeVisible();

    // Wider: Save role makes the Viewer an unlimited Member.
    const row = tableRow(users, username);
    await row.getByLabel(`Role for ${username}`).selectOption('member');
    await row.getByRole('button', { name: `Save role for ${username}`, exact: true }).click();
    await expect(users.getByRole('status')).toHaveText(`${username} is now Member.`);
    expect(await visibleMovies(viewer.page.request)).toHaveLength(2);
    const me = await viewer.page.request.get('/api/v1/auth/me');
    expect(me.status()).toBe(200);
    expect(((await me.json()) as { permissions: string[] }).permissions).toContain('library:execute:search');
    await stillSignedIn();
  } finally {
    await viewer.context.close();
  }
});
