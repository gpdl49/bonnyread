import type { Locator } from '@playwright/test';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

// Synthetic value; the fake TheTVDB accepts only stack.tvdb.acceptedKey.
const rejectedKey = 'synthetic-browser-tvdb-rejected-key';

const field = (source: Locator, term: string) =>
  source.locator('dt', { hasText: term }).locator('xpath=following-sibling::dd[1]');

test('an Owner tests the TheTVDB key against a fake TheTVDB and sees each outcome', async ({ page, stack, network }) => {
  await signIn(page, stack);
  const health = region(page, 'Health');
  const degraded = health.locator('li.record[data-code="metadata.source_degraded"]');
  await page.getByRole('link', { name: 'Metadata sources', exact: true }).click();
  const panel = page.getByRole('region', { name: 'Metadata sources' });
  const tvdb = panel.getByRole('article', { name: 'TheTVDB' });
  const testButton = tvdb.getByRole('button', { name: 'Test TheTVDB key' });
  const status = panel.getByRole('status');
  const saveKey = async (key: string) => {
    const form = tvdb.getByRole('form', { name: 'TheTVDB API key' });
    await form.getByLabel('API key').fill(key);
    await form.getByRole('button', { name: 'Save TheTVDB API key' }).click();
    await expect(status).toHaveText('TheTVDB override API key saved.');
  };
  const runTest = async () => {
    const reply = page.waitForResponse((response) => response.request().method() === 'POST'
      && new URL(response.url()).pathname === '/api/v1/metadata/credentials/tvdb/test');
    await testButton.click();
    expect((await reply).status()).toBe(200);
  };

  // No key (the e2e build has no project key): nothing is sent.
  await expect(field(tvdb, 'Last test')).toHaveText('Not tested');
  await runTest();
  await expect(status).toHaveText(/^TheTVDB has no key to test\. Checked .+\.$/);
  expect(stack.tvdb.logins).toHaveLength(0);

  // Rejected: the verdict is stored and the source is degraded in Health.
  await saveKey(rejectedKey);
  await runTest();
  await expect(status).toHaveText(/^TheTVDB rejected the key\. Checked .+\.$/);
  await expect(field(tvdb, 'Last test')).toHaveText(/^Rejected, .+/);
  await expect(degraded).toBeVisible({ timeout: 15_000 });
  await expect(degraded.getByText('A metadata source rejected its credentials')).toBeVisible();

  // Accepted: the verdict replaces the rejection and the issue resolves.
  await saveKey(stack.tvdb.acceptedKey);
  await expect(field(tvdb, 'Last test')).toHaveText('Not tested');
  await runTest();
  await expect(status).toHaveText(/^TheTVDB accepted the key\. Checked .+\.$/);
  await expect(field(tvdb, 'Last test')).toHaveText(/^Accepted, .+/);
  await expect(degraded).toHaveCount(0, { timeout: 15_000 });
  expect(stack.tvdb.logins).toEqual([{ accepted: false, pin: false }, { accepted: true, pin: false }]);
  expect(stack.tvdb.issued).toHaveLength(1);

  // An outage is inconclusive: the stored verdict stays.
  stack.tvdb.down = true;
  await runTest();
  await expect(status).toHaveText(/^Could not reach TheTVDB, so the key was not checked\. Checked .+\.$/);
  await expect(field(tvdb, 'Last test')).toHaveText(/^Accepted, .+/);

  // TMDB without a key: nothing to test, and TMDB is not contacted.
  await panel.getByRole('article', { name: 'TMDB' }).getByRole('button', { name: 'Test TMDB key' }).click();
  await expect(status).toHaveText(/^TMDB has no key to test\. Checked .+\.$/);

  await page.reload();
  const reloaded = page.getByRole('region', { name: 'Metadata sources' }).getByRole('article', { name: 'TheTVDB' });
  await expect(field(reloaded, 'Last test')).toHaveText(/^Accepted, .+/);
  await expectNoSecrets(page, network, [...stack.forbidden, rejectedKey, stack.tvdb.acceptedKey]);
  await expectAccessible(page, 'metadata source tests');
});
