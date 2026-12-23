import { mkdir, readFile, unlink, writeFile } from 'node:fs/promises';
import { dirname, join } from 'node:path';
import type { Page } from '@playwright/test';
import type { Schema } from '../src/lib/api';
import { tvCategory } from './support/fake-nzbfast';
import { fakeTVIndexer, tvDailyReleaseTitles, tvNZB, tvReleaseTitles } from './support/fake-tv-indexer';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';
import { fixtureMedia, type Stack } from './support/stack';
import { ambiguousIMDbID, eveningAtlas, harborSignal, morningLedger } from './support/tv-catalog-fixtures';
import { libraryFiles, region } from './support/workflow';

async function openTVLibrary(page: Page, stack: Stack, includeTMDb = true) {
  await signIn(page, stack);
  const sources: [string, string][] = [['TheTVDB', stack.tvdb.acceptedKey]];
  if (includeTMDb) sources.unshift(['TMDB', stack.tmdb.key]);
  await page.getByRole('link', { name: 'Metadata sources', exact: true }).click();
  const credentials = region(page, 'Metadata sources');
  for (const [source, key] of sources) {
    const form = credentials.getByRole('form', { name: `${source} API key` });
    await form.getByLabel('API key').fill(key);
    await form.getByRole('button', { name: `Save ${source} API key` }).click();
    await expect(credentials.getByRole('status')).toHaveText(`${source} override API key saved.`);
  }
  await page.getByRole('link', { name: 'TV', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'TV library' })).toBeVisible();
}

async function registerTVIndexer(page: Page, indexer: Awaited<ReturnType<typeof fakeTVIndexer>>) {
  await page.getByRole('link', { name: 'Indexers', exact: true }).click();
  const indexers = region(page, 'Indexers');
  await indexers.getByRole('button', { name: 'Add indexer' }).click();
  await indexers.getByLabel('Name', { exact: true }).fill('Synthetic TV Newznab');
  await indexers.getByLabel('Protocol').selectOption('newznab');
  await indexers.getByLabel('Base URL').fill(indexer.origin);
  await indexers.getByLabel('API key').fill(indexer.key);
  await indexers.getByRole('button', { name: 'Save indexer' }).click();
  await expect(indexers.getByRole('listitem').filter({ hasText: 'Synthetic TV Newznab' })).toBeVisible();
  await page.getByRole('link', { name: 'TV', exact: true }).click();
}

async function searchTV(page: Page, title: string) {
  const add = region(page, 'Add TV series');
  await add.getByLabel('Series title').fill(title);
  await add.getByRole('button', { name: 'Search TMDb' }).click();
  return add.getByRole('list', { name: 'TMDb matches' });
}

test('adding a TMDb title saves its TVDB series in the catalog', async ({ page, stack, network }) => {
  await openTVLibrary(page, stack);
  const catalog = region(page, 'TV series');
  await expect(catalog.getByText('No TV series have been added.')).toBeVisible();

  const matches = await searchTV(page, harborSignal.name);
  await matches.getByRole('button', { name: `Add ${harborSignal.name} (${harborSignal.year})` }).click();
  const entries = catalog.getByRole('list', { name: 'Catalogued TV series' }).getByRole('listitem');
  await expect(entries).toHaveCount(1);
  await expect(entries.first()).toContainText(harborSignal.name);
  await expect(entries.first()).toContainText(`tvdb:${harborSignal.id}`);
  expect(stack.tmdb.fetchedTVIds).toEqual([8101]);
  expect(stack.tvdb.catalogRequests.map((path) => path.split('?')[0])).toEqual([
    `/v4/series/${harborSignal.id}/extended`,
    `/v4/series/${harborSignal.id}/episodes/default`,
    `/v4/series/${harborSignal.id}/episodes/absolute`
  ]);

  await page.reload();
  await expect(entries).toHaveCount(1);
  await expect(entries.first()).toContainText(`tvdb:${harborSignal.id}`);
  await catalog.getByRole('button', { name: `Open ${harborSignal.name}` }).click();
  const detail = region(page, harborSignal.name);
  await expect(detail.getByText('BONNYREAD_TV_LIBRARY_DIR')).toBeVisible();
  await expect(detail.getByRole('button', { name: 'Monitor First Watch' })).toHaveCount(0);
  await expectAccessible(page, 'TV library with a catalogued series');
  await expectNoSecrets(page, network, [...stack.forbidden, stack.tmdb.key, stack.tvdb.acceptedKey]);
});

