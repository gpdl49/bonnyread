import { mkdir, stat, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { join } from 'node:path';
import { expect, expectNoSecrets, signIn, test } from './support/fixtures';

// A torrent that imports keeps seeding until the indexer's obligation is met,
// shows its progress in Activity, and leaves the client after its goal.
test('a seeding torrent shows its progress and is removed after its seed goal', async ({ page, stack, network }) => {
  const username = 'seeding-browser-test-user';
  const secret = 'seeding-browser-test-password';
  const indexerKey = 'torznab-seeding-test-key';
  const title = 'Lantern.Harbor.2024.1080p.WEB-DL.H264-Seeding';
  const hash = 'abcdefabcdefabcdefabcdefabcdefabcdefabcd';
  let savePath = '';
  let categoryCreated = false;
  let ratio = 0.25;
  let seedingTime = 1800;
  const deletes: string[] = [];

  const server = createServer(async (request, response) => {
    try {
      const url = new URL(request.url ?? '/', 'http://127.0.0.1');
      if (url.pathname === '/torznab/api') {
        if (url.searchParams.get('apikey') !== indexerKey) return response.writeHead(403).end();
        switch (url.searchParams.get('t')) {
          case 'caps':
            return response.end('<caps><limits max="100"/><searching><movie-search available="yes" supportedParams="q,year"/></searching><categories><category id="2000" name="Movies"/></categories></caps>');
          case 'movie':
            return response.end(`<rss><channel><item><guid>synthetic-seeding</guid><title>${title}</title><enclosure url="/torznab/api?t=get&amp;id=seeding" length="100"/><attr name="category" value="2000"/><attr name="minimumratio" value="1"/><attr name="minimumseedtime" value="7200"/></item></channel></rss>`);
          case 'get':
            return response.end('d4:infodee');
          default:
            return response.writeHead(404).end();
        }
      }
      if (url.pathname === '/api/v2/auth/login') {
        const data = new URLSearchParams(await readBody(request));
        if (data.get('username') !== username || data.get('password') !== secret) return response.end(`Fails. ${secret}`);
        return response.setHeader('Set-Cookie', 'SID=seeding-session; Path=/; HttpOnly').end('Ok.');
      }
      if (request.headers.cookie !== 'SID=seeding-session') return response.writeHead(403).end(secret);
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
          if (typeof path !== 'string' || !path.startsWith(join(stack.dirs.downloads, 'bonnyread-movies') + '/')) {
            return response.writeHead(400).end();
          }
          await mkdir(path, { recursive: true });
          await writeFile(join(path, 'movie.mp4'), 'synthetic seeding payload');
          savePath = path;
          return response.end('Ok.');
        }
        case '/api/v2/torrents/info':
          return response.end(JSON.stringify(savePath && !deletes.length ? [{
            hash, category: 'bonnyread-movies', save_path: savePath, content_path: join(savePath, 'movie.mp4'),
            state: 'uploading', progress: 1, amount_left: 0, private: true, ratio, seeding_time: seedingTime,
            num_seeds: 4, num_leechs: 2, size: 25, downloaded: 25
          }] : []));
        case '/api/v2/torrents/delete': {
          const form = new URLSearchParams(await readBody(request));
          if (form.get('hashes') !== hash) return response.writeHead(400).end();
          deletes.push(form.get('deleteFiles') ?? '');
          return response.end();
        }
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
    await client.getByLabel('Seeding check interval (seconds)').fill('1');
    await client.getByRole('button', { name: 'Save download client' }).click();
    await expect(client.getByText('Download client saved.')).toBeVisible();
    await expect(client.getByLabel('Seeding check interval (seconds)')).toHaveValue('1');

    const indexers = page.getByRole('region', { name: 'Indexers' });
    await indexers.getByRole('button', { name: 'Add indexer' }).click();
    await indexers.getByLabel('Name', { exact: true }).fill('Synthetic seeding Torznab');
    await indexers.getByLabel('Protocol').selectOption('torznab');
    await indexers.getByLabel('Base URL').fill(`${endpoint}/torznab`);
    await indexers.getByLabel('API key').fill(indexerKey);
    await indexers.getByRole('button', { name: 'Save indexer' }).click();
    await expect(indexers.getByText('Synthetic seeding Torznab')).toBeVisible();

    await page.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
    await page.getByRole('button', { name: 'Search releases' }).click();
    const release = page.getByRole('region', { name: 'Releases' }).locator('li.record').filter({ hasText: title });
    await release.getByRole('button', { name: 'Grab release' }).click();

    const activity = page.getByRole('region', { name: 'Activity' });
    const progress = activity.getByRole('group', { name: 'Seeding progress' });
    await expect(activity.getByText('Imported', { exact: true })).toBeVisible({ timeout: 25_000 });
    await expect(progress).toBeVisible({ timeout: 15_000 });
    await expect(activity.getByText('Seeding · Private tracker')).toBeVisible();
    await expect(progress.getByText('0.25 of 1.00')).toBeVisible();
    await expect(progress.getByText('30 min of 2 h')).toBeVisible();
    await expect(progress.getByText('ratio or time (from the indexer)')).toBeVisible();
    await expect(progress.getByText('ratio 0.75 or 1 h 30 min')).toBeVisible();
    expect(deletes).toHaveLength(0);

    ratio = 0.6;
    await expect(progress.getByText('0.60 of 1.00')).toBeVisible({ timeout: 15_000 });
    expect(deletes).toHaveLength(0);

    // The obligation is met: the torrent leaves the client and the seeding
    // progress disappears. The default policy keeps the data.
    seedingTime = 7200;
    await expect(progress).toBeHidden({ timeout: 15_000 });
    await expect(activity.getByText('Torrent removed; data kept', { exact: true })).toBeVisible({ timeout: 15_000 });
    await expect(activity.getByText(/^Removed from client/)).toBeVisible();
    expect(deletes).toEqual(['false']);
    const [source, destination] = await Promise.all([
      stat(join(savePath, 'movie.mp4'), { bigint: true }),
      stat(join(stack.dirs.library, 'Lantern Harbor (2024)', 'Lantern Harbor (2024).mp4'), { bigint: true })
    ]);
    expect([source.dev, source.ino]).toEqual([destination.dev, destination.ino]);
    await expectNoSecrets(page, network, [username, secret, indexerKey, 'seeding-session']);
  } finally {
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
});

async function readBody(request: AsyncIterable<Buffer>) {
  const chunks: Buffer[] = [];
  for await (const chunk of request) chunks.push(chunk);
  return Buffer.concat(chunks).toString();
}
