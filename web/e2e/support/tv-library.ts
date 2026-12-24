import type { Page } from '@playwright/test';
import type { fakeTVIndexer } from './fake-tv-indexer';
import { expect, signIn } from './fixtures';
import type { Stack } from './stack';
import { region } from './workflow';

/** Signs in, saves synthetic metadata keys and opens the TV library. */
export async function openTVLibrary(page: Page, stack: Stack, includeTMDb = true) {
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

/** Registers the synthetic Newznab indexer and returns to the TV library. */
export async function registerTVIndexer(page: Page, indexer: Awaited<ReturnType<typeof fakeTVIndexer>>) {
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
