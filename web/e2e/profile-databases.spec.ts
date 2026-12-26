import type { Page } from '@playwright/test';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { patchRow, seedProfileDatabases, withDatabase } from './support/pcd';
import { region } from './support/workflow';

function recordResolutions(page: Page) {
  const seen: { path: string; ifMatch: string | undefined; body: unknown }[] = [];
  page.on('request', (request) => {
    const url = new URL(request.url());
    if (request.method() === 'POST' && url.pathname.endsWith('/conflicts/resolve')) {
      seen.push({ path: url.pathname, ifMatch: request.headers()['if-match'], body: request.postDataJSON() });
    }
  });
  return seen;
}

test('review PCD databases, entities and conflicts with guarded keep and take and stale revisions', async ({ page, stack }) => {
  await signIn(page, stack);
  const ids = seedProfileDatabases(stack);
  const resolutions = recordResolutions(page);

  await page.getByRole('link', { name: 'Profiles', exact: true }).click();
  const panel = region(page, 'Profile databases');
  await expect(panel.getByText('2 linked')).toBeVisible();
  const databases = panel.getByRole('navigation', { name: 'Linked profile databases' });
  const harbor = databases.locator('li.record').filter({ hasText: 'Synthetic Harbor' });
  await expect(harbor).toContainText('Ask: conflicts wait for review');
  await expect(harbor).toContainText('2 pending');
  await expect(databases.locator('li.record').filter({ hasText: 'Synthetic Bundle' })).toContainText('None');
  // The database with pending conflicts opens first.
  await expect(harbor.getByRole('button', { name: /Synthetic Harbor/ })).toHaveAttribute('aria-current', 'true');

  // The conflict shows the three values (PRF-044) and the entity revision it was listed with.
  const conflicts = panel.getByRole('region', { name: 'Pending conflicts in Synthetic Harbor' });
  const group = conflicts.getByRole('listitem', { name: 'Conflicts for Synthetic Delay' });
  await expect(group).toContainText('revision 3');
  const torrent = group.locator('.pcd-conflicts > li').filter({ hasText: 'torrent_delay' });
  await expect(torrent).toContainText('guard mismatch');
  await expect(torrent.locator('dd').nth(0)).toHaveText('60');
  await expect(torrent.locator('dd').nth(1)).toHaveText('30');
  await expect(torrent.locator('dd').nth(2)).toHaveText('120');
  await expectAccessible(page, 'profile databases');

  // Keep and take are guarded: nothing is sent until the user confirms.
  await torrent.getByRole('button', { name: 'Keep mine for Synthetic Delay torrent_delay' }).click();
  const confirmKeep = torrent.getByRole('group', { name: 'Confirm keep mine for Synthetic Delay torrent_delay' });
  await expect(confirmKeep).toContainText('Your value stays in effect for “torrent_delay”');
  await expect(confirmKeep).toContainText('Reviewed at revision 3.');
  await expectAccessible(page, 'conflict confirmation');
  await confirmKeep.getByRole('button', { name: 'Cancel' }).click();
  await expect(confirmKeep).toHaveCount(0);
  expect(resolutions).toEqual([]);

  // The entity changes behind the browser: the reviewed revision is stale.
  withDatabase(stack, (db) => db.prepare('UPDATE pcd_entities SET revision = 4 WHERE id = ?').run(ids.delay));
  await torrent.getByRole('button', { name: 'Keep mine for Synthetic Delay torrent_delay' }).click();
  await torrent.getByRole('button', { name: 'Confirm keep mine for Synthetic Delay torrent_delay' }).click();
  await expect(panel.locator('[data-stale]')).toHaveText(/changed after you reviewed it/);
  expect(resolutions).toEqual([{ path: `/api/v1/profile-entities/${ids.delay}/conflicts/resolve`, ifMatch: '"3"',
    body: { resolutions: [{ path: 'torrent_delay', resolution: 'keep' }] } }]);
  expect(patchRow(stack, ids.delay, 'torrent_delay')).toEqual({ state: 'pending', base: '60', value: '120', pending_upstream: '30' });
  // The latest state is reloaded: the list and the opened entity carry revision 4.
  await expect(group).toContainText('revision 4');
  const entity = panel.getByRole('region', { name: 'Synthetic Delay', exact: true });
  await expect(entity).toContainText('revision 4');
  const torrentRow = entity.getByRole('row', { name: /torrent_delay/ });
  await expect(torrentRow).toHaveAttribute('data-state', 'pending');
  await expect(torrentRow.getByRole('cell').nth(2)).toHaveText('120');

  // Keep from the entity view, against the reloaded revision.
  await torrentRow.getByRole('button', { name: 'Keep mine for Synthetic Delay torrent_delay' }).click();
  await expect(group.getByRole('group')).toHaveCount(0);
  await torrentRow.getByRole('button', { name: 'Confirm keep mine for Synthetic Delay torrent_delay' }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Kept your value for “torrent_delay” of “Synthetic Delay”.' })).toBeVisible();
  await expect(panel.locator('[data-stale]')).toHaveCount(0);
  expect(resolutions.at(-1)?.ifMatch).toBe('"4"');
  await expect(torrentRow).toHaveAttribute('data-state', 'overridden');
  await expect(torrentRow.getByRole('cell').nth(1)).toHaveText('30');
  await expect(torrentRow.getByRole('cell').nth(2)).toHaveText('120');
  expect(patchRow(stack, ids.delay, 'torrent_delay')).toEqual({ state: 'active', base: '30', value: '120', pending_upstream: null });
  await expect(entity).toContainText('revision 5');
  await expect(harbor).toContainText('1 pending');

  // Take the other one from the conflict list, which reloaded revision 5.
  await expect(torrent).toHaveCount(0);
  const usenet = group.locator('.pcd-conflicts > li').filter({ hasText: 'usenet_delay' });
  await expect(group).toContainText('revision 5');
  await usenet.getByRole('button', { name: 'Take upstream for Synthetic Delay usenet_delay' }).click();
  const confirmTake = usenet.getByRole('group', { name: 'Confirm take upstream for Synthetic Delay usenet_delay' });
  await expect(confirmTake).toContainText('Your local value for “usenet_delay” is discarded');
  await confirmTake.getByRole('button', { name: 'Confirm take upstream for Synthetic Delay usenet_delay' }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Took the upstream value for “usenet_delay” of “Synthetic Delay”.' })).toBeVisible();
  expect(resolutions.at(-1)).toEqual({ path: `/api/v1/profile-entities/${ids.delay}/conflicts/resolve`, ifMatch: '"5"',
    body: { resolutions: [{ path: 'usenet_delay', resolution: 'take' }] } });
  await expect(conflicts.getByText('No pending conflicts.')).toBeVisible();
  await expect(harbor).toContainText('None');
  const usenetRow = entity.getByRole('row', { name: /usenet_delay/ });
  await expect(usenetRow).toHaveAttribute('data-state', 'clean');
  await expect(usenetRow.getByRole('cell').nth(2)).toHaveText('15');
  expect(patchRow(stack, ids.delay, 'usenet_delay')).toBeUndefined();

  // Entities filter by kind; a detached entity can be reviewed and edited like a local one (PRF-047).
  const entities = panel.getByRole('region', { name: 'Entities in Synthetic Harbor' });
  await expect(entities.locator('li.record')).toHaveCount(3);
  await expect(entities.getByRole('button', { name: 'Review Synthetic Detached' })).toBeVisible();
  await entities.getByRole('checkbox', { name: 'Custom format' }).check();
  await expect(entities.locator('li.record')).toHaveCount(2);
  await expect(entities.locator('li.record').filter({ hasText: 'Synthetic Delay' })).toHaveCount(0);
  await entities.getByRole('button', { name: 'Review Synthetic HDR' }).click();
  const hdr = panel.getByRole('region', { name: 'Synthetic HDR', exact: true });
  const rename = hdr.getByRole('row', { name: /include_in_rename/ });
  await expect(rename).toHaveAttribute('data-state', 'overridden');
  await expect(rename.getByRole('cell').nth(1)).toHaveText('false');
  await expect(rename.getByRole('cell').nth(2)).toHaveText('true');
  await expectAccessible(page, 'profile entity provenance');

  // The other database lists its own entities.
  await databases.getByRole('button', { name: /Synthetic Bundle/ }).click();
  await expect(panel.getByRole('region', { name: 'Entities in Synthetic Bundle' }).locator('li.record')).toHaveCount(1);
  await expect(panel.getByRole('region', { name: 'Pending conflicts in Synthetic Bundle' })).toContainText('No pending conflicts.');

  // The panel fits a phone-width viewport; the provenance table scrolls inside its own region.
  await page.setViewportSize({ width: 390, height: 844 });
  await databases.getByRole('button', { name: /Synthetic Harbor/ }).click();
  await entities.getByRole('checkbox', { name: 'Custom format' }).uncheck();
  await expect(entities.locator('li.record')).toHaveCount(3);
  await entities.getByRole('button', { name: 'Review Synthetic Delay' }).click();
  await expect(panel.getByRole('region', { name: 'Synthetic Delay', exact: true })).toBeVisible();
  const box = await panel.boundingBox();
  expect(box && box.x + box.width).toBeLessThanOrEqual(390);
  expect(await panel.evaluate((node) => node.scrollWidth <= node.clientWidth)).toBe(true);
});

test('apply a database preset to the quality sizes once', async ({ page, stack }) => {
  await signIn(page, stack);
  const { ask } = seedProfileDatabases(stack);
  withDatabase(stack, (db) => {
    const { created_at: now } = db.prepare('SELECT created_at FROM users LIMIT 1').get() as { created_at: string };
    const entity = db.prepare("INSERT INTO pcd_entities (created_at, updated_at, kind, name, name_fold, origin, upstream_present, revision, upstream_doc, database_id) VALUES (?, ?, 'quality_size', 'movie/Lantern', 'movie/lantern', 'upstream', 1, 1, '{\"name\":\"movie/Lantern\"}', ?)")
      .run(now, now, ask);
    db.prepare("INSERT INTO quality_size_presets (created_at, updated_at, kind, name, origin, pcd_entity_id, version, rows) VALUES (?, ?, 'movie', 'synharbor/Lantern', 'upstream', ?, 1, ?)")
      .run(now, now, Number(entity.lastInsertRowid), JSON.stringify([{ quality: 'WEBDL-1080p', min: 4, max: 120, preferred: 80 }]));
  });

  await page.getByRole('link', { name: 'Profiles', exact: true }).click();
  const presets = region(page, 'Database presets');
  await presets.getByRole('button', { name: /Apply to settings.*synharbor\/Lantern/ }).click();
  const confirm = presets.getByRole('group', { name: 'Confirm applying quality sizes synharbor/Lantern (movie)' });
  await expect(confirm).toContainText('movies and TV share');
  await expectAccessible(page, 'preset confirmation');
  await confirm.getByRole('button', { name: 'Apply' }).click();
  await expect(presets.getByRole('status')).toHaveText('Applied synharbor/Lantern (movie) to settings.');
  const sizes = region(page, 'Quality sizes');
  await sizes.getByLabel('Movie quality').selectOption('WEBDL-1080p');
  await expect(sizes.getByLabel('Maximum size (MB/min)')).toHaveValue('120');
});
