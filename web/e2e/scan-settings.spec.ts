import type { Page } from '@playwright/test';
import { expect, expectAccessible, expectNoSecrets, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

/** The library root's record in the Library scans panel and its opened scan settings editor. */
async function openSettings(page: Page, path: string) {
  const scans = region(page, 'Library scans');
  const root = scans.getByRole('list', { name: 'Root folders' }).locator('li.record').filter({ hasText: path });
  await expect(root).toBeVisible();
  const toggle = root.getByRole('button', { name: `Scan settings for ${path}` });
  await expect(toggle).toHaveAttribute('aria-expanded', 'false');
  await toggle.click();
  await expect(toggle).toHaveAttribute('aria-expanded', 'true');
  return {
    scans,
    root,
    watch: root.getByRole('checkbox', { name: 'Watch for changes' }),
    full: root.getByLabel('Full scan every (hours)'),
    light: root.getByLabel('Light pass every (minutes)'),
    save: root.getByRole('button', { name: 'Save scan settings' })
  };
}

test('an operator changes a root\'s watcher and scan schedule from the Library scans panel', async ({ page, stack, network }) => {
  await signIn(page, stack);
  const path = stack.dirs.library;

  // Defaults: watcher on, full scan every 12 hours, light pass every hour.
  let editor = await openSettings(page, path);
  await expect(editor.watch).toBeChecked();
  await expect(editor.full).toHaveValue('12');
  await expect(editor.light).toHaveValue('60');
  await expectAccessible(page, 'library scan settings');

  await editor.watch.uncheck();
  await editor.full.fill('24');
  await editor.light.fill('30');
  await editor.save.click();
  await expect(editor.scans.getByRole('status').filter({ hasText: `Scan settings for ${path} saved.` })).toBeVisible();
  await expect(editor.save).toHaveCount(0);
  await expect(editor.root.locator('.facts')).toContainText(/Watcher\s*Off/);

  // The API reports the stored seconds.
  const listed = await page.request.get('/api/v1/root-folders');
  expect(listed.status(), await listed.text()).toBe(200);
  const folder = (await listed.json() as { roots: { path: string; scan: unknown }[] }).roots.find((row) => row.path === path);
  expect(folder?.scan).toEqual({ watch: false, fullIntervalSeconds: 24 * 3600, lightIntervalSeconds: 30 * 60 });

  // The settings survive a reload.
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Movie operations' })).toBeVisible();
  editor = await openSettings(page, path);
  await expect(editor.root.locator('.facts')).toContainText(/Watcher\s*Off/);
  await expect(editor.watch).not.toBeChecked();
  await expect(editor.full).toHaveValue('24');
  await expect(editor.light).toHaveValue('30');

  // A light pass less frequent than the full scan is refused and explained.
  await editor.light.fill('2000');
  await editor.save.click();
  await expect(editor.scans.getByRole('alert')).toContainText('The light scan interval must not exceed the full scan interval.');
  await expect(editor.save).toBeVisible();
  await expectAccessible(page, 'library scan settings with a validation error');

  const unchanged = await page.request.get('/api/v1/root-folders');
  const after = (await unchanged.json() as { roots: { path: string; scan: unknown }[] }).roots.find((row) => row.path === path);
  expect(after?.scan).toEqual({ watch: false, fullIntervalSeconds: 24 * 3600, lightIntervalSeconds: 30 * 60 });
  await expectNoSecrets(page, network, stack.forbidden);
});
