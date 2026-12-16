import { createServer, type AddressInfo, type Socket } from 'node:net';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';

type Received = { from: string; to: string[]; user: string; password: string; data: string };

// A minimal plaintext SMTP server on loopback. Bonnyread accepts plaintext
// SMTP only for localhost, which is what this test configures.
function fakeSMTP() {
  const messages: Received[] = [];
  const server = createServer((socket: Socket) => {
    let buffer = '';
    let inData = false;
    let pending = '';
    let current: Received = { from: '', to: [], user: '', password: '', data: '' };
    let login: 'user' | 'password' | undefined;
    const reply = (line: string) => socket.write(`${line}\r\n`);
    reply('220 fake ESMTP');
    socket.on('data', (chunk) => {
      buffer += chunk.toString('utf8');
      let index: number;
      while ((index = buffer.indexOf('\r\n')) >= 0) {
        const line = buffer.slice(0, index);
        buffer = buffer.slice(index + 2);
        if (inData) {
          if (line === '.') {
            inData = false;
            current.data = pending;
            messages.push(current);
            current = { from: '', to: [], user: current.user, password: current.password, data: '' };
            reply('250 queued');
          } else {
            pending += `${line.startsWith('..') ? line.slice(1) : line}\n`;
          }
          continue;
        }
        if (login) {
          const value = Buffer.from(line, 'base64').toString('utf8');
          if (login === 'user') {
            current.user = value;
            login = 'password';
            reply(`334 ${Buffer.from('Password:').toString('base64')}`);
          } else {
            current.password = value;
            login = undefined;
            reply('235 authenticated');
          }
          continue;
        }
        const [verb = '', ...rest] = line.split(' ');
        const argument = rest.join(' ');
        switch (verb.toUpperCase()) {
          case 'EHLO':
            reply('250-fake');
            reply('250-AUTH PLAIN LOGIN');
            reply('250 8BITMIME');
            break;
          case 'AUTH': {
            const [mechanism, initial] = argument.split(' ');
            if (mechanism?.toUpperCase() === 'PLAIN' && initial) {
              const [, user = '', password = ''] = Buffer.from(initial, 'base64').toString('utf8').split('\0');
              current.user = user;
              current.password = password;
              reply('235 authenticated');
            } else {
              login = 'user';
              reply(`334 ${Buffer.from('Username:').toString('base64')}`);
            }
            break;
          }
          case 'MAIL':
            current.from = /<([^>]*)>/.exec(argument)?.[1] ?? '';
            reply('250 ok');
            break;
          case 'RCPT':
            current.to.push(/<([^>]*)>/.exec(argument)?.[1] ?? '');
            reply('250 ok');
            break;
          case 'DATA':
            inData = true;
            pending = '';
            reply('354 send data');
            break;
          case 'QUIT':
            reply('221 bye');
            socket.end();
            break;
          default:
            reply('250 ok');
        }
      }
    });
  });
  return { server, messages };
}

test('configure an email connection, preview its template and send a test', async ({ page, stack, network }) => {
  const username = 'synthetic-browser-smtp-user';
  const password = 'synthetic-browser-smtp-password';
  const { server, messages } = fakeSMTP();
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  try {
    await signIn(page, stack);
    await page.getByRole('link', { name: 'Notifications', exact: true }).click();
    const settings = page.getByRole('region', { name: 'Notifications' });
    await settings.getByRole('button', { name: 'Add notification' }).click();
    await settings.getByLabel('Name', { exact: true }).fill('Synthetic email');
    await settings.getByLabel('Connection type').selectOption('email');
    await settings.getByLabel('SMTP host').fill('127.0.0.1');
    await settings.getByLabel('Connection security').selectOption('none');
    await expect(settings.getByText('Plaintext is accepted only for localhost or a loopback address.')).toBeVisible();
    await settings.getByLabel('SMTP port').fill(String((server.address() as AddressInfo).port));
    await settings.getByLabel('SMTP username').fill(username);
    await settings.getByLabel('SMTP password').fill(password);
    await settings.getByLabel('From address').fill('Bonnyread <bonnyread@example.invalid>');
    await settings.getByLabel('To addresses (one per line)').fill('ops@example.invalid');

    await settings.getByRole('button', { name: 'Add template' }).click();
    await settings.getByLabel('Template event').selectOption('notification.test');
    await expect(settings.getByLabel('Subject template')).toHaveValue('Bonnyread test notification');
    await settings.getByLabel('Subject template').fill('Browser test {{data.nope}}');
    await settings.getByRole('button', { name: 'Preview template' }).click();
    await expect(settings.getByText('Unknown variable "data.nope".')).toBeVisible();
    await settings.getByLabel('Subject template').fill('Browser test from {{instance.name}}');
    await settings.getByLabel('HTML template').fill('<p>{{instance.name}} &amp; friends</p>');
    await settings.getByRole('button', { name: 'Preview template' }).click();
    const preview = settings.getByRole('group', { name: 'Template preview' });
    await expect(preview.getByText('Subject: Browser test from Bonnyread')).toBeVisible();
    await expect(preview.locator('iframe[title="HTML preview"]')).toHaveAttribute('sandbox', '');

    await settings.getByRole('button', { name: 'Add subscription' }).click();
    await settings.getByLabel('Event pattern').fill('file.imported');
    await settings.getByRole('button', { name: 'Save notification' }).click();
    const target = settings.getByRole('listitem').filter({ hasText: 'Synthetic email' });
    await expect(target).toBeVisible();
    await expect(target).toContainText('Email · Enabled');

    await target.getByRole('button', { name: 'Send test' }).click();
    await expect(settings.getByRole('status')).toHaveText('Test notification sent.');
    await expect(settings.getByRole('heading', { name: 'Deliveries for Synthetic email' })).toBeVisible();
    await expect(settings.getByText('notification.test')).toBeVisible();
    expect(messages).toHaveLength(1);
    const [message] = messages;
    expect(message).toMatchObject({ from: 'bonnyread@example.invalid', to: ['ops@example.invalid'], user: username, password });
    expect(message?.data).toContain('Subject: Browser test from Bonnyread');
    expect(message?.data).toContain('X-Bonnyread-Test: true');
    expect(message?.data).toContain('Content-Type: multipart/alternative');

    await target.getByRole('button', { name: 'Edit', exact: true }).click();
    await expect(settings.getByLabel('SMTP password')).toHaveValue('');
    await expect(settings.getByLabel('SMTP password')).toHaveAttribute('placeholder', 'Leave blank to keep the saved password');
    await expect(settings.getByLabel('SMTP username')).toHaveValue('');
    await expect(settings.getByLabel('Subject template')).toHaveValue('Browser test from {{instance.name}}');
    await settings.getByRole('button', { name: 'Cancel', exact: true }).click();

    await expectAccessible(page, 'email notification settings');
    await expectNoSecrets(page, network, [...stack.forbidden, password, username]);
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
});
