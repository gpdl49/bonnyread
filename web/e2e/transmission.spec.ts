import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { expect, expectNoSecrets, signIn, test } from './support/fixtures';

test('select Transmission, test it and keep its credentials out of the browser', async ({ page, stack, network }) => {
  const username = 'transmission-browser-test-user';
  const secret = 'transmission-browser-test-password';
  const session = 'transmission-browser-test-session';
  const authorization = `Basic ${Buffer.from(`${username}:${secret}`).toString('base64')}`;
  let rpcVersion = 17;
  let challenges = 0;
  const server = createServer(async (request, response) => {
    const chunks: Buffer[] = [];
    for await (const chunk of request) chunks.push(chunk);
    if (request.url !== '/transmission/rpc') return response.writeHead(404).end();
    if (request.headers.authorization !== authorization) return response.writeHead(401).end(secret);
    if (request.headers['x-transmission-session-id'] !== session) {
      challenges++;
      return response.writeHead(409, { 'X-Transmission-Session-Id': session }).end();
    }
    const { method } = JSON.parse(Buffer.concat(chunks).toString());
    const known = method === 'session-get';
    response.end(JSON.stringify(known
      ? { result: 'success', arguments: { 'rpc-version': rpcVersion, version: '4.0.6 (fixture)', 'download-dir': stack.dirs.downloads } }
      : { result: 'method name not recognized' }));
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  try {
    const endpoint = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
    await signIn(page, stack);
    const client = page.getByRole('region', { name: 'Download client' });
    await page.getByRole('link', { name: 'Download client', exact: true }).click();

    // qBittorrent stays the default, and key-only modes ask for no username.
    const connection = client.getByLabel('Connection');
    await expect(connection).toHaveValue('cookie');
    await expect(client.getByLabel('WebUI username')).toBeVisible();
    await connection.selectOption('qui');
    await expect(client.getByLabel('Client proxy key')).toBeVisible();
    await expect(client.getByLabel(/username/)).toHaveCount(0);

    await connection.selectOption({ label: 'Transmission RPC' });
    await expect(client.getByText('Requires Transmission 4.0.x (RPC v17)')).toBeVisible();
    await client.getByLabel('Base URL').fill(endpoint);
    await client.getByLabel('RPC username').fill(username);
    await client.getByLabel('RPC password').fill(secret);
    await client.getByRole('button', { name: 'Save download client' }).click();
    await expect(client.getByText('Download client saved.')).toBeVisible();
    await expect(client.getByLabel('RPC username')).toHaveValue('');
    await expect(client.getByLabel('RPC password')).toHaveValue('');
    await client.getByRole('button', { name: 'Test connection' }).click();
    await expect(client.getByText('Connected. Client version: 4.0.6 (fixture).')).toBeVisible();
    expect(challenges).toBeGreaterThan(0);

    await page.reload();
    await expect(connection).toHaveValue('transmission');
    await expect(client.getByText(`Transmission RPC at ${endpoint}`)).toBeVisible();
    await expect(client.getByLabel('RPC username')).toHaveValue('');
    await expect(client.getByLabel('RPC password')).toHaveValue('');

    rpcVersion = 18;
    await client.getByRole('button', { name: 'Test connection' }).click();
    await expect(client.getByRole('alert')).toContainText('Use Transmission 4.0.x (RPC v17)');
    await expectNoSecrets(page, network, [username, secret, session]);
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
});
