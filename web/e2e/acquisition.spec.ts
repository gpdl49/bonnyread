import { expect, expectAccessible, expectNoSecrets, markDocument, signIn, test } from './support/fixtures';
import { acceptedTitle, expectImportedOnDisk, libraryFiles, monitorSearchAndGrab, region, waitForLibraryImport } from './support/workflow';

test('monitor, search, grab and import update the dashboard live over SSE without a reload', async ({ page, stack, network }) => {
  await signIn(page, stack);
  const unchanged = await markDocument(page);
  const { activity } = await monitorSearchAndGrab(page, stack);
  expect(await libraryFiles(stack)).toEqual([]);

  const framesBefore = await page.evaluate(() => window.__sse.length);
  await stack.nzbfast.complete();
  // While the stream is live the dashboard polls only every 30 seconds, so a
  // prompt change has to come from the SSE-triggered refresh.
  await expect(activity.getByText('Imported', { exact: true })).toBeVisible({ timeout: 25_000 });
  await expect(activity.getByText('library_file_recorded')).toBeVisible();
  const frames = await page.evaluate((from) => window.__sse.slice(from), framesBefore);
  expect(frames.filter((frame) => frame.type === 'resource.changed').length).toBeGreaterThan(0);
  await unchanged();

  const files = region(page, 'Library files');
  const file = files.locator('li.record').filter({ hasText: 'Lantern Harbor (2024)/Lantern Harbor (2024).mp4' });
  await expect(file.locator('.detail')).toContainText('Imported');
  await expectImportedOnDisk(stack);
  expect(stack.nzbfast.adds).toHaveLength(1);
  await expect(page.getByRole('status').filter({ hasText: 'Live updates' })).toBeVisible();
  await expectAccessible(page, 'dashboard after import');
  await expectNoSecrets(page, network, stack.forbidden);
  await expect(region(page, 'Activity').getByText(acceptedTitle)).toHaveCount(1);
});

test('a Bonnyread crash mid-download recovers in the open dashboard after restart', async ({ page, stack }) => {
  await signIn(page, stack);
  const unchanged = await markDocument(page);
  const { activity } = await monitorSearchAndGrab(page, stack);
  const clientId = stack.nzbfast.adds[0]!.id;

  await stack.kill();
  await expect(page.getByRole('status').filter({ hasText: 'Polling' })).toBeVisible();
  // The outage banner replaces per-panel refresh errors (API-103).
  await expect(page.locator('.banner.offline')).toContainText('The server is unreachable.');
  await expect(page.getByText('Some data could not be refreshed.')).toHaveCount(0);
  // The download finishes while Bonnyread is down.
  await stack.nzbfast.complete();

  await stack.start();
  // The same tab reconnects with its existing cookie session; the restarted
  // workflow observes the finished download and imports it exactly once. A job
  // killed mid-run is retried after River's 45-second stuck-job rescue.
  await expect(page.getByRole('status').filter({ hasText: 'Live updates' })).toBeVisible({ timeout: 15_000 });
  await waitForLibraryImport(stack);
  await expect(activity.getByText('Imported', { exact: true })).toBeVisible({ timeout: 5_000 });
  await expect(activity.getByText(clientId)).toBeVisible();
  await expect(page.locator('.banner.offline')).toHaveCount(0);
  await expect(page.getByText('Some data could not be refreshed.')).toBeHidden();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  await unchanged();
  await expectImportedOnDisk(stack);
  expect(stack.nzbfast.adds).toHaveLength(1);
  await expectAccessible(page, 'dashboard after restart recovery');
});
