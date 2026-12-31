import { createHash } from 'node:crypto';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { withDatabase } from './support/pcd';

test('find and add a public tracker at phone width using a keyboard', async ({ page, stack }) => {
  await page.setViewportSize({ width: 390, height: 760 });
  await signIn(page, stack);
  await page.getByRole('link', { name: 'Indexers', exact: true }).click();
  const indexers = page.getByRole('region', { name: 'Indexers' });
  const browse = indexers.getByRole('button', { name: 'Browse public trackers' });
  await browse.focus();
  await page.keyboard.press('Enter');
  const catalogue = indexers.getByRole('region', { name: 'Public tracker catalogue' });
  await expect(catalogue.getByText('The Prowlarr definition feed has not been downloaded yet.')).toBeVisible();
  await expect(catalogue.getByRole('button', { name: 'Refresh definition feed' })).toBeEnabled();

  // Install a synthetic active set in the isolated fixture database.
  withDatabase(stack, (db) => {
    const report = JSON.stringify({ Definitions: 2, Valid: 2 });
    const set = db.prepare(`INSERT INTO definition_sets (feed_id, "commit", tree, fetched_at, status, report)
      VALUES ('prowlarr-indexers', ?, ?, datetime('now'), 'active', ?)`);
    const setID = set.run('d'.repeat(40), 'e'.repeat(40), report).lastInsertRowid;
    const definition = db.prepare(`INSERT INTO definitions (def_id, sha256, body, valid, meta, set_id)
      VALUES (?, ?, ?, 1, ?, ?)`);
    for (const { id, name, path } of [
      { id: 'harbor-public', name: 'Harbor Public', path: 'browse' },
      { id: 'harbor-external', name: 'Harbor External', path: 'https://separate.invalid/search' }
    ]) {
      const body = `id: ${id}
name: ${name}
type: public
language: en-US
links: [https://tracker.invalid/]
caps:
  categorymappings:
    - {id: 1, cat: Movies}
    - {id: 2, cat: TV}
search:
  paths:
    - path: ${path}
  rows: {selector: tr}
  fields:
    title: {selector: td}
`;
      definition.run(id, createHash('sha256').update(body).digest('hex'), body,
        JSON.stringify({ id, name, type: 'public', language: 'en-US' }), setID);
    }
    db.prepare("UPDATE definition_feeds SET active_set_id = ? WHERE id = 'prowlarr-indexers'").run(setID);
  });

  const search = catalogue.getByRole('searchbox', { name: 'Search by tracker name' });
  await search.fill('harbor external');
  await search.press('Enter');
  await expect(catalogue.getByText('Extra search origin: https://separate.invalid')).toBeVisible();
  await catalogue.getByRole('button', { name: 'Configure Harbor External' }).click();
  const confirm = catalogue.getByRole('form', { name: 'Settings for Harbor External' });
  await expect(confirm.getByText('Searches also contact https://separate.invalid.')).toBeVisible();
  await expect(confirm.getByRole('button', { name: 'Add Harbor External' })).toBeFocused();
  await confirm.getByRole('button', { name: 'Cancel settings' }).click();
  await search.fill('harbor public');
  await search.press('Enter');
  const add = catalogue.getByRole('button', { name: 'Add Harbor Public', exact: true });
  await add.focus();
  const created = page.waitForResponse((response) =>
    new URL(response.url()).pathname === '/api/v1/indexers' &&
    response.request().method() === 'POST' && response.status() === 201);
  await page.keyboard.press('Enter');
  expect(await (await created).json()).toMatchObject({ movieCategories: [2000], tvCategories: [5000] });
  await expect(catalogue.getByRole('status').filter({ hasText: 'Harbor Public added.' })).toBeVisible();
  await expect(indexers.getByRole('listitem').filter({ hasText: 'Cardigann (harbor-public)' })).toBeVisible();
  await expect(catalogue.getByRole('form', { name: 'Settings for Harbor Public' })).toHaveCount(0);
  expect(await indexers.evaluate((region) => region.scrollWidth - region.clientWidth)).toBe(0);
  const bounds = await catalogue.boundingBox();
  expect(bounds!.x + bounds!.width).toBeLessThanOrEqual(390);
  const rootPath = page.locator('#library-groups label.check > span.mono').first();
  await expect(rootPath).toBeVisible();
  await expect(rootPath).toHaveCSS('overflow-wrap', 'anywhere');
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  await expectAccessible(page, 'public tracker catalogue at phone width');

  await catalogue.getByRole('button', { name: 'Close catalogue' }).click();
  await indexers.getByRole('button', { name: 'Add indexer' }).click();
  await indexers.getByLabel('Name', { exact: true }).fill('Harbor manual');
  await indexers.getByRole('combobox', { name: 'Protocol' }).selectOption('cardigann');
  await indexers.getByLabel('Base URL', { exact: true }).fill('https://tracker.invalid/');
  await indexers.getByLabel('Definition', { exact: true }).fill('harbor-external');
  await indexers.getByRole('button', { name: 'Save indexer', exact: true }).click();
  await expect(indexers.getByText('Searches also contact https://separate.invalid.')).toBeVisible();
  await expect(indexers.getByRole('button', { name: 'Confirm and save indexer' })).toBeEnabled();
  const manual = page.waitForResponse((response) =>
    new URL(response.url()).pathname === '/api/v1/indexers' &&
    response.request().method() === 'POST' && response.status() === 201);
  await indexers.getByRole('button', { name: 'Confirm and save indexer' }).click();
  expect(await (await manual).json()).toMatchObject({ definitionId: 'harbor-external' });
});
