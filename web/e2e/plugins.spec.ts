import { randomBytes } from 'node:crypto';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { region } from './support/workflow';

test('an Owner can add and delete a plug-in trust key', async ({ page, stack }) => {
  // A minisign public key: the algorithm, an 8-byte key ID and a 32-byte Ed25519 key.
  const publicKey = Buffer.concat([Buffer.from('Ed'), randomBytes(8), randomBytes(32)]).toString('base64');
  await signIn(page, stack);
  await page.getByRole('link', { name: 'Plug-ins', exact: true }).click();
  const plugins = region(page, 'Plug-ins');
  await expect(plugins.getByText('BONNYREAD_PLUGINS_ALLOW=signed: third-party plug-ins need a signature from a trust key.')).toBeVisible();
  await expect(plugins.getByText('No plug-ins installed.')).toBeVisible();
  await expect(plugins.getByRole('checkbox', { name: 'Allow unsigned' })).toBeDisabled();
  await expect(plugins.getByRole('button', { name: 'Install' })).toBeDisabled();

  const form = plugins.getByRole('form', { name: 'Add trust key' });
  await form.getByLabel('Key name').fill('Synthetic publisher');
  await form.getByLabel('Public key').fill(publicKey);
  await form.getByRole('button', { name: 'Add trust key' }).click();
  const key = plugins.getByRole('listitem').filter({ hasText: 'Synthetic publisher' });
  await expect(key).toContainText('Key ID');
  await expectAccessible(page, 'plug-ins with a trust key');

  await key.getByRole('button', { name: 'Delete Synthetic publisher' }).click();
  await key.getByRole('button', { name: 'Confirm deletion of Synthetic publisher' }).click();
  await expect(plugins.getByText('No trust keys added.')).toBeVisible();
});
