import { createServer, type IncomingMessage, type ServerResponse } from 'node:http';
import type { AddressInfo } from 'node:net';
import { expect, expectNoSecrets, signIn, test } from './support/fixtures';

async function serve(handler: (request: IncomingMessage, body: string, response: ServerResponse) => void) {
  const server = createServer(async (request, response) => {
    const chunks: Buffer[] = [];
    for await (const chunk of request) chunks.push(chunk);
    handler(request, Buffer.concat(chunks).toString(), response);
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  return {
    url: `http://127.0.0.1:${(server.address() as AddressInfo).port}`,
    close: () => new Promise<void>((resolve) => server.close(() => resolve()))
  };
}

test('configure Deluge and rTorrent without exposing their credentials', async ({ page, stack, network }) => {
  const password = 'deluge-browser-test-password';
  const cookie = 'deluge-browser-test-session';
  const deluge = await serve((request, body, response) => {
    if (request.url !== '/json') return response.writeHead(404).end();
    const { id, method, params } = JSON.parse(body);
    const reply = (result: unknown) => response.end(JSON.stringify({ id, error: null, result }));
    if (method === 'auth.login') {
      if (params[0] !== password) return reply(false);
      response.setHeader('Set-Cookie', `_session_id=${cookie}; Path=/json`);
      return reply(true);
    }
    if (request.headers.cookie !== `_session_id=${cookie}`) {
      return response.end(JSON.stringify({ id, result: null, error: { message: 'Not authenticated', code: 1 } }));
    }
    if (method === 'web.connected') return reply(true);
    if (method === 'daemon.info') return reply('2.1.1');
    response.end(JSON.stringify({ id, result: null, error: { message: 'Unknown method', code: 2 } }));
  });
  const rtorrent = await serve((request, body, response) => {
    if (request.url !== '/RPC2') return response.writeHead(404).end();
    const value = body.includes('system.client_version') ? '<string>0.9.8</string>' : '<string/>';
    response.end(`<?xml version="1.0"?><methodResponse><params><param><value>${value}</value></param></params></methodResponse>`);
  });
  try {
    await signIn(page, stack);
    const client = page.getByRole('region', { name: 'Download client' });
    await page.getByRole('link', { name: 'Download client', exact: true }).click();
    const connection = client.getByLabel('Connection');

    // Deluge signs in with the Web UI password only.
    await connection.selectOption({ label: 'Deluge Web UI' });
    await expect(client.getByText('Requires Deluge 2')).toBeVisible();
    await expect(client.getByLabel(/username/)).toHaveCount(0);
    await client.getByLabel('Base URL').fill(deluge.url);
    await client.getByLabel('Web UI password').fill(password);
    await client.getByRole('button', { name: 'Save download client' }).click();
    await expect(client.getByText('Download client saved.')).toBeVisible();
    await expect(client.getByLabel('Web UI password')).toHaveValue('');
    await client.getByRole('button', { name: 'Test connection' }).click();
    await expect(client.getByText('Connected. Client version: 2.1.1.')).toBeVisible();
    await page.reload();
    await expect(connection).toHaveValue('deluge');
    await expect(client.getByText(`Deluge Web UI at ${deluge.url}`)).toBeVisible();

    // An rTorrent gateway on a loopback address may have no credentials.
    await connection.selectOption({ label: 'rTorrent XML-RPC' });
    await expect(client.getByText('Requires rTorrent 0.9.8')).toBeVisible();
    await client.getByLabel('XML-RPC endpoint').fill(`${rtorrent.url}/RPC2`);
    await expect(client.getByLabel('Gateway username')).not.toHaveAttribute('required');
    await client.getByRole('button', { name: 'Save download client' }).click();
    await expect(client.getByText('Download client saved.')).toBeVisible();
    await client.getByRole('button', { name: 'Test connection' }).click();
    await expect(client.getByText('Connected. Client version: 0.9.8.')).toBeVisible();
    await expectNoSecrets(page, network, [password, cookie]);
  } finally {
    await deluge.close();
    await rtorrent.close();
  }
});
