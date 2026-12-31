import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import type { Locator, Page } from '@playwright/test';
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

async function saveIndexer(page: Page, settings: Locator, method: 'POST' | 'PATCH') {
  const [response] = await Promise.all([
    page.waitForResponse((result) => result.request().method() === method &&
      /\/api\/v1\/indexers(?:\/[^/]+)?$/.test(new URL(result.url()).pathname)),
    settings.getByRole('button', { name: 'Save indexer' }).click()
  ]);
  expect(response.ok()).toBe(true);
  await expect(settings.getByText('Indexer saved.')).toBeVisible();
  return { body: response.request().postDataJSON(), row: await response.json() };
}

test('TV scope preserves the default and an explicitly empty list on unrelated edits', async ({ page, stack }) => {
  await signIn(page, stack);
  const settings = page.getByRole('region', { name: 'Indexers' });
  const edit = settings.getByRole('listitem').filter({ hasText: 'TV scope fixture' }).getByRole('button', { name: 'Edit', exact: true });
  const categories = settings.getByLabel('TV categories', { exact: true });
  const disabled = settings.getByLabel('Disable targeted TV searches');
  await settings.getByRole('button', { name: 'Add indexer' }).click();
  await settings.getByLabel('Name', { exact: true }).fill('TV scope fixture');
  await settings.getByLabel('Base URL').fill('http://127.0.0.1:1');
  await expect(settings.getByText('Torrent settings', { exact: true })).toHaveCount(0);
  await expect(categories).toHaveValue('');
  await expect(categories).toHaveAccessibleDescription('Leave blank to use category 5000 and its subcategories.');
  await expect(disabled).not.toBeChecked();
  const created = await saveIndexer(page, settings, 'POST');
  expect(created.body).not.toHaveProperty('tvCategories');
  expect(created.row.tvCategories).toEqual([5000]);

  await edit.click();
  await expect(categories).toHaveValue('');
  await settings.getByLabel('Priority').fill('26');
  const priority = await saveIndexer(page, settings, 'PATCH');
  expect(priority.body).toEqual({ priority: 26 });
  expect(priority.row.tvCategories).toEqual([5000]);

  await edit.click();
  await disabled.check();
  await expect(categories).toBeDisabled();
  const off = await saveIndexer(page, settings, 'PATCH');
  expect(off.body).toEqual({ tvCategories: [] });
  expect(off.row.tvCategories).toEqual([]);

  await page.reload();
  await edit.click();
  await expect(disabled).toBeChecked();
  await expect(settings.getByText('Torrent settings', { exact: true })).toHaveCount(0);
  await settings.getByLabel('Priority').fill('27');
  const unrelated = await saveIndexer(page, settings, 'PATCH');
  expect(unrelated.body).toEqual({ priority: 27 });
  expect(unrelated.row.tvCategories).toEqual([]);

  await edit.click();
  await disabled.uncheck();
  await categories.fill('5030, 5030');
  await settings.getByRole('button', { name: 'Save indexer' }).click();
  await expect(categories).toBeFocused();
  await expect(categories).toHaveAttribute('aria-invalid', 'true');
  await expect(categories).toHaveAccessibleDescription(/100 distinct positive category numbers/);
  await categories.fill('5030, 5040');
  expect((await saveIndexer(page, settings, 'PATCH')).body).toEqual({ tvCategories: [5030, 5040] });
  await page.reload();
  await edit.click();
  await expect(categories).toHaveValue('5030, 5040');
  await categories.clear();
  expect((await saveIndexer(page, settings, 'PATCH')).body).toEqual({ tvCategories: [5000] });
  await edit.click();
  await expect(categories).toHaveValue('');
  await expect(disabled).not.toBeChecked();
});

