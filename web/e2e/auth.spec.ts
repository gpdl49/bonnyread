import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';

test('Owner bootstrap shows sign-in, rejects bad credentials and signs in with a session cookie', async ({ page, stack, network, context }) => {
  // Fresh state: the first open created the Owner from the deployment password file.
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  await expect(page.getByText('Sign in to manage the Lantern Harbor fixture library.')).toBeVisible();
  await expectAccessible(page, 'sign-in');

  await page.getByLabel('Username').fill(stack.username);
  await page.getByLabel('Password').fill('not-the-owner-password');
  const rejected = page.waitForResponse((response) => response.url().endsWith('/api/v1/auth/login'));
  await page.getByRole('button', { name: 'Sign in' }).click();
  expect((await rejected).status()).toBe(401);
  await expect(page.getByRole('alert')).toHaveText('The username or password is invalid.');
  await expect(page.getByLabel('Password')).toHaveValue('');
  expect(await context.cookies()).toEqual([]);
  await expectAccessible(page, 'sign-in with error');

  await page.getByLabel('Password').fill(stack.secrets.owner);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  const [cookie, ...others] = await context.cookies();
  expect(others).toEqual([]);
  expect(cookie).toMatchObject({ name: 'bonnyread_session', httpOnly: true, sameSite: 'Lax', path: '/' });
  // The cookie is HttpOnly, so page script cannot read it.
  expect(await page.evaluate(() => document.cookie)).toBe('');

  // The cookie session survives a reload.
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  await expectNoSecrets(page, network, stack.forbidden);
});

test('dashboard loads with every panel and passes the accessibility smoke check', async ({ page, stack }) => {
  await signIn(page, stack);
  for (const name of ['Lantern Harbor', 'Releases', 'Activity', 'Library adoption', 'Settings preview', 'Library files', 'Jobs']) {
    await expect(page.getByRole('heading', { name, level: 2 })).toBeVisible();
  }
  await expect(page.getByText('Ready to monitor')).toBeVisible();
  await expect(page.getByText('No download or import activity yet.')).toBeVisible();
  await expect(page.getByText('No files in the catalog.')).toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Dashboard sections' })).toBeVisible();
  await expectAccessible(page, 'dashboard');
});

test('a lost session returns to sign-in and the dashboard keeps working after signing in again', async ({ page, stack, context }) => {
  await signIn(page, stack);
  await context.clearCookies();
  await page.getByRole('button', { name: 'Refresh' }).click();
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  await expect(page.getByRole('alert')).toHaveText('Your session ended. Sign in again.');
  await expectAccessible(page, 'session ended');

  await page.getByLabel('Username').fill(stack.username);
  await page.getByLabel('Password').fill(stack.secrets.owner);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
});

// The first-live contract (api/openapi/first-live.yaml) has no sign-out
// operation, and the dashboard has no sign-out control. Adding one needs a
// shared-contract and Go change, which this suite does not own; see the PR's
// "Proposed shared-contract changes".
test.fixme('signing out clears the session cookie and returns to sign-in', async ({ page, stack, context }) => {
  await signIn(page, stack);
  await page.getByRole('button', { name: 'Sign out' }).click();
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  expect(await context.cookies()).toEqual([]);
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
});
