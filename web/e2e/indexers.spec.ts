import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';

test('manage indexers and disable Grab for a Torznab result', async ({ page, stack, network }) => {
  const key = 'synthetic-browser-indexer-secret';
  const queries: string[] = [];
  const server = createServer((request, response) => {
    const url = new URL(request.url ?? '/', 'http://127.0.0.1');
    if (url.searchParams.get('apikey') !== key) {
      response.writeHead(401).end();
      return;
    }
    const action = url.searchParams.get('t') ?? '';
    const torrent = url.pathname === '/torznab/api';
    queries.push(torrent ? `torznab:${action}` : action);
    response.setHeader('Content-Type', 'application/xml');
    if (action === 'caps') {
      response.end('<caps><limits max="100"/><searching><movie-search available="yes" supportedParams="q,year"/></searching><categories><category id="2000" name="Movies"/></categories></caps>');
    } else if (action === 'movie') {
      const group = torrent ? 'Torrent' : 'Managed';
      response.end(`<rss><channel><item><guid>managed-movie</guid><title>Lantern.Harbor.2024.1080p.WEB-DL.H264-${group}</title><enclosure url="/api?t=get&amp;id=managed-movie" length="100"/><attr name="category" value="2000"/></item></channel></rss>`);
    } else {
      response.writeHead(400).end();
    }
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  try {
    await signIn(page, stack);
    await page.getByRole('link', { name: 'Indexers', exact: true }).click();
    const settings = page.getByRole('region', { name: 'Indexers' });
    const endpoint = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
    const indexer = (name: string) => settings.getByRole('listitem').filter({ hasText: name });

    async function add(name: string, driver: 'newznab' | 'torznab') {
      await settings.getByRole('button', { name: 'Add indexer' }).click();
      await settings.getByLabel('Name', { exact: true }).fill(name);
      await settings.getByLabel('Protocol').selectOption(driver);
      await settings.getByLabel('Base URL').fill(driver === 'torznab' ? `${endpoint}/torznab` : endpoint);
      await settings.getByLabel('API key').fill(key);
      await settings.getByRole('button', { name: 'Save indexer' }).click();
      await expect(indexer(name)).toBeVisible();
    }

    await add('Synthetic Newznab', 'newznab');
    await add('Synthetic Torznab', 'torznab');
    await indexer('Synthetic Newznab').getByRole('button', { name: 'Test connection' }).click();
    await expect(settings.getByText('Connection successful. Search modes: movie.')).toBeVisible();
    expect(queries).toEqual(['caps']);

    await page.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
    await page.getByRole('button', { name: 'Search releases' }).click();
    const releases = page.getByRole('region', { name: 'Releases' });
    const nzb = releases.locator('li.record').filter({ hasText: 'Lantern.Harbor.2024.1080p.WEB-DL.H264-Managed' });
    const torrent = releases.locator('li.record').filter({ hasText: 'Lantern.Harbor.2024.1080p.WEB-DL.H264-Torrent' });
    await expect(nzb.getByRole('button', { name: 'Grab release' })).toBeEnabled();
    await expect(torrent.getByRole('button', { name: 'Grab release' })).toBeDisabled();
    await expect(torrent.getByText('torrent_client_unavailable')).toBeVisible();
    expect(queries.filter((action) => !action.startsWith('torznab:'))).toEqual(['caps', 'movie']);
    expect(queries.filter((action) => action.startsWith('torznab:'))).toEqual(['torznab:caps', 'torznab:movie']);
    const frames = await page.evaluate(() => window.__sse.filter((event) => event.type === 'search.indexer_completed').map((event) => JSON.parse(event.data)));
    expect(frames).toContainEqual(expect.objectContaining({ indexerId: expect.stringMatching(/^[\da-f-]{36}$/), outcome: 'ok', count: 1 }));

    await indexer('Synthetic Newznab').getByRole('button', { name: 'Edit', exact: true }).click();
    await expect(settings.getByLabel('API key')).toHaveValue('');
    await settings.getByLabel('Name', { exact: true }).fill('Renamed Newznab');
    await settings.getByRole('button', { name: 'Save indexer' }).click();
    await expect(settings.getByText('Renamed Newznab')).toBeVisible();
    await expect.poll(() => queries.filter((action) => action === 'caps').length).toBe(2);
    for (const name of ['Renamed Newznab', 'Synthetic Torznab']) {
      await indexer(name).getByRole('button', { name: 'Delete', exact: true }).click();
      await settings.getByRole('button', { name: 'Delete indexer', exact: true }).click();
      await expect(indexer(name)).toHaveCount(0);
    }
    await expect(settings.getByText('No managed indexers.')).toBeVisible();
    await expectAccessible(page, 'indexer settings');
    await expectNoSecrets(page, network, [...stack.forbidden, key]);
  } finally {
    await new Promise<void>((resolve, reject) => server.close((error) => error ? reject(error) : resolve()));
  }
});
