import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

test('an unreachable server keeps the last views read-only and refuses changes until it answers (API-103)', async ({ page, stack }) => {
  await signIn(page, stack);
  const movie = region(page, 'Lantern Harbor');
  await expect(movie.getByRole('button', { name: 'Monitor Lantern Harbor' })).toBeVisible();

  const mutations: string[] = [];
  page.on('request', (request) => {
    if (request.url().includes('/api/v1/') && !['GET', 'HEAD'].includes(request.method())) {
      mutations.push(`${request.method()} ${request.url()}`);
    }
  });
  await page.route('**/api/v1/**', (route) => route.abort('connectionrefused'));
  await page.getByRole('button', { name: 'Refresh' }).click();

  const banner = page.locator('.banner.offline');
  await expect(banner).toContainText('The server is unreachable.');
  await expect(banner).toContainText('Showing the last loaded views, read-only.');
  await expect(banner).toContainText(/Retrying in \d+ s\./);
  // The last fetched view stays, without a per-panel error list.
  await expect(movie.getByRole('button', { name: 'Monitor Lantern Harbor' })).toBeVisible();
  await expect(page.getByText('Some data could not be refreshed.')).toHaveCount(0);

  // A change is refused in the page and never sent or queued.
  await movie.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
  await expect(page.getByText('The server is unreachable, so changes are off until it is back.')).toBeVisible();
  expect(mutations).toEqual([]);
  await expectAccessible(page, 'dashboard while the server is unreachable');

  await page.unroute('**/api/v1/**');
  await banner.getByRole('button', { name: 'Retry now' }).click();
  await expect(banner).toHaveCount(0);
  await movie.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
  await expect(movie.getByText('Monitored', { exact: true })).toBeVisible();
  expect(mutations).toHaveLength(1);
});
