import { expect, signIn, test } from './support/fixtures';

test('save, reload and remove remote path mappings', async ({ page, stack }) => {
  await signIn(page, stack);
  await page.getByRole('link', { name: 'Path mappings', exact: true }).click();
  const panel = page.getByRole('region', { name: 'Remote path mappings' });
  const mapping = (n: number) => panel.getByRole('group', { name: `Mapping ${n}` });

  await panel.getByRole('button', { name: 'Add mapping' }).click();
  await mapping(1).getByLabel('Remote path').fill('downloads');
  await mapping(1).getByLabel('Local path').fill(stack.dirs.downloads);
  await panel.getByRole('button', { name: 'Save path mappings' }).click();
  // The server rejects a relative remote path.
  await expect(panel.getByRole('alert')).toContainText('absolute paths');

  await mapping(1).getByLabel('Remote path').fill('/downloads/');
  await panel.getByRole('button', { name: 'Add mapping' }).click();
  await mapping(2).getByLabel('Client').selectOption({ label: 'NZBFast' });
  await mapping(2).getByLabel('Remote path').fill('/usenet');
  await mapping(2).getByLabel('Local path').fill('/srv/usenet');
  await panel.getByRole('button', { name: 'Save path mappings' }).click();
  await expect(panel.getByText('Path mappings saved.')).toBeVisible();
  // The server orders mappings by client, NZBFast first, and stores the clean prefix.
  await expect(mapping(1).getByLabel('Client')).toHaveValue('nzbfast');
  await expect(mapping(2).getByLabel('Remote path')).toHaveValue('/downloads');

  await page.reload();
  await expect(mapping(1).getByLabel('Client')).toHaveValue('nzbfast');
  await expect(mapping(1).getByLabel('Remote path')).toHaveValue('/usenet');
  await expect(mapping(2).getByLabel('Client')).toHaveValue('torrent');
  await expect(mapping(2).getByLabel('Local path')).toHaveValue(stack.dirs.downloads);

  await panel.getByRole('button', { name: 'Remove mapping 1' }).click();
  await panel.getByRole('button', { name: 'Save path mappings' }).click();
  await expect(panel.getByText('Path mappings saved.')).toBeVisible();
  await page.reload();
  await expect(mapping(1).getByLabel('Client')).toHaveValue('torrent');
  await expect(mapping(2)).toHaveCount(0);
});
