import { createServer, type IncomingMessage } from 'node:http';
import type { AddressInfo } from 'node:net';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';

type Received = { path: string; body: Record<string, unknown> };

// A loopback stand-in for the Telegram Bot API (PLT-079). The connection's API
// URL points here instead of api.telegram.org.
function fakeTelegram() {
  const requests: Received[] = [];
  const server = createServer((request: IncomingMessage, response) => {
    let raw = '';
    request.on('data', (chunk) => { raw += chunk; });
    request.on('end', () => {
      requests.push({ path: request.url ?? '', body: raw ? JSON.parse(raw) : {} });
      response.writeHead(200, { 'Content-Type': 'application/json' });
      response.end('{"ok":true}');
    });
  });
  return { server, requests };
}

test('configure a Telegram connection and send a test', async ({ page, stack, network }) => {
  const token = '123456:synthetic-browser-telegram-token';
  const chat = '-1005550001234'; // Differs from the form placeholder, which ships in the bundle.
  const { server, requests } = fakeTelegram();
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  try {
    await signIn(page, stack);
    await page.getByRole('link', { name: 'Notifications', exact: true }).click();
    const settings = page.getByRole('region', { name: 'Notifications' });
    await settings.getByRole('button', { name: 'Add notification' }).click();
    await settings.getByLabel('Name', { exact: true }).fill('Synthetic Telegram');
    await settings.getByLabel('Connection type').selectOption('telegram');
    await settings.getByLabel('Bot API URL').fill(`http://127.0.0.1:${(server.address() as AddressInfo).port}`);
    await settings.getByLabel('Bot token').fill(token);
    await settings.getByLabel('Chat ID or @channel').fill(chat);
    await settings.getByRole('button', { name: 'Add template' }).click();
    await settings.getByLabel('Template event').selectOption('notification.test');
    await settings.getByLabel('Subject template').fill('Telegram test from {{instance.name}}');
    await settings.getByRole('button', { name: 'Save notification' }).click();
    const target = settings.getByRole('listitem').filter({ hasText: 'Synthetic Telegram' });
    await expect(target).toContainText('Telegram · Enabled');

    await target.getByRole('button', { name: 'Send test' }).click();
    await expect(settings.getByRole('status')).toHaveText('Test notification sent.');
    expect(requests).toHaveLength(1);
    expect(requests[0]?.path).toBe(`/bot${token}/sendMessage`);
    expect(requests[0]?.body).toMatchObject({ chat_id: chat, disable_web_page_preview: true });
    expect(String(requests[0]?.body.text)).toContain('Telegram test from Bonnyread');

    await target.getByRole('button', { name: 'Edit', exact: true }).click();
    await expect(settings.getByLabel('Bot token')).toHaveValue('');
    await expect(settings.getByLabel('Bot token')).toHaveAttribute('placeholder', 'Leave blank to keep the saved token');
    await expect(settings.getByLabel('Chat ID or @channel')).toHaveValue('');
    await settings.getByRole('button', { name: 'Cancel', exact: true }).click();

    await expectAccessible(page, 'message notification settings');
    await expectNoSecrets(page, network, [...stack.forbidden, token, chat]);
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
});