test('edit Torznab parameters and torrent policy with the keyboard at 390 px', async ({ page, stack }) => {
  const server = createServer((request, response) => {
    if (new URL(request.url ?? '/', 'http://127.0.0.1').searchParams.get('t') !== 'caps') {
      response.writeHead(404).end();
      return;
    }
    response.end('<caps><limits max="100"/><searching><search available="yes" supportedParams="q"/><movie-search available="yes" supportedParams="q,year"/><tv-search available="yes" supportedParams="q,season,ep"/></searching></caps>');
  });
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
  try {
    const endpoint = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
    await page.setViewportSize({ width: 390, height: 844 });
    await signIn(page, stack);
    const clientPath = '/api/v1/settings/download-client';
    const client = await page.request.put(clientPath, {
      headers: { Origin: stack.origin }, data: { mode: 'rtorrent', url: `${endpoint}/RPC2` }
    });
    expect(client.status(), await client.text()).toBe(200);
    const settings = page.getByRole('region', { name: 'Indexers' });
    const tracker = settings.getByRole('listitem').filter({ hasText: 'Torrent settings fixture' });
    const openSearch = settings.locator('summary').filter({ hasText: /^Search parameters$/ });
    const openTorrent = settings.locator('summary').filter({ hasText: /^Torrent settings$/ });
    const override = (mode: string) => settings.getByLabel(`Override ${mode} search parameters`, { exact: true });
    const mode = (label: string) => settings.getByRole('group', { name: label, exact: true });
    const preferred = settings.getByLabel('Preferred download client');
    const ratio = settings.getByLabel('Minimum seed ratio');
    const minimums = [
      ['Minimum seeders', '0'], ['Minimum seed ratio', '1.75'],
      ['Minimum seed time (seconds)', '7200'], ['Minimum season pack seed time (seconds)', '10800']
    ] as const;

    await settings.getByRole('button', { name: 'Add indexer' }).click();
    await settings.getByLabel('Name', { exact: true }).fill('Torrent settings fixture');
    await settings.getByRole('combobox', { name: 'Protocol', exact: true }).selectOption('torznab');
    await settings.getByLabel('Base URL').fill(endpoint);
    const created = await saveIndexer(page, settings, 'POST');
    expect(created.body).not.toHaveProperty('torrentPolicy');
    const trackerPath = `/api/v1/indexers/${created.row.id}`;
    const edit = tracker.getByRole('button', { name: 'Edit', exact: true });
    async function waitForCaps() {
      await expect.poll(async () => {
        const response = await page.request.get(trackerPath);
        return (await response.json()).capabilities?.modes?.movie;
      }).toEqual(['q', 'year']);
    }
    await tracker.getByRole('button', { name: 'Test connection' }).click();
    await expect(settings.getByText(/^Connection successful/)).toBeVisible();
    await edit.click();
    await expect(ratio).toBeHidden();
    await expect(override('movie')).toBeHidden();
    await openSearch.press('Enter');
    await openTorrent.press('Space');
    await expect(mode('Movie search')).toContainText('Reported parameters: q, year');
    await expect(mode('TV search')).toContainText('Reported parameters: q, season, ep');
    await expect(mode('Generic search')).toContainText('Reported parameters: q');
    await expect(preferred).toHaveValue('');
    for (const [label, value] of minimums) {
      const field = settings.getByLabel(label, { exact: true });
      await expect(field).toHaveValue('');
      await field.fill(value);
    }
    // A field inside a re-collapsed section can still receive native validation and focus.
    await ratio.fill('101');
    await openTorrent.press('Space');
    await settings.getByRole('button', { name: 'Save indexer' }).click();
    await expect(ratio).toBeFocused();
    await ratio.fill('1.75');
    await settings.getByLabel('Prefer magnet links').selectOption({ label: 'Yes' });
    await settings.getByLabel('Reject blocked extensions').selectOption({ label: 'No' });
    await preferred.selectOption({ label: 'Configured torrent client' });

    for (const searchMode of ['movie', 'tv', 'generic']) await override(searchMode).press('Space');
    await mode('Movie search').getByLabel('year', { exact: true }).uncheck();
    await mode('TV search').getByLabel('ep', { exact: true }).uncheck();
    await mode('Generic search').getByLabel('q', { exact: true }).uncheck();
    await expectAccessible(page, 'advanced tracker settings at 390 px');
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);

    const policy = { minSeeders: 0, seedRatio: 1.75, seedSeconds: 7200, packSeedSeconds: 10800, preferMagnet: true, rejectBlockedExtensions: false };
    expect((await saveIndexer(page, settings, 'PATCH')).body).toEqual({
      searchParameters: { movie: ['q'], tv: ['q', 'season'], search: [] },
      torrentPolicy: policy, downloadClientHint: 'movie'
    });
    await waitForCaps();
    await page.reload();
    await edit.click();
    await openSearch.press('Enter');
    await openTorrent.press('Space');
    for (const [label, value] of minimums) await expect(settings.getByLabel(label, { exact: true })).toHaveValue(value);
    await expect(settings.getByLabel('Prefer magnet links').getByRole('option', { name: 'Yes' })).toHaveJSProperty('selected', true);
    await expect(settings.getByLabel('Reject blocked extensions').getByRole('option', { name: 'No' })).toHaveJSProperty('selected', true);
    await expect(preferred).toHaveValue('movie');
    for (const searchMode of ['movie', 'tv', 'generic']) await expect(override(searchMode)).toBeChecked();
    await expect(mode('Movie search').getByLabel('q', { exact: true })).toBeChecked();
    await expect(mode('Movie search').getByLabel('year', { exact: true })).not.toBeChecked();
    await expect(mode('TV search').getByLabel('season', { exact: true })).toBeChecked();
    await expect(mode('TV search').getByLabel('ep', { exact: true })).not.toBeChecked();
    await expect(mode('Generic search').getByLabel('q', { exact: true })).not.toBeChecked();

    await settings.getByRole('button', { name: 'Reset to reported parameters' }).press('Enter');
    await ratio.clear();
    const { seedRatio: _removed, ...remainingPolicy } = policy;
    const reset = await saveIndexer(page, settings, 'PATCH');
    expect(reset.body).toEqual({ searchParameters: {}, torrentPolicy: remainingPolicy });
    expect(reset.row.downloadClientHint).toBe('movie');

    expect((await page.request.delete(clientPath, { headers: { Origin: stack.origin } })).status()).toBe(204);
    await waitForCaps();
    await page.reload();
    await edit.click();
    await openSearch.press('Enter');
    await openTorrent.press('Space');
    for (const searchMode of ['movie', 'tv', 'generic']) await expect(override(searchMode)).not.toBeChecked();
    await expect(mode('Movie search')).toContainText('Reported parameters: q, year');
    await expect(ratio).toHaveValue('');
    await expect(preferred).toHaveValue('');
    await expect(preferred.getByRole('option')).toHaveText(['No preference']);
  } finally {
    await new Promise<void>((resolve, reject) => server.close((error) => error ? reject(error) : resolve()));
  }
});
