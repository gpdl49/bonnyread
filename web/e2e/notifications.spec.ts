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
