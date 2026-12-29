import { readdir, rename, stat } from 'node:fs/promises';
import { join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';
import type { Stack } from './support/stack';
import { region } from './support/workflow';

const movieDir = 'Lantern Harbor (2024)';
const video = `${movieDir}/Lantern Harbor (2024) [1080p].mp4`;

/** Size, mtime and inode of every entry left in the adoption root. */
async function snapshot(stack: Stack) {
  const entries = await readdir(stack.dirs.adoption, { recursive: true, withFileTypes: true });
  const files = entries.map((entry) => join(entry.parentPath, entry.name)).sort();
  return Promise.all(files.map(async (file) => {
    const info = await stat(file, { bigint: true });
    return { file: file.slice(stack.dirs.adoption.length + 1), size: info.size, mtime: info.mtimeNs, ino: info.ino };
  }));
}

test('a rescan lists an adopted file that disappeared from its root as missing, without touching the root', async ({ page, stack, network }) => {
  await signIn(page, stack);
  // Adopt the fixture movie in place so the catalog has a file in the read-only root.
  const adoption = region(page, 'Library adoption');
  await adoption.getByRole('button', { name: 'Scan read-only roots' }).click();
  const candidate = adoption.locator('li.record').filter({ hasText: video });
  await candidate.getByRole('button', { name: 'Confirm adoption' }).click();
  await expect(page.getByRole('status').filter({ hasText: 'Adopted Lantern Harbor in place.' })).toBeVisible();

  const scans = region(page, 'Library scans');
  await scans.getByRole('button', { name: 'Reload scan status' }).click();
  const root = scans.getByRole('list', { name: 'Root folders' }).locator('li.record').filter({ hasText: stack.dirs.adoption });
  await expect(root).toBeVisible();
  await expect(scans.getByText('No catalogued file is missing.')).toBeVisible();

  // The file leaves the root (moved out by the operator, not by Bonnyread).
  const outside = join(stack.dirs.tmp, 'moved-away.mp4');
  await rename(join(stack.dirs.adoption, video), outside);
  const before = await snapshot(stack);

  // Let the scan finish before its status is read: the panel stops polling then, and
  // must still show file lists that are at least as new as that status.
  await page.route('**/api/v1/library/scans', async (route) => {
    await delay(1_000);
    await route.continue();
  });
  await root.getByRole('button', { name: `Rescan ${stack.dirs.adoption}` }).click();
  await expect(scans.getByRole('status').filter({ hasText: `Rescan of ${stack.dirs.adoption} queued.` })).toBeVisible();
  const missing = scans.getByRole('list', { name: 'Missing files' }).locator('li.record').filter({ hasText: video });
  await expect(missing).toBeVisible();
  await expect(missing.locator('.detail')).toContainText('Lantern Harbor (2024) · missing since');
  // The root's only movie is gone, so the root looks empty: the file is missing but
  // is never removed from the catalog while that health issue is open.
  await expect(root.getByText('Root looks empty', { exact: true })).toBeVisible();
  // The watcher may have queued its own targeted scan first; either way the file is missing once.
  await expect(root.locator('.facts')).toContainText(/Missing files\s*1(?!\d)/);
  await expectAccessible(page, 'library scans with a missing file');

  // The scan only read the root: sidecars and folders are as the operator left them.
  expect(await snapshot(stack)).toEqual(before);

  // Putting the file back and rescanning returns it to present.
  await rename(outside, join(stack.dirs.adoption, video));
  await root.getByRole('button', { name: `Rescan ${stack.dirs.adoption}` }).click();
  await expect(scans.getByText('No catalogued file is missing.')).toBeVisible();
  await expect(root.locator('.facts')).toContainText(/Missing files\s*0(?!\d)/);
  await expect(root.getByText('Scanned', { exact: true })).toBeVisible();
  await expectNoSecrets(page, network, stack.forbidden);
});
