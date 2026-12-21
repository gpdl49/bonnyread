import type { Page } from '@playwright/test';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';
import type { Stack } from './support/stack';
import { ambiguousIMDbID, eveningAtlas, harborSignal } from './support/tv-catalog-fixtures';
import { region } from './support/workflow';

async function openTVLibrary(page: Page, stack: Stack) {
  await signIn(page, stack);
  await page.getByRole('link', { name: 'Metadata sources', exact: true }).click();
  const credentials = region(page, 'Metadata sources');
  for (const [source, key] of [['TMDB', stack.tmdb.key], ['TheTVDB', stack.tvdb.acceptedKey]] as const) {
    const form = credentials.getByRole('form', { name: `${source} API key` });
    await form.getByLabel('API key').fill(key);
    await form.getByRole('button', { name: `Save ${source} API key` }).click();
    await expect(credentials.getByRole('status')).toHaveText(`${source} override API key saved.`);
  }
  await page.getByRole('link', { name: 'TV', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'TV library' })).toBeVisible();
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
