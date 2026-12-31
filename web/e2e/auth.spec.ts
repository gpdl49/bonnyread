import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';

test('Owner bootstrap shows sign-in, rejects bad credentials and signs in with a session cookie', async ({ page, stack, network, context }) => {
  // Fresh state: the first open created the Owner from the deployment password file.
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  await expect(page.getByText('Sign in to manage your movie library.')).toBeVisible();
  const warning = page.getByRole('note', { name: 'Connection security' });
  await expect(warning).toHaveCount(0);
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

  await context.addCookies([{ name: 'bonnyread_session', value: 'legacy-fixture', url: stack.origin, sameSite: 'Lax' }]);
  await page.getByLabel('Password').fill(stack.secrets.owner);
  const accepted = page.waitForResponse((response) => response.url().endsWith('/api/v1/auth/login'));
  await page.getByRole('button', { name: 'Sign in' }).click();
  const response = await accepted;
  expect(response.status()).toBe(204);
  expect((await response.headerValues('set-cookie')).some((value) =>
    value.startsWith('__Host-br_session=') && value.includes('; Secure;'))).toBe(true);
  const [cookie, ...others] = await context.cookies();
  expect(others).toEqual([]);
  expect(cookie).toMatchObject({ name: '__Host-br_session', httpOnly: true, secure: true, sameSite: 'Lax', path: '/' });
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  await expect(warning).toHaveCount(0);
  // The cookie is HttpOnly, so page script cannot read it.
  expect(await page.evaluate(() => document.cookie)).toBe('');

  // The cookie session survives a reload.
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  await expectNoSecrets(page, network, stack.forbidden);
});

test('the plain HTTP warning stays on sign-in and across signed-in views', async ({ page, stack }) => {
  // The Go transport test verifies which real origins report this mode.
  await page.route('**/api/v1/meta', async (route) => {
    const response = await route.fetch();
    await route.fulfill({ response, json: { ...(await response.json()), insecureSessionCookie: true } });
  });
  const warning = page.getByRole('note', { name: 'Connection security' });
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  await expect(warning).toContainText('Open Bonnyread using HTTPS.');
  await expect(warning.getByRole('button')).toHaveCount(0);
  await signIn(page, stack);
  await expect(warning).toBeVisible();
  await page.getByRole('link', { name: 'Jobs', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Jobs', level: 1 })).toBeVisible();
  await expect(warning).toBeVisible();
  await page.getByRole('button', { name: 'Sign out' }).click();
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  await expect(warning).toBeVisible();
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
  // The health request is refused after the lists. It must not clear the message.
  let release = () => {};
  const held = new Promise<void>((resolve) => { release = resolve; });
  await page.route('**/api/v1/health', async (route) => {
    await held;
    await route.fulfill({
      status: 401, contentType: 'application/problem+json',
      json: { type: 'about:blank', title: 'Unauthorized', status: 401, code: 'unauthenticated' }
    });
  });
  await signIn(page, stack);
  await context.clearCookies();
  const refused = page.waitForResponse((response) => response.url().endsWith('/api/v1/health') && response.status() === 401);
  await page.getByRole('button', { name: 'Refresh' }).click();
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  await expect(page.getByRole('alert')).toHaveText('Your session ended. Sign in again.');
  release();
  await (await refused).finished();
  await page.unroute('**/api/v1/health');
  await expect(page.getByRole('alert')).toHaveText('Your session ended. Sign in again.');
  await expectAccessible(page, 'session ended');

  await page.getByLabel('Username').fill(stack.username);
  await page.getByLabel('Password').fill(stack.secrets.owner);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
});

test('signing out revokes the session, closes the live stream and returns to sign-in', async ({ page, stack, context, network, request }) => {
  // Track every EventSource the dashboard opens, so the test can prove sign-out closes them.
  await page.addInitScript(() => {
    const Recorded = window.EventSource;
    const streams: EventSource[] = [];
    (window as unknown as { __streams: EventSource[] }).__streams = streams;
    window.EventSource = class extends Recorded {
      constructor(url: string | URL, init?: EventSourceInit) {
        super(url, init);
        streams.push(this);
      }
    };
  });
  await signIn(page, stack);
  const [old, ...others] = await context.cookies();
  expect(others).toEqual([]);
  if (!old) throw new Error('signing in set no session cookie');
  expect(old).toMatchObject({ name: '__Host-br_session', httpOnly: true, secure: true, sameSite: 'Lax', path: '/' });
  const openStreams = () => page.evaluate(() =>
    (window as unknown as { __streams: EventSource[] }).__streams.filter((s) => s.readyState !== EventSource.CLOSED).length);
  expect(await openStreams()).toBeGreaterThan(0);

  await context.addCookies([{ name: 'bonnyread_session', value: 'legacy-fixture', url: stack.origin, sameSite: 'Lax' }]);
  const loggedOut = page.waitForResponse((response) => response.url().endsWith('/api/v1/auth/logout'));
  await page.getByRole('button', { name: 'Sign out' }).click();
  const response = await loggedOut;
  expect(response.status()).toBe(204);
  expect(await response.headerValues('set-cookie')).toEqual([
    expect.stringMatching(/^__Host-br_session=; Path=\/; Expires=[^;]+; Max-Age=0; HttpOnly; Secure; SameSite=Lax$/),
    expect.stringMatching(/^bonnyread_session=; Path=\/; Expires=[^;]+; Max-Age=0; HttpOnly; SameSite=Lax$/)
  ]);
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  await expect(page.getByRole('status')).toHaveText('You signed out.');
  await expect(page.getByRole('alert')).toHaveCount(0);
  expect(await context.cookies()).toEqual([]);
  expect(await openStreams()).toBe(0);
  await expectAccessible(page, 'signed out');

  // The old cookie no longer works against the API, including a repeated sign-out.
  const cookie = { Cookie: `${old.name}=${old.value}` };
  for (const reply of [
    await request.get('/api/v1/items', { headers: cookie }),
    await request.get('/api/v1/events', { headers: cookie }),
    await request.post('/api/v1/auth/logout', { headers: { ...cookie, Origin: stack.origin } })
  ]) {
    expect(reply.status()).toBe(401);
    expect((await reply.json()).code).toBe('unauthenticated');
  }

  await page.reload();
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  await expect(page.getByRole('alert')).toHaveCount(0);

  await page.getByLabel('Username').fill(stack.username);
  await page.getByLabel('Password').fill(stack.secrets.owner);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  await expect(page.getByText('You signed out.')).toHaveCount(0);
  const [renewed] = await context.cookies();
  expect(renewed?.value).not.toBe(old.value);
  await expectNoSecrets(page, network, stack.forbidden);
});
