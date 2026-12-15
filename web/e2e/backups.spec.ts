import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

test('an Owner can create a backup and start a sanitised export', async ({ page, stack }) => {
  await signIn(page, stack);
  await page.getByRole('link', { name: 'Backups', exact: true }).click();
  const backups = region(page, 'Backups');
  await backups.getByRole('button', { name: 'Create backup' }).click();
  const manual = backups.getByRole('listitem').filter({ hasText: 'Manual backup' });
  await expect(manual).toBeVisible();
  await expect(manual.getByRole('link', { name: 'Download' })).toHaveAttribute('href', /\.tar\.zst$/);
  await backups.getByRole('checkbox', { name: /Sanitised export/ }).check();
  const response = page.waitForResponse((item) => item.url().endsWith('/api/v1/backups/export') && item.status() === 202);
  await backups.getByRole('button', { name: 'Start export' }).click();
  expect((await (await response).json()).state).toBe('queued');
  await expect(backups.getByText('Sanitised export · credentials must be re-entered', { exact: true }).first()).toBeVisible();
  await expect(backups.getByRole('listitem').filter({ hasText: 'export-sanitised-reenter-secrets-' })).toBeVisible();
  await expectAccessible(page, 'backups after a sanitised export');
});