test.describe('TV episode monitoring', () => {
  test.use({ tvMonitoring: true });

  test('monitor an aired episode and keep it wanted after a TVDB renumber and reload', async ({ page, stack, network }) => {
    await openTVLibrary(page, stack);
    const matches = await searchTV(page, harborSignal.name);
    await matches.getByRole('button', { name: `Add ${harborSignal.name} (${harborSignal.year})` }).click();
    const catalog = region(page, 'TV series');
    const openSeries = catalog.getByRole('button', { name: `Open ${harborSignal.name}` });
    const wanted = region(page, 'Wanted episodes');
    const wantedRows = wanted.getByRole('list', { name: 'Wanted episodes list' }).getByRole('listitem');
    await expect(wanted.getByText('No episodes are wanted.')).toBeVisible();
    await openSeries.click();

    const detail = region(page, harborSignal.name);
    const episode = detail.getByRole('listitem').filter({ hasText: 'First Watch' });
    await expect(detail.getByRole('heading', { name: 'Season 1' })).toBeVisible();
    await expect(episode).toContainText('Episode 1');
    await episode.getByRole('button', { name: 'Monitor First Watch', exact: true }).click();
    await expect(wantedRows).toHaveCount(1);
    await expect(wantedRows.first()).toContainText('First Watch');

    stack.tvdb.harborSignalRefreshed = true;
    await detail.getByRole('button', { name: 'Refresh metadata' }).click();
    await expect(detail.getByText('Series metadata refreshed.')).toBeVisible();
    await expect(detail.getByText('Third Light')).toBeVisible();
    await expect(episode).toContainText('Episode 3');
    await expect(episode.getByRole('button', { name: 'Unmonitor First Watch' })).toBeVisible();

    await page.reload();
    await expect(wantedRows).toHaveCount(1);
    await expect(wantedRows.first()).toContainText('First Watch');
    await expect(wantedRows.first()).toContainText('S1 E3');
    await openSeries.click();
    await expectAccessible(page, 'TV episode details and wanted list');
    await episode.getByRole('button', { name: 'Unmonitor First Watch' }).click();
    await expect(wanted.getByText('No episodes are wanted.')).toBeVisible();
    await expect(episode.getByRole('button', { name: 'Monitor First Watch', exact: true })).toBeVisible();
    await expectNoSecrets(page, network, [...stack.forbidden, stack.tmdb.key, stack.tvdb.acceptedKey]);
  });

  test('grabs a wanted TV episode and retries its blocked import through the real app', async ({ page, stack }) => {
    const indexer = await fakeTVIndexer();
    try {
      await openTVLibrary(page, stack, false);
      const movieState = async () => {
        const responses = await Promise.all(['/api/v1/items', '/api/v1/activity'].map((path) => page.request.get(path)));
        return Promise.all(responses.map(async (response) => {
          expect(response.ok()).toBe(true);
          return response.json();
        }));
      };
      const moviesBefore = await movieState();
      expect(await libraryFiles(stack)).toEqual([]);

      await registerTVIndexer(page, indexer);
      const add = region(page, 'Add TV series');
      await add.getByLabel('TVDB ID').fill(String(harborSignal.id));
      await add.getByRole('button', { name: 'Add by TVDB ID' }).click();
      const open = region(page, 'TV series').getByRole('button', { name: `Open ${harborSignal.name}` });
      await open.click();

      const episode = region(page, harborSignal.name).getByRole('listitem').filter({ hasText: 'First Watch' });
      await episode.getByRole('button', { name: 'Monitor First Watch', exact: true }).click();
      await expect(episode.getByText('No coverage', { exact: true })).toBeVisible();
      const wanted = region(page, 'Wanted episodes');
      await expect(wanted.getByText('First Watch', { exact: true })).toBeVisible();
      await episode.getByRole('button', { name: 'Search releases for S01E01 First Watch' }).click();

      const releases = region(page, 'Releases for Harbor Signal · S01E01 · First Watch');
      const [grabbed] = await Promise.all([
        page.waitForResponse((response) => response.request().method() === 'POST'
          && /^\/api\/v1\/tv\/searches\/[^/]+\/results\/[^/]+\/grab$/.test(new URL(response.url()).pathname)),
        releases.getByRole('button', { name: `Grab release ${tvReleaseTitles.exact}` }).click()
      ]);
      expect(grabbed.status()).toBe(202);
      const job: Schema['Job'] = await grabbed.json();
      const downloads = region(page, 'TV downloads');
      const rows = downloads.getByRole('list', { name: 'Series downloads' }).getByRole('listitem');
      const tracked = rows.filter({ hasText: tvReleaseTitles.exact });
      await expect(tracked.getByText('Downloading', { exact: true })).toBeVisible();
      await expect(tracked.getByText('S01E01 · First Watch', { exact: true })).toBeVisible();
      expect(indexer.searches).toEqual([[String(harborSignal.id), '1', '1', '5000']]);
      expect(stack.nzbfast.adds).toHaveLength(1);
      const submitted = stack.nzbfast.adds[0]!;
      expect(submitted).toMatchObject({ category: tvCategory, marker: job.target.id, nzb: tvNZB });

      const placed = join(stack.dirs.tvLibrary, `tvdb-${harborSignal.id}`, 'Season 1', 'Harbor Signal - S01E01 - First Watch.mp4');
      await mkdir(dirname(placed), { recursive: true });
      await writeFile(placed, 'synthetic conflicting file');
      await stack.nzbfast.complete(submitted.id, `${tvReleaseTitles.exact}.mp4`);
      await expect(tracked.getByText('Import blocked', { exact: true })).toBeVisible({ timeout: 60_000 });
      const retry = tracked.getByRole('button', { name: `Retry import for ${tvReleaseTitles.exact}` });
      await expectAccessible(page, 'blocked TV import');
      const retryPath = `/api/v1/tv/downloads/${job.target.id}/retry-import`;
      const submitRetry = async () => {
        const current: Schema['TVDownloads'] = await (await page.request.get('/api/v1/tv/downloads')).json();
        expect(current.items).toHaveLength(1);
        const { version, clientId } = current.items[0]!;
        expect(clientId).toBe(submitted.id);
        const [response] = await Promise.all([
          page.waitForResponse((reply) => new URL(reply.url()).pathname === retryPath), retry.click()
        ]);
        expect(response.status()).toBe(202);
        expect(response.request().method()).toBe('POST');
        expect(response.request().postDataJSON()).toEqual({ version });
        const key = response.request().headers()['idempotency-key'];
        expect(key).toMatch(/^[a-f0-9]{32}$/);
        expect(await response.json()).toMatchObject({ type: 'tv_import', target: job.target });
        return { key, version };
      };
      const first = await submitRetry();
      await expect(tracked.getByRole('status')).toHaveText('Import blocked again.');
      await expect(tracked.getByText('library_path_conflict')).toBeVisible();
      expect(await readFile(placed, 'utf8')).toBe('synthetic conflicting file');
      await unlink(placed);
      const second = await submitRetry();
      expect(second.version).toBeGreaterThan(first.version);
      expect(second.key).not.toBe(first.key);
      await expect(tracked.getByText('Imported', { exact: true })).toBeVisible({ timeout: 60_000 });
      await expect(tracked.getByRole('status')).toHaveText('Import completed.');
      await expect(retry).toHaveCount(0);
      await expect(rows).toHaveCount(1);
      await open.click();
      await expect(episode.getByText('Complete coverage', { exact: true })).toBeVisible();
      await wanted.getByRole('button', { name: 'Reload wanted episodes' }).click();
      await expect(wanted.getByText('No episodes are wanted.')).toBeVisible();

      expect(await readFile(placed)).toEqual(await readFile(fixtureMedia));
      expect(indexer.searches).toEqual([[String(harborSignal.id), '1', '1', '5000']]);
      expect(indexer.nzbRequests).toEqual(['exact']);
      expect(stack.nzbfast.adds).toHaveLength(1);
      expect(await movieState()).toEqual(moviesBefore);
      expect(await libraryFiles(stack)).toEqual([]);
    } finally {
      await indexer.close();
    }
  });

  test('chooses daily numbering explicitly, keeps it across refresh and searches by local air date', async ({ page, stack, network }) => {
    const indexer = await fakeTVIndexer();
    try {
      await openTVLibrary(page, stack, false);
      await registerTVIndexer(page, indexer);
      const add = region(page, 'Add TV series');
      await add.getByLabel('TVDB ID').fill(String(morningLedger.id));
      await add.getByRole('button', { name: 'Add by TVDB ID' }).click();
      const open = region(page, 'TV series').getByRole('button', { name: `Open ${morningLedger.name}` });
      await open.click();

      // The heuristic suggests daily; the series stays standard until the user chooses.
      const detail = region(page, morningLedger.name);
      const seriesType = region(page, 'Series type');
      await expect(seriesType).toContainText('In use: Standard.');
      await expect(seriesType).toContainText('Suggested: Daily (TheTVDB seasons are numbered by year and one has more than 100 episodes).');
      await expect(seriesType).toContainText('A suggestion is only applied when you choose it.');
      const choose = seriesType.getByRole('form', { name: 'Choose series type' });
      const save = choose.getByRole('button', { name: 'Save series type' });
      await expect(choose.getByLabel('Standard')).toBeChecked();
      await expect(save).toBeDisabled();

      const episode = detail.getByRole('listitem').filter({ hasText: morningLedger.opening.name });
      await episode.getByRole('button', { name: `Monitor ${morningLedger.opening.name}`, exact: true }).click();
      await expect(episode.getByRole('button', { name: `Search releases for S2025E01 ${morningLedger.opening.name}` })).toBeVisible();

      await choose.getByLabel('Daily').check();
      const [chosen] = await Promise.all([
        page.waitForResponse((response) => response.request().method() === 'PUT'
          && /^\/api\/v1\/tv\/series\/\d+\/series-type$/.test(new URL(response.url()).pathname)),
        save.click()
      ]);
      expect(chosen.status()).toBe(200);
      expect(chosen.request().postDataJSON()).toEqual({ seriesType: 'daily' });
      const chosenBody: Schema['TVSeriesDetails'] = await chosen.json();
      expect(chosenBody.seriesType).toEqual({ selected: 'daily', suggested: 'daily', suggestionOrigin: 'daily_heuristic' });
      await expect(detail.getByText('Daily numbering selected. Files already in the library keep their names.')).toBeVisible();
      await expect(seriesType).toContainText('In use: Daily.');
      await expect(seriesType).not.toContainText('A suggestion is only applied');
      await expectAccessible(page, 'TV series type choice');

      // The choice is stored, so it survives a reload and a metadata refresh.
      await page.reload();
      await open.click();
      await expect(seriesType).toContainText('In use: Daily.');
      await expect(choose.getByLabel('Daily')).toBeChecked();
      await detail.getByRole('button', { name: 'Refresh metadata' }).click();
      await expect(detail.getByText('Series metadata refreshed.')).toBeVisible();
      await expect(seriesType).toContainText('In use: Daily.');

      // A daily episode is searched, matched and imported by its local air date.
      const label = `${morningLedger.opening.airDate} ${morningLedger.opening.name}`;
      await episode.getByRole('button', { name: `Search releases for ${label}` }).click();
      const releases = region(page, `Releases for ${morningLedger.name} · ${morningLedger.opening.airDate} · ${morningLedger.opening.name}`);
      const exact = releases.getByRole('listitem').filter({ has: page.getByText(tvDailyReleaseTitles['daily-exact'], { exact: true }) });
      await expect(exact.getByText('Accepted', { exact: true })).toBeVisible();
      for (const title of [tvDailyReleaseTitles['daily-next'], tvDailyReleaseTitles['daily-numbered']]) {
        const rejected = releases.getByRole('listitem').filter({ has: page.getByText(title, { exact: true }) });
        await expect(rejected.getByText('Rejected', { exact: true })).toBeVisible();
      }
      expect(indexer.searches).toEqual([[String(morningLedger.id), '2025', '01/01', '5000']]);
      await releases.getByRole('button', { name: `Grab release ${tvDailyReleaseTitles['daily-exact']}` }).click();
      await expect.poll(() => stack.nzbfast.adds.length).toBe(1);
      const tracked = region(page, 'TV downloads').getByRole('listitem').filter({ hasText: tvDailyReleaseTitles['daily-exact'] });
      await expect(tracked.getByText(`${morningLedger.opening.airDate} · ${morningLedger.opening.name}`, { exact: true })).toBeVisible();
      await stack.nzbfast.complete(stack.nzbfast.adds[0]!.id, `${tvDailyReleaseTitles['daily-exact']}.mp4`);
      await expect(tracked.getByText('Imported', { exact: true })).toBeVisible({ timeout: 60_000 });
      const placed = join(stack.dirs.tvLibrary, `tvdb-${morningLedger.id}`, 'Season 2025',
        `${morningLedger.name} - ${morningLedger.opening.airDate} - ${morningLedger.opening.name}.mp4`);
      expect(await readFile(placed)).toEqual(await readFile(fixtureMedia));

      // Choosing standard again leaves the published daily file name alone.
      await choose.getByLabel('Standard').check();
      await save.click();
      await expect(detail.getByText('Standard numbering selected. Files already in the library keep their names.')).toBeVisible();
      await expect(seriesType).toContainText('In use: Standard.');
      await expect(seriesType).toContainText('Suggested: Daily');
      expect(await readFile(placed)).toEqual(await readFile(fixtureMedia));
      expect(indexer.nzbRequests).toEqual(['daily-exact']);
      await expectNoSecrets(page, network, [...stack.forbidden, stack.tvdb.acceptedKey]);
    } finally {
      await indexer.close();
    }
  });

  test('handles an unavailable grab contract and TV search or download errors', async ({ page, stack, network }) => {
    const indexer = await fakeTVIndexer();
    try {
      await openTVLibrary(page, stack);
      const matches = await searchTV(page, harborSignal.name);
      await matches.getByRole('button', { name: `Add ${harborSignal.name} (${harborSignal.year})` }).click();
      const open = region(page, 'TV series').getByRole('button', { name: `Open ${harborSignal.name}` });
      await open.click();

      const detail = region(page, harborSignal.name);
      const episode = detail.getByRole('listitem').filter({ hasText: 'First Watch' });
      const search = episode.getByRole('button', { name: 'Search releases for S01E01 First Watch' });
      await expect(search).toHaveCount(0);
      await episode.getByRole('button', { name: 'Monitor First Watch', exact: true }).click();
      await expect(search).toBeVisible();

      await registerTVIndexer(page, indexer);
      await open.click();

      const contractPath = '**/api/v1/openapi.json';
      const grabPath = '/api/v1/tv/searches/{searchId}/results/{resultId}/grab';
      await page.route(contractPath, async (route) => {
        const response = await route.fetch();
        const spec = await response.json();
        // Exercise staged behavior even after the live backend advertises grab.
        delete spec.paths[grabPath];
        await route.fulfill({ response, json: spec });
      });
      const create = page.waitForResponse((response) => /\/episodes\/\d+\/searches$/.test(new URL(response.url()).pathname));
      await search.click();
      const created = await create;
      expect(created.status()).toBe(202);
      expect(created.request().headers()['idempotency-key']).toMatch(/^[a-f0-9]{32}$/);
      const ids = new URL(created.url()).pathname.match(/\/series\/(\d+)\/episodes\/(\d+)\/searches$/)!;
      const releases = region(page, 'Releases for Harbor Signal · S01E01 · First Watch');
      const exact = releases.getByRole('listitem').filter({ has: page.getByText(tvReleaseTitles.exact, { exact: true }) });
      await expect(exact.getByText('Accepted', { exact: true })).toBeVisible();
      for (const title of [tvReleaseTitles.other, tvReleaseTitles.pack]) {
        const rejected = releases.getByRole('listitem').filter({ has: page.getByText(title, { exact: true }) });
        await expect(rejected.getByText('Rejected', { exact: true })).toBeVisible();
        await expect(rejected.getByRole('list', { name: 'Evaluation findings' })).toBeVisible();
      }
      expect(indexer.searches).toEqual([[String(harborSignal.id), '1', '1', '5000']]);
      await expect(releases.getByText('TV release grabs are unavailable on this server.')).toBeVisible();
      await expect(releases.getByRole('button', { name: /^Grab / })).toHaveCount(0);

      // Seed a queued download so the browser can exercise a permission failure with a row already visible.
      await page.route(contractPath, (route) => route.fulfill({ json: { paths: {
        [grabPath]: { post: { operationId: 'grabTVRelease', responses: { 202: {} } } }
      } } }));
      const seriesId = ids[1]!;
      const episodeId = ids[2]!;
      await page.route(`**/api/v1/tv/series/${seriesId}`, async (route) => {
        const response = await route.fetch();
        const details: Schema['TVSeriesDetails'] = await response.json();
        const seasons = details.seasons.map((season) => ({
          ...season, episodes: season.episodes.map((item) =>
            item.id === episodeId ? { ...item, coverage: 'partial' } : item)
        }));
        await route.fulfill({ response, json: { ...details, seasons } });
      });
      const download: Schema['TVDownload'] = {
        id: '2c132af0-9627-4ccd-b2f6-3b54ddbb4211', seriesId, episodeId,
        releaseTitle: tvReleaseTitles.exact, phase: 'submitting', detail: '', version: 1
      };
      const job: Schema['Job'] = {
        id: '4', type: 'tv_submit', state: 'queued', createdAt: '2024-07-15T18:00:00Z',
        createdBy: 'fixture', startedAt: null, finishedAt: null,
        target: { type: 'tv_download', id: download.id }, progress: {}
      };
      const grabs: string[] = [];
      await page.route('**/api/v1/tv/searches/*/results/*/grab', (route) => {
        expect(route.request().method()).toBe('POST');
        expect(route.request().headers()['idempotency-key']).toMatch(/^[a-f0-9]{32}$/);
        grabs.push(decodeURIComponent(new URL(route.request().url()).pathname));
        return route.fulfill({ status: 202, headers: { Location: '/api/v1/jobs/4' }, json: job });
      });
      let showDownload = false;
      await page.route('**/api/v1/tv/downloads', (route) => route.fulfill({
        json: { items: showDownload ? [download] : [], nextCursor: null } satisfies Schema['TVDownloads']
      }));
      await open.click();
      await expect(episode.getByText('Partial coverage')).toBeVisible();
      const rerun = page.waitForResponse((response) => /\/episodes\/\d+\/searches$/.test(new URL(response.url()).pathname));
      await search.click();
      const { searchId } = await (await rerun).json() as Schema['SearchAccepted'];
      const grab = exact.getByRole('button', { name: `Grab release ${tvReleaseTitles.exact}` });
      await expect(releases.getByRole('button', { name: /^Grab / })).toHaveCount(1);
      await expectAccessible(page, 'episode search results and grab selection');
      const resultsPath = `/api/v1/tv/searches/${searchId}/results`;
      const evaluated: Schema['SearchResults'] = await (await page.request.get(resultsPath)).json();
      const selected = evaluated.items.find(({ title }) => title === tvReleaseTitles.exact);
      expect(selected?.accepted).toBe(true);
      await grab.click();
      await expect(exact.getByRole('button', { name: `Grab queued for ${tvReleaseTitles.exact}` })).toBeDisabled();
      expect(grabs).toEqual([`${resultsPath}/${selected?.id}/grab`]);

      const activity = region(page, 'TV downloads');
      const tracked = activity.getByRole('listitem').filter({ hasText: tvReleaseTitles.exact });
      await expect(activity.getByRole('status')).toHaveText('Waiting for the queued release to appear in TV downloads…');
      showDownload = true;
      await expect(tracked).toContainText('Submitting');
      await expect(tracked).toContainText('S01E01 · First Watch');

      const privateDiagnostic = 'synthetic-private-provider-diagnostic';
      await page.route('**/api/v1/tv/downloads', (route) => route.fulfill({
        status: 403, contentType: 'application/problem+json', json: { detail: privateDiagnostic }
      }));
      await activity.getByRole('button', { name: 'Reload TV downloads' }).click();
      await expect(activity.getByRole('alert')).toHaveText('This action is unavailable or outside your access.');
      await expect(activity.getByText(privateDiagnostic)).toHaveCount(0);
      await expect(tracked).toHaveCount(0);

      let searchFailed = false;
      await page.route('**/api/v1/tv/searches/*/results', (route) => route.fulfill({
        json: { items: [], nextCursor: null, ...(searchFailed && { state: 'failed' }) }
      }));
      await releases.getByRole('button', { name: 'Search again' }).click();
      await expect(releases.getByText('Waiting for episode search results…')).toBeVisible();
      await expect(releases.getByText('No releases found for this episode.')).toHaveCount(0);
      searchFailed = true;
      await expect(releases.getByRole('alert')).toHaveText('The episode search failed. Start a new search to try again.');
      await expectNoSecrets(page, network, [...stack.forbidden, indexer.key, stack.tmdb.key, stack.tvdb.acceptedKey]);
    } finally {
      await indexer.close();
    }
  });

  test('gates import retry and reports stale, forbidden and restored downloads', async ({ page, stack }) => {
    await openTVLibrary(page, stack, false);
    const add = region(page, 'Add TV series');
    await add.getByLabel('TVDB ID').fill(String(harborSignal.id));
    await add.getByRole('button', { name: 'Add by TVDB ID' }).click();
    const open = region(page, 'TV series').getByRole('button', { name: `Open ${harborSignal.name}` });
    const [response] = await Promise.all([
      page.waitForResponse((reply) => /\/api\/v1\/tv\/series\/\d+$/.test(new URL(reply.url()).pathname)), open.click()
    ]);
    const details: Schema['TVSeriesDetails'] = await response.json();
    const blocked: Schema['TVDownload'] = {
      id: '2c132af0-9627-4ccd-b2f6-3b54ddbb4211', seriesId: details.series.id,
      episodeId: details.seasons[0]!.episodes[0]!.id, releaseTitle: 'Blocked fixture',
      phase: 'import_blocked', detail: 'library_path_conflict', version: 7
    };
    const otherRows: Schema['TVDownload'][] = [
      { ...blocked, id: '2c132af0-9627-4ccd-b2f6-3b54ddbb4212', releaseTitle: 'Active fixture', phase: 'importing' },
      { ...blocked, id: '2c132af0-9627-4ccd-b2f6-3b54ddbb4213', releaseTitle: 'Unplanned fixture', detail: 'payload_mismatch' }
    ];
    let advertiseRetry = false;
    let allowRetry = true;
    await page.route('**/api/v1/openapi.json', async (route) => {
      const live = await route.fetch();
      const spec = await live.json();
      if (!advertiseRetry) delete spec.paths['/api/v1/tv/downloads/{downloadId}/retry-import'];
      await route.fulfill({ response: live, json: spec });
    });
    await page.route('**/api/v1/auth/me', async (route) => {
      if (allowRetry) return route.continue();
      const live = await route.fetch();
      const principal: Schema['Principal'] = await live.json();
      await route.fulfill({ response: live, json: { ...principal, permissions: ['library:read', 'activity:read'] } });
    });
    await page.route('**/api/v1/tv/downloads', (route) => route.fulfill({
      json: { items: [blocked, ...otherRows], nextCursor: null } satisfies Schema['TVDownloads']
    }));
    const activity = region(page, 'TV downloads');
    const row = activity.getByRole('listitem').filter({ hasText: blocked.releaseTitle });
    const retry = row.getByRole('button', { name: /^Retry import/ });
    const reopen = async () => {
      await page.getByRole('link', { name: 'Movie', exact: true }).click();
      await page.getByRole('link', { name: 'TV', exact: true }).click();
      await open.click();
      await expect(row).toBeVisible();
    };
    await Promise.all([page.waitForResponse('**/api/v1/openapi.json'), reopen()]);
    await expect(retry).toHaveCount(0);
    advertiseRetry = true;
    allowRetry = false;
    await reopen();
    await expect(retry).toHaveCount(0);
    allowRetry = true;
    await reopen();
    await expect(retry).toBeEnabled();
    await expect(activity.getByRole('button', { name: /^Retry import/ })).toHaveCount(1);

    const attempts: { version: number; key: string }[] = [];
    const posts: string[] = [];
    page.on('request', (request) => {
      if (request.method() === 'POST') posts.push(new URL(request.url()).pathname);
    });
    const retryPath = `/api/v1/tv/downloads/${blocked.id}/retry-import`;
    const restored = 'This TV download was restored from a sanitized backup and cannot resume.';
    const diagnostic = 'synthetic-private-root-diagnostic';
    let result = { status: 503, code: 'unavailable', detail: diagnostic };
    await page.route(`**${retryPath}`, (route) => {
      const request = route.request();
      const key = request.headers()['idempotency-key'];
      expect(key).toMatch(/^[a-f0-9]{32}$/);
      attempts.push({ version: request.postDataJSON().version, key: key! });
      if (result.status === 412) blocked.version = 8;
      return route.fulfill({ status: result.status, contentType: 'application/problem+json', json: result });
    });
    await retry.click();
    await expect(row.getByRole('alert')).toHaveText('Could not confirm the import retry. Try again.');
    result = { status: 412, code: 'precondition_failed', detail: diagnostic };
    await retry.click();
    await expect(row.getByRole('alert')).toHaveText('The download changed before the retry. Check its latest status.');
    await expect(retry).toBeEnabled();
    expect(attempts[1]).toEqual(attempts[0]);
    result = { status: 403, code: 'forbidden', detail: diagnostic };
    await retry.click();
    await expect(row.getByRole('alert')).toHaveText('This action is unavailable or outside your access.');
    await expect(retry).toHaveCount(0);
    expect(attempts[2]!.version).toBe(8);
    expect(attempts[2]!.key).not.toBe(attempts[1]!.key);
    await expect(activity.getByText(diagnostic)).toHaveCount(0);
    await reopen();
    result = { status: 409, code: 'conflict', detail: restored };
    await retry.click();
    await expect(row.getByRole('alert')).toHaveText(restored);
    await expect(retry).toHaveCount(0);
    await expect(row.getByRole('status')).toHaveCount(0);
    expect(posts).toEqual(Array(4).fill(retryPath));
  });

});

