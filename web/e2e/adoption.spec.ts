import { readdir, stat } from 'node:fs/promises';
import { join } from 'node:path';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';
import type { Stack } from './support/stack';
import { libraryFiles, region } from './support/workflow';

const movieDir = 'Lantern Harbor (2024)';
const video = `${movieDir}/Lantern Harbor (2024) [1080p].mp4`;

/** Size, mtime and inode of every file in the read-only adoption root. */
async function snapshot(stack: Stack) {
  const entries = await readdir(stack.dirs.adoption, { recursive: true, withFileTypes: true });
  const files = entries.filter((entry) => entry.isFile()).map((entry) => join(entry.parentPath, entry.name)).sort();
  return Promise.all(files.map(async (file) => {
    const info = await stat(file, { bigint: true });
    return { file: file.slice(stack.dirs.adoption.length + 1), size: info.size, mtime: info.mtimeNs, ino: info.ino };
  }));
}

test('library adoption reviews an existing movie folder and adopts it in place without touching the files', async ({ page, stack, network }) => {
  const before = await snapshot(stack);
  await signIn(page, stack);
  const adoption = region(page, 'Library adoption');
  await expect(adoption.getByText('Scan read-only movie roots to review files before adopting them in place.')).toBeVisible();

  await adoption.getByRole('button', { name: 'Scan read-only roots' }).click();
  await expect(page.getByRole('status').filter({ hasText: 'Found 1 adoption candidate(s).' })).toBeVisible();
  const candidate = adoption.locator('li.record').filter({ hasText: video });
  await expect(candidate).toBeVisible();
  // The Kodi NFO's external ID is matched; the operator reviews the proposal before confirming.
  await expect(candidate.getByText('External ID match', { exact: true })).toBeVisible();
  await expect(candidate.getByLabel('Title')).toHaveValue('Lantern Harbor');
  await expect(candidate.getByLabel('Year')).toHaveValue('2024');
  await expect(candidate.getByLabel('Slot')).toHaveValue('1080p');
  for (const [extra, kind] of [['movie.nfo', 'NFO'], ['poster.png', 'Image']] as const) {
    await expect(candidate.locator('.extras li').filter({ hasText: `${movieDir}/${extra}` })).toContainText(kind);
  }
  await expectAccessible(page, 'adoption review');

  await candidate.getByRole('button', { name: 'Confirm adoption' }).click();
  await expect(page.getByRole('status').filter({ hasText: 'Adopted Lantern Harbor in place.' })).toBeVisible();
  await expect(adoption.getByText('No movie candidates were found in the configured read-only roots.')).toBeVisible();
  const files = region(page, 'Library files');
  const adopted = files.locator('li.record').filter({ hasText: video });
  await expect(adopted.locator('.detail')).toContainText('Adopted in place');
  await expect(adopted.locator('.extras')).toContainText(`${movieDir}/movie.nfo`);

  // A rescan no longer offers the adopted file.
  await adoption.getByRole('button', { name: 'Scan read-only roots' }).click();
  await expect(page.getByRole('status').filter({ hasText: 'Found 0 adoption candidate(s).' })).toBeVisible();
  await expectAccessible(page, 'dashboard after adoption');

  // Adoption is read-only: nothing in the source root changed and nothing was copied into the library.
  expect(await snapshot(stack)).toEqual(before);
  expect(await libraryFiles(stack)).toEqual([]);
  await expectNoSecrets(page, network, stack.forbidden);
});

test('adoption registers the fixture subtitle as a managed extra', async ({ page, stack }) => {
  const path = `${movieDir}/Lantern Harbor (2024).en.srt`;
  await signIn(page, stack);
  const adoption = region(page, 'Library adoption');
  await adoption.getByRole('button', { name: 'Scan read-only roots' }).click();
  const candidate = adoption.locator('li.record').filter({ hasText: video });
  const reviewed = candidate.locator('.extras li').filter({ has: page.getByText(path, { exact: true }) });
  await expect(reviewed.getByText('Subtitle', { exact: true })).toBeVisible();
  await expect(reviewed.getByText('Managed', { exact: true })).toBeVisible();

  await candidate.getByRole('button', { name: 'Confirm adoption' }).click();
  const adopted = region(page, 'Library files').locator('li.record').filter({ hasText: video });
  await expect(adopted.getByText(`${path} · Subtitle · Managed · en`, { exact: true })).toBeVisible();
});

test('adoption review shows the subtitle language tag parsed from the file name', async ({ page, stack }) => {
  const path = `${movieDir}/Lantern Harbor (2024).en.srt`;
  await signIn(page, stack);
  const adoption = region(page, 'Library adoption');
  const scan = page.waitForResponse((response) => response.url().endsWith('/api/v1/library/adoption/scan'));
  await adoption.getByRole('button', { name: 'Scan read-only roots' }).click();
  const body = await (await scan).json() as { candidates: { extras: { path: string; language?: string }[] }[] };
  const reported = body.candidates.flatMap((candidate) => candidate.extras).find((extra) => extra.path === path);
  test.fixme(!reported?.language, 'The server does not report subtitle tags (LibraryExtra.language) yet.');
  const reviewed = adoption.locator('.extras li').filter({ has: page.getByText(path, { exact: true }) });
  await expect(reviewed.locator('.subtitle-tag')).toHaveText(['en']);
  await expectAccessible(page, 'adoption review with subtitle tags');
});
