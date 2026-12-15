import { readdir, readFile } from 'node:fs/promises';
import { join } from 'node:path';
import type { Page } from '@playwright/test';
import { expect, expectAccessible } from './fixtures';
import { fixtureMedia, type Stack } from './stack';

export const acceptedTitle = 'Lantern.Harbor.2024.1080p.WEB-DL.H264-Bonnyread';
export const rejectedTitle = 'Lantern.Harbor.2024.720p.WEB-DL.H264-Bonnyread';

export const region = (page: Page, name: string) => page.getByRole('region', { name, exact: true });

/** Monitor the fixture movie, search, check the evaluations and grab the accepted release. */
export async function monitorSearchAndGrab(page: Page, stack: Stack) {
  const movie = region(page, 'Lantern Harbor');
  await movie.getByRole('button', { name: 'Monitor Lantern Harbor' }).click();
  await expect(page.getByRole('status').filter({ hasText: 'Monitoring Lantern Harbor.' })).toBeVisible();
  await expect(movie.getByText('Monitored', { exact: true })).toBeVisible();

  await movie.getByRole('button', { name: 'Search releases' }).click();
  const releases = region(page, 'Releases');
  await expect(releases.getByText('2 evaluated')).toBeVisible();
  const accepted = releases.locator('li.record').filter({ hasText: acceptedTitle });
  const rejected = releases.locator('li.record').filter({ hasText: rejectedTitle });
  await expect(accepted.getByText('Accepted', { exact: true })).toBeVisible();
  await expect(rejected.getByText('Rejected', { exact: true })).toBeVisible();
  // Each evaluation explains itself with reason codes; only accepted releases can be grabbed.
  await expect(accepted.locator('.reasons code').first()).toBeVisible();
  await expect(rejected.locator('.reasons code').first()).toBeVisible();
  const acceptReasons = await accepted.locator('.reasons code').allTextContents();
  const rejectReasons = await rejected.locator('.reasons code').allTextContents();
  expect(acceptReasons).toContain('profile_quality_allowed');
  expect(rejectReasons).toContain('resolution_not_allowed');
  expect(acceptReasons).not.toContain('resolution_not_allowed');
  await expect(rejected.getByRole('button')).toHaveCount(0);
  await expectAccessible(page, 'dashboard with release evaluations');

  await accepted.getByRole('button', { name: 'Grab release' }).click();
  await expect(accepted.getByRole('button', { name: 'Grab queued' })).toBeDisabled();
  const job = region(page, 'Jobs').locator('details').filter({ hasText: 'Grab' });
  await expect(job.locator('summary strong')).toHaveText('Grab');

  const activity = region(page, 'Activity').locator('li.record').filter({ hasText: acceptedTitle });
  await expect(activity.getByText('Downloading', { exact: true })).toBeVisible();
  await expect.poll(() => stack.nzbfast.adds.length).toBe(1);
  await expect(activity.getByText(stack.nzbfast.adds[0]!.id)).toBeVisible();
  return { activity, acceptReasons, rejectReasons };
}

/** Library media files on disk, relative to the library root. */
export async function libraryFiles(stack: Stack) {
  const entries = await readdir(stack.dirs.library, { recursive: true, withFileTypes: true });
  return entries.filter((entry) => entry.isFile())
    .map((entry) => join(entry.parentPath, entry.name).slice(stack.dirs.library.length + 1))
    .filter((path) => path !== '.bonnyread-root');
}

/**
 * Poll library media on disk with tight intervals so the test ends as soon as
 * the import lands. A job killed mid-run is only retried after River's 45 s
 * stuck-job rescue (which must exceed the 30 s job timeout), so the cap keeps
 * that window plus slack.
 */
export async function waitForLibraryImport(stack: Stack, timeout = 80_000) {
  await expect.poll(async () => (await libraryFiles(stack)).length, {
    timeout,
    intervals: [200, 400, 800, 1500]
  }).toBe(1);
}

export async function expectImportedOnDisk(stack: Stack) {
  const files = await libraryFiles(stack);
  expect(files).toEqual(['Lantern Harbor (2024)/Lantern Harbor (2024).mp4']);
  const placed = await readFile(join(stack.dirs.library, files[0]!));
  expect(placed.equals(await readFile(fixtureMedia))).toBe(true);
}
