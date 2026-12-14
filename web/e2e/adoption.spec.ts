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

// testdata/library-adoption ships "Lantern Harbor (2024).en.srt" next to
// "Lantern Harbor (2024) [1080p].mp4", and the README says adoption registers
// subtitles. The scanner (internal/libraryadoption/scan.go, associated())
// only links subtitles whose name starts with the video stem, so the fixture
// subtitle is silently skipped. Fixing it needs a Go or testdata change
// outside this suite's ownership; reported to the root thread.
test.fixme('adoption registers the fixture subtitle as a managed extra', async ({ page, stack }) => {
  await signIn(page, stack);
  const adoption = region(page, 'Library adoption');
  await adoption.getByRole('button', { name: 'Scan read-only roots' }).click();
  const subtitle = adoption.locator('li.record .extras li').filter({ hasText: `${movieDir}/Lantern Harbor (2024).en.srt` });
  await expect(subtitle).toContainText('Subtitle');
  await expect(subtitle).toContainText('Managed');
});
