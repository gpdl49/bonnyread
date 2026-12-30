import { createHmac } from 'node:crypto';
import type { Locator, Page } from '@playwright/test';
import { expect, expectAccessible, expectNoSecrets, Network, signIn, test } from './support/fixtures';
import type { Stack } from './support/stack';

function base32(value: string) {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  const bytes: number[] = [];
  let bits = 0;
  let buffer = 0;
  for (const char of value.replace(/=+$/, '').toUpperCase()) {
    const index = alphabet.indexOf(char);
    if (index < 0) throw new Error(`invalid base32 character ${char}`);
    buffer = (buffer << 5) | index;
    bits += 5;
    if (bits >= 8) {
      bits -= 8;
      bytes.push((buffer >> bits) & 0xff);
      buffer &= (1 << bits) - 1;
    }
  }
  return Buffer.from(bytes);
}

/** RFC 6238 TOTP: HMAC-SHA1, 30-second steps, 6 digits. */
function totp(secret: string, step: number) {
  const counter = Buffer.alloc(8);
  counter.writeBigUInt64BE(BigInt(step));
  const mac = createHmac('sha1', base32(secret)).update(counter).digest();
  const offset = mac[mac.length - 1]! & 0x0f;
  return String((mac.readUInt32BE(offset) & 0x7fffffff) % 1_000_000).padStart(6, '0');
}

const currentStep = () => Math.floor(Date.now() / 30_000);

/**
 * Hands out codes for increasing steps. The server accepts one step either side
 * of now and never a step at or before the last one used, so the second code is
 * the next step's; only a third code within one step has to wait.
 */
class Authenticator {
  private last = -Infinity;

  constructor(readonly secret: string) {}

  async code() {
    const step = Math.max(currentStep(), this.last + 1);
    while (step > currentStep() + 1) await new Promise((resolve) => setTimeout(resolve, 500));
    this.last = step;
    return totp(this.secret, step);
  }

  /** A well-formed code that no accepted step produces. */
  wrong() {
    const now = currentStep();
    const valid = new Set([-1, 0, 1, 2].map((delta) => totp(this.secret, now + delta)));
    for (let n = 123456; ; n++) {
      const code = String(n % 1_000_000).padStart(6, '0');
      if (!valid.has(code)) return code;
    }
  }
}

const securitySection = (page: Page) => page.getByRole('region', { name: 'Security', exact: true });

async function submitPassword(page: Page, stack: Stack) {
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
  await page.getByLabel('Username').fill(stack.username);
  await page.getByLabel('Password').fill(stack.secrets.owner);
  await page.getByRole('button', { name: 'Sign in' }).click();
}

async function signOut(page: Page) {
  await page.getByRole('button', { name: 'Sign out' }).click();
  await expect(page.getByRole('heading', { name: 'Owner sign-in' })).toBeVisible();
}

async function verify(page: Page, proof: { code: string } | { recoveryCode: string }) {
  await expect(page.getByRole('heading', { name: 'Two-step verification', level: 1 })).toBeVisible();
  if ('recoveryCode' in proof) {
    await page.getByRole('button', { name: 'Use a recovery code' }).click();
    await page.getByLabel('Recovery code').fill(proof.recoveryCode);
  } else {
    await page.getByLabel('Authentication code').fill(proof.code);
  }
  await page.getByRole('button', { name: 'Verify' }).click();
}

