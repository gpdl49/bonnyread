import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';

test('add, test, search, edit and delete a managed Newznab indexer', async ({ page, stack, network }) => {
  const key = 'synthetic-browser-indexer-secret';
  const queries: string[] = [];
  const server = createServer((request, response) => {
    const url = new URL(request.url ?? '/', 'http://127.0.0.1');
    if (url.searchParams.get('apikey') !== key) {
      response.writeHead(401).end();
      return;
    }
    const action = url.searchParams.get('t') ?? '';
    queries.push(action);
    response.setHeader('Content-Type', 'application/xml');
    if (action === 'caps') {
      response.end('<caps><limits max="100"/><searching><movie-search available="yes" supportedParams="q,year"/></searching><categories><category id="2000" name="Movies"/></categories></caps>');
    } else if (action === 'movie') {
      response.end('<rss><channel><item><guid>managed-movie</guid><title>Lantern.Harbor.2024.1080p.WEB-DL.H264-Managed</title><enclosure url="/api?t=get&amp;id=managed-movie" length="100"/><attr name="category" value="2000"/></item></channel></rss>');
    } else {
      response.writeHead(400).end();
    }
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  try {
    await signIn(page, stack);
    await page.getByRole('link', { name: 'Indexers', exact: true }).click();
    const settings = page.getByRole('region', { name: 'Indexers' });
    await settings.getByRole('button', { name: 'Add indexer' }).click();
    await settings.getByLabel('Name', { exact: true }).fill('Synthetic Newznab');
    await settings.getByLabel('Base URL').fill(`http://127.0.0.1:${(server.address() as AddressInfo).port}`);
    await settings.getByLabel('API key').fill(key);
    await settings.getByRole('button', { name: 'Save indexer' }).click();
    await expect(settings.getByText('Synthetic Newznab')).toBeVisible();
    await settings.getByRole('button', { name: 'Test connection' }).click();
    await expect(settings.getByText('Connection successful. Search modes: movie.')).toBeVisible();
    expect(queries).toEqual(['caps']);

    await page.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
    await page.getByRole('button', { name: 'Search releases' }).click();
    const releases = page.getByRole('region', { name: 'Releases' });
    await expect(releases.getByText('Lantern.Harbor.2024.1080p.WEB-DL.H264-Managed')).toBeVisible();
    await expect(releases.getByRole('button', { name: /Grab/ })).toBeVisible();
    expect(queries).toEqual(['caps', 'movie']);
    const frames = await page.evaluate(() => window.__sse.filter((event) => event.type === 'search.indexer_completed').map((event) => JSON.parse(event.data)));
    expect(frames).toContainEqual(expect.objectContaining({ indexerId: expect.stringMatching(/^[\da-f-]{36}$/), outcome: 'ok', count: 1 }));

    await settings.getByRole('button', { name: 'Edit', exact: true }).click();
    await expect(settings.getByLabel('API key')).toHaveValue('');
    await settings.getByLabel('Name', { exact: true }).fill('Renamed Newznab');
    await settings.getByRole('button', { name: 'Save indexer' }).click();
    await expect(settings.getByText('Renamed Newznab')).toBeVisible();
    await expect.poll(() => queries.filter((action) => action === 'caps').length).toBe(2);
    await settings.getByRole('button', { name: 'Delete', exact: true }).click();
    await settings.getByRole('button', { name: 'Delete indexer', exact: true }).click();
    await expect(settings.getByText('No managed indexers.')).toBeVisible();
    await expectAccessible(page, 'indexer settings');
    await expectNoSecrets(page, network, [...stack.forbidden, key]);
  } finally {
    await new Promise<void>((resolve, reject) => server.close((error) => error ? reject(error) : resolve()));
  }
});
