import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

test('edit a movie quality size and reject an oversized release', async ({ page, stack }) => {
  const title = 'Lantern.Harbor.2024.1080p.WEB-DL.H264-Sizes';
  const server = createServer((request, response) => {
    const action = new URL(request.url ?? '/', 'http://127.0.0.1').searchParams.get('t');
    response.setHeader('Content-Type', 'application/xml');
    if (action === 'caps') {
      response.end('<caps><limits max="100"/><searching><movie-search available="yes" supportedParams="q,year"/></searching><categories><category id="2000" name="Movies"/></categories></caps>');
    } else if (action === 'movie') {
      response.end(`<rss><channel><item><guid>size-1080p</guid><title>${title}</title><enclosure url="/api?t=get&amp;id=size-1080p" length="251658240"/><attr name="category" value="2000"/><attr name="size" value="251658240"/></item></channel></rss>`);
    } else {
      response.writeHead(400).end();
    }
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  try {
    await signIn(page, stack);
    await page.getByRole('link', { name: 'Indexers', exact: true }).click();
    const indexers = region(page, 'Indexers');
    await indexers.getByRole('button', { name: 'Add indexer' }).click();
    await indexers.getByLabel('Name', { exact: true }).fill('Synthetic Size Indexer');
    await indexers.getByLabel('Protocol').selectOption('newznab');
    await indexers.getByLabel('Base URL').fill(`http://127.0.0.1:${(server.address() as AddressInfo).port}`);
    await indexers.getByLabel('API key').fill('synthetic-size-indexer-key');
    await indexers.getByRole('button', { name: 'Save indexer' }).click();
    await expect(indexers.getByRole('listitem').filter({ hasText: 'Synthetic Size Indexer' })).toBeVisible();

    const movie = region(page, 'Lantern Harbor');
    await movie.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
    await expect(movie.getByText('Monitored', { exact: true })).toBeVisible();
    await movie.getByRole('button', { name: 'Search releases' }).click();
    const release = region(page, 'Releases').locator('li.record').filter({ hasText: title });
    await expect(release.getByText('Accepted', { exact: true })).toBeVisible();

    await page.getByRole('link', { name: 'Profiles', exact: true }).click();
    const sizes = region(page, 'Quality sizes');
    await sizes.getByLabel('Movie quality').selectOption('WEBDL-1080p');
    await sizes.getByLabel('Maximum size (MB/min)').fill('1');
    await sizes.getByRole('button', { name: 'Save size definition' }).click();
    await expect(sizes.getByRole('status')).toHaveText('Saved size definition for WEBDL-1080p.');
    await expectAccessible(page, 'quality size settings');

    await page.getByRole('link', { name: 'Movie', exact: true }).click();
    await movie.getByRole('button', { name: 'Search releases' }).click();
    await expect(release.getByText('Rejected', { exact: true })).toBeVisible();
    await expect(release.locator('.reasons code').filter({ hasText: 'SizeOutOfRange' })).toBeVisible();

    const items = await page.request.get('/api/v1/items');
    expect(items.ok()).toBe(true);
    const { items: [{ id }] } = await items.json();
    const response = await page.request.get(`/api/v1/items/${id}/release-decisions`);
    expect(response.ok()).toBe(true);
    const { items: decisions } = await response.json();
    expect(decisions[0]).toMatchObject({ source: 'search', verdict: 'reject', codes: expect.arrayContaining(['SizeOutOfRange']) });
    expect(decisions[1]).toMatchObject({ source: 'search', verdict: 'accept' });
  } finally {
    await new Promise<void>((resolve, reject) => server.close((error) => error ? reject(error) : resolve()));
  }
});