/** Reads the setup key, confirms it with a current code and returns the ten recovery codes after dismissing them. */
async function enrol(page: Page, scope: Locator | Page, label: string) {
  const authenticator = new Authenticator(await scope.getByLabel('Setup key').inputValue());
  expect(authenticator.secret).toMatch(/^[A-Z2-7]+=*$/);
  expect(await scope.getByLabel('Setup URI').inputValue()).toMatch(/^otpauth:\/\/totp\/.+secret=/);
  await expectAccessible(page, `${label}: setup key`);

  await scope.getByLabel('Authentication code').fill(authenticator.wrong());
  await scope.getByRole('button', { name: 'Confirm setup' }).click();
  await expect(page.getByRole('alert')).toHaveText('The code is invalid.');

  await scope.getByLabel('Authentication code').fill(await authenticator.code());
  await scope.getByRole('button', { name: 'Confirm setup' }).click();
  const codes = scope.getByRole('list', { name: 'Recovery codes' }).getByRole('listitem');
  await expect(codes).toHaveCount(10);
  const recovery = (await codes.allTextContents()).map((code) => code.trim());
  expect(new Set(recovery).size).toBe(10);
  await expectAccessible(page, `${label}: recovery codes`);
  await scope.getByRole('button', { name: 'I saved these codes' }).click();
  await expect(codes).toHaveCount(0);
  expect(await page.content()).not.toContain(recovery[0]);
  return { authenticator, recovery };
}

test('an Owner enrols TOTP from Security and signs in with a code or a single-use recovery code', async ({ page, stack }) => {
  await signIn(page, stack);
  const security = securitySection(page);
  // The stack listens on 127.0.0.1 only, so TOTP is optional (IAM-024).
  await expect(security.getByText('Not enrolled', { exact: true })).toBeVisible();
  await expect(security.getByText('Not required', { exact: true })).toBeVisible();
  await expect(security.getByText('Loopback only', { exact: true })).toBeVisible();
  await expectAccessible(page, 'security section');

  await security.getByRole('button', { name: 'Set up two-step verification' }).click();
  const { authenticator, recovery } = await enrol(page, security, 'optional enrolment');
  await expect(security.getByText('Enrolled', { exact: true })).toBeVisible();
  await expect(security.getByText('10 remaining', { exact: true })).toBeVisible();
  await expect(security.getByRole('button', { name: 'Turn off two-step verification' })).toBeEnabled();

  // Password alone no longer signs in: the second step asks for a code.
  await signOut(page);
  await submitPassword(page, stack);
  await expect(page.getByRole('heading', { name: 'Two-step verification', level: 1 })).toBeVisible();
  await expect(page.getByLabel('Authentication code')).toHaveAttribute('autocomplete', 'one-time-code');
  await expect(page.getByLabel('Authentication code')).toHaveAttribute('inputmode', 'numeric');
  await expectAccessible(page, 'second sign-in step');
  await verify(page, { code: authenticator.wrong() });
  await expect(page.getByRole('alert')).toHaveText('The code is invalid.');
  await expectAccessible(page, 'second sign-in step with error');
  await verify(page, { code: await authenticator.code() });
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();

  // A recovery code signs in once.
  await signOut(page);
  await submitPassword(page, stack);
  await verify(page, { recoveryCode: recovery[0]! });
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  await expect(securitySection(page).getByText('9 remaining', { exact: true })).toBeVisible();

  await signOut(page);
  await submitPassword(page, stack);
  await verify(page, { recoveryCode: recovery[0]! });
  await expect(page.getByRole('alert')).toHaveText('The code is invalid.');
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toHaveCount(0);
});

