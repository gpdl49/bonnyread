import { expect, expectAccessible, expectNoSecrets, markDocument, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

declare global {
  interface Window {
    __health: string[];
  }
}

test('the health panel shows a new issue live over SSE without a reload', async ({ page, stack, network }) => {
  // Record health frames separately; the shared recorder lists other event types.
  await page.addInitScript(() => {
    const Native = window.EventSource;
    window.__health = [];
    window.EventSource = class extends Native {
      constructor(url: string | URL, init?: EventSourceInit) {
        super(url, init);
        for (const type of ['health.failed', 'health.restored']) {
          super.addEventListener(type, () => window.__health.push(type));
        }
      }
    };
  });
  await signIn(page, stack);
  const unchanged = await markDocument(page);
  const health = region(page, 'Health');
  await expect(health.getByText(/active issues?$/)).toBeVisible();
  const unreachable = health.locator('li.record[data-code="downloads.client_unreachable"]');
  await expect(unreachable).toHaveCount(0);

  // Stop NZBFast, then publish a job event: the search enqueues a job, which
  // triggers the download-client check after its 5-second debounce.
  await stack.nzbfast.close();
  const movie = region(page, 'Lantern Harbor');
  await movie.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
  await expect(movie.getByText('Monitored', { exact: true })).toBeVisible();
  await movie.getByRole('button', { name: 'Search releases' }).click();

  // The dashboard polls only every 30 seconds while live, so a prompt update
  // has to come from the health event on the stream.
  await expect(unreachable).toBeVisible({ timeout: 25_000 });
  await expect(unreachable.getByText('NZBFast is unreachable')).toBeVisible();
  await expect(unreachable.getByText('Error', { exact: true })).toBeVisible();
  await expect(unreachable.getByText('download_client', { exact: true })).toBeVisible();
  expect(await page.evaluate(() => window.__health)).toContain('health.failed');
  await unchanged();
  await expectAccessible(page, 'dashboard with a health issue');
  await expectNoSecrets(page, network, stack.forbidden);
});
