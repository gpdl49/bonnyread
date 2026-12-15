import assert from 'node:assert/strict';
import { createHmac } from 'node:crypto';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';

test('configure a signed webhook and inspect its test delivery', async ({ page, stack, network }) => {
  const secret = 'synthetic-browser-webhook-signing-secret';
  const token = 'synthetic-webhook-path-token';
  const deliveries: { signature: string; event: string; delivery: string; test: string; body: string }[] = [];
  const receiver = createServer(async (request, response) => {
    if (request.method !== 'POST' || request.url !== `/receiver/${token}`) {
      response.writeHead(404).end();
      return;
    }
    const chunks: Buffer[] = [];
    for await (const chunk of request) chunks.push(Buffer.from(chunk));
    deliveries.push({
      signature: String(request.headers['x-bonnyread-signature']),
      event: String(request.headers['x-bonnyread-event']),
      delivery: String(request.headers['x-bonnyread-delivery']),
      test: String(request.headers['x-bonnyread-test']),
      body: Buffer.concat(chunks).toString()
    });
    response.writeHead(204).end();
  });
  await new Promise<void>((resolve) => receiver.listen(0, '127.0.0.1', resolve));
  try {
    await signIn(page, stack);
    await page.getByRole('link', { name: 'Notifications', exact: true }).click();
    const settings = page.getByRole('region', { name: 'Notifications' });
    const target = settings.getByRole('listitem').filter({ hasText: 'Synthetic webhook' });
    await settings.getByRole('button', { name: 'Add notification' }).click();
    await settings.getByLabel('Name', { exact: true }).fill('Synthetic webhook');
    await settings.getByLabel('Webhook URL').fill(`http://127.0.0.1:${(receiver.address() as AddressInfo).port}/receiver/${token}`);
    await settings.getByLabel('Webhook signing').selectOption('shared');
    await settings.getByLabel('Signing secret', { exact: true }).fill(secret);
    await settings.getByRole('button', { name: 'Add subscription' }).click();
    await settings.getByLabel('Event pattern').fill('file.imported');
    await settings.getByRole('button', { name: 'Save notification' }).click();
    await expect(target).toBeVisible();

    await target.getByRole('button', { name: 'Send test' }).click();
    await expect(settings.getByRole('status')).toHaveText('Test notification sent.');
    await expect(settings.getByRole('heading', { name: 'Deliveries for Synthetic webhook' })).toBeVisible();
    await expect(settings.getByText('sent · HTTP 204')).toBeVisible();
    expect(deliveries).toHaveLength(1);
    const [delivery] = deliveries;
    assert(delivery);
    expect(delivery.test).toBe('true');
    expect(delivery.event).toBe('notification.test');
    expect(delivery.delivery).toMatch(/^[a-f0-9-]{36}$/);
    const [timestamp, signature] = delivery.signature.split(',');
    assert(timestamp);
    const digest = createHmac('sha256', secret).update(`${timestamp.slice(2)}.${delivery.body}`).digest('hex');
    expect(signature).toBe(`v1=${digest}`);
    expect(JSON.parse(delivery.body)).toMatchObject({ specversion: 'bonnyread.event/1', type: 'notification.test' });

    await target.getByRole('button', { name: 'Edit', exact: true }).click();
    await expect(settings.getByLabel('Webhook URL')).toHaveValue('');
    await expect(settings.getByLabel('Event pattern')).toHaveValue('file.imported');
    await expect(settings.getByLabel('Webhook signing')).toHaveValue('keep');
    await settings.getByLabel('Name', { exact: true }).fill('Renamed webhook');
    await settings.getByRole('button', { name: 'Save notification' }).click();
    const renamed = settings.getByRole('listitem').filter({ hasText: 'Renamed webhook' });
    await expect(renamed).toBeVisible();

    await renamed.getByRole('button', { name: 'Delete', exact: true }).click();
    await settings.getByRole('button', { name: 'Delete notification', exact: true }).click();
    await expect(settings.getByText('No notification connections.')).toBeVisible();
    await expectAccessible(page, 'notification settings');
    await expectNoSecrets(page, network, [...stack.forbidden, secret, token]);
  } finally {
    await new Promise<void>((resolve, reject) => receiver.close((error) => error ? reject(error) : resolve()));
  }
});

test('Admin can view script history while script settings and actions are Owner-only', async ({ page, stack, browser }) => {
  await signIn(page, stack);
  await page.getByRole('link', { name: 'Notifications', exact: true }).click();
  const ownerSettings = page.getByRole('region', { name: 'Notifications' });
  await ownerSettings.getByRole('button', { name: 'Add notification' }).click();
  await expect(ownerSettings.getByRole('option', { name: 'Custom script', exact: true })).toHaveCount(1);
  await ownerSettings.getByRole('button', { name: 'Cancel', exact: true }).click();

  const path = '/tmp/bonnyread-synthetic-notification-executable';
  const target = await page.request.post('/api/v1/notification-targets', {
    headers: { Origin: stack.origin },
    data: { name: 'Owner script fixture', driver: 'script', scriptPath: path, enabled: false }
  });
  expect(target.status(), await target.text()).toBe(201);
  const admin = await page.request.post('/api/v1/users', {
    headers: { Origin: stack.origin },
    data: { username: 'notification-admin', role: 'admin', password: 'synthetic-admin-password' }
  });
  expect(admin.status(), await admin.text()).toBe(201);

  const context = await browser.newContext({ baseURL: stack.origin });
  try {
    const adminPage = await context.newPage();
    await adminPage.goto('/');
    await adminPage.getByLabel('Username').fill('notification-admin');
    await adminPage.getByLabel('Password').fill('synthetic-admin-password');
    await adminPage.getByRole('button', { name: 'Sign in' }).click();
    await adminPage.getByRole('link', { name: 'Notifications', exact: true }).click();
    const settings = adminPage.getByRole('region', { name: 'Notifications' });
    const script = settings.getByRole('listitem').filter({ hasText: 'Owner script fixture' });
    await expect(script).toBeVisible();
    await expect(script.getByRole('button')).toHaveText(['Delivery history']);
    await script.getByRole('button', { name: 'Delivery history' }).click();
    await expect(settings.getByRole('heading', { name: 'Deliveries for Owner script fixture' })).toBeVisible();

    await settings.getByRole('button', { name: 'Add notification' }).click();
    await expect(settings.getByRole('option', { name: 'Custom script', exact: true })).toHaveCount(0);
    await expect(settings.getByRole('option', { name: 'Webhook', exact: true })).toHaveCount(1);
    await expect(settings.getByLabel('Executable path')).toHaveCount(0);
    expect(await adminPage.content()).not.toContain(path);
  } finally {
    await context.close();
  }
});