test('API keys are shown once, work only as headers and stop working when revoked', async ({ page, stack, request }) => {
  // Every response with its method and status, so the creation responses can be told apart.
  const responses: Promise<{ method: string; path: string; status: number; text: string }>[] = [];
  page.on('response', (response) => responses.push((async () => ({
    method: response.request().method(),
    path: new URL(response.url()).pathname,
    status: response.status(),
    text: JSON.stringify(await response.allHeaders().catch(() => ({}))) +
      ((response.headers()['content-type'] ?? '').startsWith('text/event-stream') ? '' : await response.text().catch(() => ''))
  }))()));

  await signIn(page, stack);
  const security = securitySection(page);
  await expect(security.getByText('No API keys yet.')).toBeVisible();

  async function create(name: string, fill: () => Promise<void>) {
    await security.getByLabel('Key name').fill(name);
    await fill();
    const created = page.waitForResponse((response) =>
      response.request().method() === 'POST' && new URL(response.url()).pathname === '/api/v1/api-keys');
    await security.getByRole('button', { name: 'Create key' }).click();
    expect((await created).status()).toBe(201);
    const field = security.getByLabel('API key secret');
    const secret = await field.inputValue();
    expect(secret).toMatch(/^brk_[a-z2-7]{16}_[A-Za-z0-9_-]{43}$/);
    return { field, secret };
  }

  // IAM-074 preset: a metrics service account. It starts with no scope (IAM-071).
  const metrics = await create('Metrics scraper', async () => {
    await security.getByLabel('Preset').selectOption('metrics');
    await expect(security.getByLabel('Service account')).toBeChecked();
    await expect(security.getByText('The account starts with no scope: the key can do nothing until a Service account assignment is added under Users.')).toBeVisible();
  });
  await expect(security.getByTestId('service-account-scope')).toHaveText(
    'The service account Metrics scraper has no scope yet, so this key can do nothing. Give it a Service account assignment under Users, Assignments.');
  await expectAccessible(page, 'new API key');
  await security.getByRole('button', { name: 'Done' }).click();
  await expect(metrics.field).toHaveCount(0);

  // A key the Owner holds, with an explicit permission.
  const reader = await create('Library reader', async () => {
    await expect(security.getByLabel('Service account')).not.toBeChecked();
    await security.getByLabel('Permissions').fill('library:read');
  });
  await security.getByRole('button', { name: 'Done' }).click();
  await expect(reader.field).toHaveCount(0);
  const secrets = [metrics.secret, reader.secret];

  // After Done nothing in the page, its storage or any later response holds a secret.
  const later = new Network(page);
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  const readerItem = security.getByRole('listitem').filter({ hasText: 'Library reader' });
  await expect(readerItem.getByText('Active', { exact: true })).toBeVisible();
  await expect(security.getByRole('listitem').filter({ hasText: 'Metrics scraper' })).toContainText('service account');
  await expectNoSecrets(page, later, secrets);
  await expectAccessible(page, 'API key list');
  const leaks = (await Promise.all(responses))
    .filter((response) => !(response.method === 'POST' && response.path === '/api/v1/api-keys' && response.status === 201))
    .filter((response) => secrets.some((secret) => response.text.includes(secret)))
    .map((response) => `${response.method} ${response.path}`);
  expect(leaks).toEqual([]);

  // Headers authenticate; a query parameter is rejected.
  const headerForms: Record<string, string>[] = [{ 'X-Api-Key': reader.secret }, { Authorization: `Bearer ${reader.secret}` }];
  for (const headers of headerForms) {
    const me = await request.get('/api/v1/auth/me', { headers });
    expect(me.status()).toBe(200);
    expect(await me.json()).toMatchObject({ user: { username: stack.username }, credentialKind: 'api_key' });
  }
  const metricsMe = await request.get('/api/v1/auth/me', { headers: { 'X-Api-Key': metrics.secret } });
  expect(metricsMe.status()).toBe(200);
  expect(await metricsMe.json()).toMatchObject({ user: { kind: 'service' }, credentialKind: 'api_key', permissions: [], assignments: [] });
  expect((await request.get('/metrics', { headers: { 'X-Api-Key': metrics.secret } })).status()).toBe(403);

  // The Users panel shows the account without scope; the Owner gives it a Service assignment.
  const users = page.getByRole('region', { name: 'Users' });
  const serviceRow = users.getByRole('row').filter({ has: page.getByRole('rowheader', { name: 'Metrics scraper', exact: true }) });
  await expect(serviceRow.getByText('No scope: no access')).toBeVisible();
  await serviceRow.getByRole('button', { name: 'Assignments for Metrics scraper', exact: true }).click();
  await expect(users.getByText('No assignments: Metrics scraper has no scope, so its API keys can do nothing until you add one.')).toBeVisible();
  const assign = users.getByRole('form', { name: 'Add an assignment' });
  await expect(assign.getByLabel('Role', { exact: true }).locator('option')).toHaveText(['Service account']);
  await assign.getByRole('button', { name: 'Add assignment' }).click();
  await expect(users.getByRole('status')).toContainText('Added a Service account assignment for Metrics scraper.');
  await expect(serviceRow.getByRole('listitem')).toHaveText(['Service account · All media kinds · All library groups']);
  const assignedMe = await request.get('/api/v1/auth/me', { headers: { 'X-Api-Key': metrics.secret } });
  expect(await assignedMe.json()).toMatchObject({ permissions: ['metrics:read'] });
  expect((await request.get('/metrics', { headers: { 'X-Api-Key': metrics.secret } })).status()).toBe(200);
  await users.getByRole('button', { name: 'Close assignments for Metrics scraper', exact: true }).click();
  const query = await request.get(`/api/v1/auth/me?apikey=${encodeURIComponent(reader.secret)}`);
  expect(query.status()).toBe(400);
  expect((await query.json()).code).toBe('query_credential_rejected');

  // Revoking asks for confirmation first.
  await readerItem.getByRole('button', { name: 'Revoke Library reader', exact: true }).click();
  await expect(readerItem.getByText('Revoke Library reader? Apps using it stop working immediately.')).toBeVisible();
  await readerItem.getByRole('button', { name: 'Confirm revoke Library reader', exact: true }).click();
  await expect(readerItem.locator('.pill').getByText('Revoked', { exact: true })).toBeVisible();
  await expect(page.getByRole('status').filter({ hasText: 'Revoked Library reader.' })).toBeVisible();
  const revoked = await request.get('/api/v1/auth/me', { headers: { 'X-Api-Key': reader.secret } });
  expect(revoked.status()).toBe(401);
  expect((await revoked.json()).code).toBe('credential_revoked');
  await expectNoSecrets(page, later, secrets);
});

