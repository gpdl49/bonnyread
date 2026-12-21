import { mkdir, stat, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { join } from 'node:path';
import { expect, expectNoSecrets, signIn, test } from './support/fixtures';

test('configure qBittorrent, grab a Torznab release and import it while seeding', async ({ page, stack, network }) => {
  const username = 'torrent-browser-test-user';
  const secret = 'torrent-browser-test-password';
  const indexerKey = 'torznab-browser-test-key';
  const title = 'Lantern.Harbor.2024.1080p.WEB-DL.H264-Torrent';
  const hash = '0123456789012345678901234567890123456789';
  const metainfo = 'd4:infodee';
  let savePath = '';
  let submitted = '';
  let categoryCreated = false;
  let removed = 0;
  let torrentFetches = 0;

  const server = createServer(async (request, response) => {
    try {
      const url = new URL(request.url ?? '/', 'http://127.0.0.1');
      if (url.pathname === '/torznab/api') {
        if (url.searchParams.get('apikey') !== indexerKey) return response.writeHead(403).end();
        switch (url.searchParams.get('t')) {
          case 'caps':
            return response.end('<caps><limits max="100"/><searching><movie-search available="yes" supportedParams="q,year"/></searching><categories><category id="2000" name="Movies"/></categories></caps>');
          case 'movie':
            return response.end(`<rss><channel><item><guid>synthetic-torrent</guid><title>${title}</title><enclosure url="/torznab/api?t=get&amp;id=synthetic" length="100"/><attr name="category" value="2000"/></item></channel></rss>`);
          case 'get':
            torrentFetches++;
            return response.end(metainfo);
          default:
            return response.writeHead(404).end();
        }
      }
      if (url.pathname === '/api/v2/auth/login') {
        const data = new URLSearchParams(await readBody(request));
        if (data.get('username') !== username || data.get('password') !== secret) return response.end(`Fails. ${secret}`);
        return response.setHeader('Set-Cookie', 'SID=fixture-session; Path=/; HttpOnly').end('Ok.');
      }
      if (request.headers.cookie !== 'SID=fixture-session') return response.writeHead(403).end(secret);
      switch (url.pathname) {
        case '/api/v2/app/webapiVersion':
          return response.end('2.14.1');
        case '/api/v2/app/preferences':
          return response.end(JSON.stringify({ save_path: stack.dirs.downloads }));
        case '/api/v2/sync/maindata':
          return response.end(JSON.stringify({ server_state: { free_space_on_disk: 1_000_000_000 } }));
        case '/api/v2/torrents/categories':
          return response.end(categoryCreated ? '{"bonnyread-movies":{}}' : '{}');
        case '/api/v2/torrents/createCategory': {
          const form = new URLSearchParams(await readBody(request));
          categoryCreated = form.get('category') === 'bonnyread-movies';
          return response.writeHead(categoryCreated ? 200 : 400).end();
        }
        case '/api/v2/torrents/add': {
          const body = await readBody(request);
          const form = await new Response(body, { headers: { 'content-type': request.headers['content-type'] ?? '' } }).formData();
          const path = form.get('savepath');
          const file = form.get('torrents');
          if (typeof path !== 'string' || !path.startsWith(join(stack.dirs.downloads, 'bonnyread-movies') + '/') ||
              form.get('category') !== 'bonnyread-movies' || form.get('autoTMM') !== 'false' || !(file instanceof File)) {
            return response.writeHead(400).end();
          }
          submitted = await file.text();
          await mkdir(path, { recursive: true });
          await writeFile(join(path, 'movie.mp4'), 'synthetic torrent payload');
          savePath = path;
          return response.end('Ok.');
        }
        case '/api/v2/torrents/info':
          return response.end(JSON.stringify(savePath ? [{ hash, category: 'bonnyread-movies', save_path: savePath,
            content_path: join(savePath, 'movie.mp4'), state: 'uploading', progress: 1, amount_left: 0 }] : []));
        case '/api/v2/torrents/delete':
          removed++;
          return response.end();
        default:
          return response.writeHead(404).end();
      }
    } catch {
      response.writeHead(500).end();
    }
  });

  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  try {
    const endpoint = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
    await signIn(page, stack);
    const client = page.getByRole('region', { name: 'Download client' });
    await page.getByRole('link', { name: 'Download client', exact: true }).click();
    await client.getByLabel('Base URL').fill(endpoint);
    await client.getByLabel('WebUI username').fill(username);
    await client.getByLabel('WebUI password').fill(secret);
    await client.getByRole('button', { name: 'Save download client' }).click();
    await expect(client.getByText('Download client saved.')).toBeVisible();
    await expect(client.getByLabel('WebUI password')).toHaveValue('');
    await client.getByRole('button', { name: 'Test connection' }).click();
    await expect(client.getByText('Connected. Client version: 2.14.1.')).toBeVisible();

    const indexers = page.getByRole('region', { name: 'Indexers' });
    await indexers.getByRole('button', { name: 'Add indexer' }).click();
    await indexers.getByLabel('Name', { exact: true }).fill('Synthetic Torznab');
    await indexers.getByLabel('Protocol').selectOption('torznab');
    await indexers.getByLabel('Base URL').fill(`${endpoint}/torznab`);
    await indexers.getByLabel('API key').fill(indexerKey);
    await indexers.getByRole('button', { name: 'Save indexer' }).click();
    await expect(indexers.getByText('Synthetic Torznab')).toBeVisible();

    await page.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
    await page.getByRole('button', { name: 'Search releases' }).click();
    const release = page.getByRole('region', { name: 'Releases' }).locator('li.record').filter({ hasText: title });
    await release.getByRole('button', { name: 'Grab release' }).click();
    await expect(page.getByRole('region', { name: 'Activity' }).getByText('Imported', { exact: true })).toBeVisible({ timeout: 25_000 });
    expect(torrentFetches).toBe(1);
    expect(submitted).toBe(metainfo);
    expect(removed).toBe(0);
    expect(stack.nzbfast.adds).toHaveLength(0);
    const [source, destination] = await Promise.all([
      stat(join(savePath, 'movie.mp4'), { bigint: true }),
      stat(join(stack.dirs.library, 'Lantern Harbor (2024)', 'Lantern Harbor (2024).mp4'), { bigint: true })
    ]);
    expect([source.dev, source.ino]).toEqual([destination.dev, destination.ino]);
    await expectNoSecrets(page, network, [username, secret, indexerKey, 'fixture-session']);
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
});

async function readBody(request: AsyncIterable<Buffer>) {
  const chunks: Buffer[] = [];
  for await (const chunk of request) chunks.push(chunk);
  return Buffer.concat(chunks).toString();
}
