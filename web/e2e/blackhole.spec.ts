import { mkdir, realpath } from 'node:fs/promises';
import { join } from 'node:path';
import { expect, signIn, test } from './support/fixtures';

test('configure a torrent blackhole with its max-age and magnet settings', async ({ page, stack }) => {
  // The folders must be canonical, and the completed folder inside the downloads folder.
  await mkdir(join(stack.dirs.root, 'blackhole-watch'), { recursive: true });
  await mkdir(join(stack.dirs.downloads, 'blackhole-completed'), { recursive: true });
  const watch = await realpath(join(stack.dirs.root, 'blackhole-watch'));
  const completed = await realpath(join(stack.dirs.downloads, 'blackhole-completed'));

  await signIn(page, stack);
  await page.getByRole('link', { name: 'Download client', exact: true }).click();
  const client = page.getByRole('region', { name: 'Download client' });
  await client.getByLabel('Connection').selectOption({ label: 'Torrent blackhole' });
  // A blackhole has no URL, credentials or seeding settings.
  await expect(client.getByLabel('Base URL')).toHaveCount(0);
  await expect(client.getByRole('group', { name: 'Seeding and failures' })).toBeHidden();
  await expect(client.getByText('Only the node that saves the blackhole runs it.')).toBeVisible();
  await expect(client.getByLabel('Maximum age (hours, 0 for none)')).toHaveValue('168');
  await expect(client.getByLabel('At the maximum age')).toHaveValue('notify');
  await expect(client.getByLabel(/Save magnet links/)).not.toBeChecked();

  // The server rejects a completed folder outside the downloads folder.
  await client.getByLabel('Watch folder').fill(watch);
  await client.getByLabel('Completed folder').fill(watch);
  await client.getByRole('button', { name: 'Save download client' }).click();
  await expect(client.getByRole('alert')).toContainText('inside the download folder');

  await client.getByLabel('Completed folder').fill(completed);
  await client.getByLabel('Settle time (seconds)').fill('30');
  await client.getByLabel('Maximum age (hours, 0 for none)').fill('48');
  await client.getByLabel('At the maximum age').selectOption({ label: 'Fail the download and search again' });
  await client.getByLabel(/Save magnet links/).check();
  await client.getByRole('button', { name: 'Save download client' }).click();
  await expect(client.getByText('Download client saved.')).toBeVisible();
  await client.getByRole('button', { name: 'Test connection' }).click();
  await expect(client.getByText('Connected. Client version: blackhole.')).toBeVisible();

  await page.reload();
  await expect(client.getByLabel('Connection')).toHaveValue('blackhole');
  await expect(client.getByLabel('Watch folder')).toHaveValue(watch);
  await expect(client.getByLabel('Completed folder')).toHaveValue(completed);
  await expect(client.getByLabel('Settle time (seconds)')).toHaveValue('30');
  await expect(client.getByLabel('Maximum age (hours, 0 for none)')).toHaveValue('48');
  await expect(client.getByLabel('At the maximum age')).toHaveValue('fail');
  await expect(client.getByLabel(/Save magnet links/)).toBeChecked();
});