test('on a server reachable from other devices an Owner must enrol TOTP before the dashboard loads', async ({ page, stack }) => {
  // Listening on all interfaces makes the server not loopback-only (IAM-024).
  await stack.kill();
  stack['env'].BONNYREAD_HTTP_ADDR = `0.0.0.0:${new URL(stack.origin).port}`;
  await stack.start();

  await page.goto('/');
  await submitPassword(page, stack);
  const heading = page.getByRole('heading', { name: 'Set up two-step verification', level: 1 });
  await expect(heading).toBeVisible();
  await expect(heading).toBeFocused();
  await expect(page.getByText('required for this account because this server is reachable from other devices')).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toHaveCount(0);
  await expect(page.getByRole('navigation', { name: 'Dashboard sections' })).toHaveCount(0);

  // The session can only enrol: everything else is refused.
  const blocked = await page.request.get('/api/v1/items');
  expect(blocked.status()).toBe(403);
  expect((await blocked.json()).code).toBe('totp_enrolment_required');

  // A reload keeps the enrolment-only screen.
  await page.reload();
  await expect(heading).toBeVisible();
  await expect(page.getByLabel('Setup key')).toBeVisible();

  await enrol(page, page, 'required enrolment');
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  const security = securitySection(page);
  await expect(security.getByText('Enrolled', { exact: true })).toBeVisible();
  await expect(security.getByText('Required', { exact: true })).toBeVisible();
  await expect(security.getByText('Reachable from other devices', { exact: true })).toBeVisible();
  await expect(security.getByRole('button', { name: 'Turn off two-step verification' })).toBeDisabled();
  await expect(security.getByText('so it cannot be turned off')).toBeVisible();
  expect((await page.request.get('/api/v1/items')).status()).toBe(200);
  await expectAccessible(page, 'dashboard with required TOTP');
});
