import type { Locator } from '@playwright/test';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';

// Synthetic values; the e2e build carries no project keys.
const apiKey = 'synthetic-browser-tvdb-override-key';
const pin = 'synthetic-browser-tvdb-pin';

const field = (source: Locator, term: string) =>
  source.locator('dt', { hasText: term }).locator('xpath=following-sibling::dd[1]');

test('an Owner overrides the TVDB key and sets a PIN without either value coming back', async ({ page, stack, network }) => {
  await signIn(page, stack);
  await page.getByRole('link', { name: 'Metadata sources', exact: true }).click();
  const panel = page.getByRole('region', { name: 'Metadata sources' });
  const tvdb = panel.getByRole('article', { name: 'TheTVDB' });

  await expect(field(tvdb, 'Key in use')).toHaveText('None. The source is disabled until you add an API key.');
  await expect(field(tvdb, 'Project key')).toHaveText('Not included in this build');
  await expect(tvdb.getByText('Metadata provided by TheTVDB.')).toBeVisible();
  await expect(tvdb.getByRole('link', { name: 'thetvdb.com' })).toHaveAttribute('href', 'https://thetvdb.com');
  await expect(panel.getByRole('article', { name: 'TMDB' }).getByLabel('Subscriber PIN')).toHaveCount(0);

  const keyForm = tvdb.getByRole('form', { name: 'TheTVDB API key' });
  await keyForm.getByLabel('API key').fill(apiKey);
  const saveKey = page.waitForResponse((reply) => reply.request().method() === 'PUT'
    && new URL(reply.url()).pathname === '/api/v1/metadata/credentials/tvdb/api-key');
  await keyForm.getByRole('button', { name: 'Save TheTVDB API key' }).click();
  expect((await saveKey).status()).toBe(200);
  await expect(panel.getByRole('status')).toHaveText('TheTVDB override API key saved.');
  await expect(field(tvdb, 'Key in use')).toHaveText('Your API key');
  await expect(keyForm.getByLabel('API key')).toHaveValue('');

  const pinForm = tvdb.getByRole('form', { name: 'TheTVDB subscriber PIN' });
  await pinForm.getByLabel('Subscriber PIN').fill(pin);
  await pinForm.getByRole('button', { name: 'Save TheTVDB PIN' }).click();
  await expect(panel.getByRole('status')).toHaveText('TheTVDB subscriber PIN saved.');
  await expect(field(tvdb, 'Subscriber PIN')).toHaveText('Set');

  await page.reload();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  const reloaded = page.getByRole('region', { name: 'Metadata sources' }).getByRole('article', { name: 'TheTVDB' });
  await expect(field(reloaded, 'Key in use')).toHaveText('Your API key');
  await expect(field(reloaded, 'Your API key')).toHaveText('Set');
  await expect(field(reloaded, 'Subscriber PIN')).toHaveText('Set');
  await expectNoSecrets(page, network, [...stack.forbidden, apiKey, pin]);
  await expectAccessible(page, 'metadata sources');

  await reloaded.getByRole('button', { name: 'Remove TheTVDB API key' }).click();
  await expect(field(reloaded, 'Key in use')).toHaveText('None. The source is disabled until you add an API key.');
  await reloaded.getByRole('button', { name: 'Remove TheTVDB PIN' }).click();
  await expect(field(reloaded, 'Subscriber PIN')).toHaveText('Not set');
  await expectNoSecrets(page, network, [...stack.forbidden, apiKey, pin]);
});