test('an ambiguous IMDb match needs a TVDB choice and can be re-added safely', async ({ page, stack }) => {
  await openTVLibrary(page, stack);
  const add = region(page, 'Add TV series');
  const catalog = region(page, 'TV series');
  const matches = await searchTV(page, eveningAtlas.name);
  await matches.getByRole('button', { name: `Add ${eveningAtlas.name} (${eveningAtlas.year})` }).click();

  const choices = add.getByRole('list', { name: 'TVDB matches' });
  await expect(choices.getByRole('button', { name: `Add ${harborSignal.name}` })).toBeVisible();
  await expect(catalog.getByText('No TV series have been added.')).toBeVisible();
  expect(stack.tvdb.catalogRequests).toEqual([`/v4/search/remoteid/${ambiguousIMDbID}`]);

  await choices.getByRole('button', { name: `Add ${eveningAtlas.name}` }).click();
  const entries = catalog.getByRole('list', { name: 'Catalogued TV series' }).getByRole('listitem');
  await expect(entries).toHaveCount(1);
  await expect(entries.first()).toContainText(`tvdb:${eveningAtlas.id}`);

  const replay = page.waitForResponse((response) => response.request().method() === 'POST'
    && new URL(response.url()).pathname === '/api/v1/tv/series');
  await add.getByLabel('TVDB ID').fill(String(eveningAtlas.id));
  await add.getByRole('button', { name: 'Add by TVDB ID' }).click();
  expect((await replay).status()).toBe(200);
  await expect(add.getByRole('status')).toHaveText(`${eveningAtlas.name} is already in the TV library.`);
  await expect(entries).toHaveCount(1);
});
