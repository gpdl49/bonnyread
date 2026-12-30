import { createServer } from 'node:http';
import { connect, type AddressInfo } from 'node:net';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';

test('save default proxy kinds and assign the proxy to a managed indexer', async ({ page, stack, network }) => {
  const username = 'synthetic-browser-proxy-user';
  const password = 'synthetic-browser-proxy-password';
  const expectedAuth = 'Basic ' + Buffer.from(`${username}:${password}`).toString('base64');
  const indexer = createServer((_request, response) => {
    response.end('<caps><searching><movie-search available="yes" supportedParams="q"/></searching></caps>');
  });
  await new Promise<void>((resolve) => indexer.listen(0, '127.0.0.1', resolve));
  const indexerPort = (indexer.address() as AddressInfo).port;
  let tunnels = 0;
  const proxy = createServer();
  proxy.on('connect', (request, socket, head) => {
    if (request.url !== `127.0.0.1:${indexerPort}` || request.headers['proxy-authorization'] !== expectedAuth) {
      socket.end('HTTP/1.1 407 Proxy Authentication Required\r\n\r\n');
      return;
    }
    const upstream = connect(indexerPort, '127.0.0.1', () => {
      tunnels++;
      socket.write('HTTP/1.1 200 Connection Established\r\n\r\n');
      upstream.write(head);
      socket.pipe(upstream).pipe(socket);
    });
    socket.on('error', () => upstream.destroy());
    socket.on('close', () => upstream.destroy());
    upstream.on('error', () => socket.destroy());
    upstream.on('close', () => socket.destroy());
  });
  await new Promise<void>((resolve) => proxy.listen(0, '127.0.0.1', resolve));
  try {
    await signIn(page, stack);
    const indexers = page.getByRole('region', { name: 'Indexers' });
    await indexers.getByRole('button', { name: 'Add indexer' }).click();
    await indexers.getByLabel('Name', { exact: true }).fill('Synthetic proxy indexer');
    await indexers.getByLabel('Base URL').fill(`http://127.0.0.1:${indexerPort}`);
    await indexers.getByRole('button', { name: 'Save indexer' }).click();
    await expect(indexers.getByText('Synthetic proxy indexer')).toBeVisible();

    const settings = page.getByRole('region', { name: 'Proxies and solvers' });
    await settings.getByRole('button', { name: 'Add proxy' }).click();
    const editor = settings.getByRole('form', { name: 'Proxy settings' });
    await editor.getByLabel('Name', { exact: true }).fill('Synthetic CONNECT');
    await editor.getByLabel('URL', { exact: true }).fill(`http://127.0.0.1:${(proxy.address() as AddressInfo).port}`);
    await editor.getByLabel('Proxy username').fill(username);
    await editor.getByLabel('Proxy password').fill(password);
    const kinds = editor.getByRole('group', { name: 'Requests that use the default proxy' });
    await expect(kinds).toBeHidden();
    await editor.getByLabel('Use as the default proxy').check();
    await expect(kinds.getByRole('checkbox', { name: 'Trackers' })).toBeChecked();
    for (const label of ['Download clients (NZBFast)', 'Metadata', 'Sign-in', 'Notifications', 'Feeds']) {
      await expect(kinds.getByRole('checkbox', { name: label })).not.toBeChecked();
    }
    await kinds.getByRole('checkbox', { name: 'Trackers' }).uncheck();
    await kinds.getByRole('checkbox', { name: 'Metadata' }).check();
    await kinds.getByRole('checkbox', { name: 'Feeds' }).check();
    await editor.getByRole('button', { name: 'Save proxy' }).click();
    await expect(settings.getByRole('listitem').filter({ hasText: 'Synthetic CONNECT' })).toBeVisible();
    await page.reload();
    await settings.getByRole('button', { name: 'Edit Synthetic CONNECT' }).click();
    await expect(editor.getByLabel('Use as the default proxy')).toBeChecked();
    await expect(kinds.getByRole('checkbox', { name: 'Trackers' })).not.toBeChecked();
    await expect(kinds.getByRole('checkbox', { name: 'Metadata' })).toBeChecked();
    await expect(kinds.getByRole('checkbox', { name: 'Feeds' })).toBeChecked();
    await expect(editor.getByLabel('Proxy username')).toHaveValue('');
    await expect(editor.getByLabel('Proxy password')).toHaveValue('');
    await kinds.getByRole('checkbox', { name: 'Metadata' }).uncheck();
    await kinds.getByRole('checkbox', { name: 'Feeds' }).uncheck();
    await editor.getByRole('button', { name: 'Save proxy' }).click();
    await expect(settings.getByRole('status')).toHaveText('Outbound settings saved.');

    await page.reload();
    await settings.getByRole('button', { name: 'Edit Synthetic CONNECT' }).click();
    await expect(kinds.locator('input:checked')).toHaveCount(0);
    await editor.getByRole('button', { name: 'Cancel' }).click();

    await settings.getByRole('button', { name: 'Assign to indexer' }).click();
    const form = settings.getByRole('form', { name: 'Outbound assignment' });
    await form.getByLabel('Indexer').selectOption({ label: 'Synthetic proxy indexer' });
    await form.getByLabel('Proxy', { exact: true }).selectOption({ label: 'Synthetic CONNECT' });
    await form.getByRole('button', { name: 'Save assignment' }).click();
    await expect(settings.getByRole('status')).toHaveText('Outbound assignment saved.');

    const row = indexers.getByRole('listitem').filter({ hasText: 'Synthetic proxy indexer' });
    await row.getByRole('button', { name: 'Test connection' }).click();
    await expect(indexers.getByText('Connection successful. Search modes: movie.')).toBeVisible();
    expect(tunnels).toBeGreaterThan(0);
    await expectAccessible(page, 'outbound settings');
    await expectNoSecrets(page, network, [...stack.forbidden, username, password, expectedAuth]);
  } finally {
    await Promise.all([new Promise<void>((resolve) => proxy.close(() => resolve())),
      new Promise<void>((resolve) => indexer.close(() => resolve()))]);
  }
});
