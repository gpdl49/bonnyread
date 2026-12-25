import type { Page } from '@playwright/test';
import type { Schema } from '../src/lib/api';
import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { seedProfileDatabases, withDatabase } from './support/pcd';
import type { Stack } from './support/stack';
import { region } from './support/workflow';

// Local-layer edit and reset of a PCD profile entity (PRF-035, PRF-036,
// PRF-037) against the real routes. Like profile-databases.spec.ts, the test
// seeds synthetic state into the disposable stack's SQLite database because no
// served route links a database or pulls upstream yet. Every name and value is
// invented for this test.

type Write = { method: string; path: string; ifMatch: string | undefined; body: unknown };

function recordWrites(page: Page) {
  const seen: Write[] = [];
  page.on('request', (request) => {
    const url = new URL(request.url());
    if (/^\/api\/v1\/profile-entities\/\d+(\/reset)?$/.test(url.pathname) && request.method() !== 'GET') {
      seen.push({ method: request.method(), path: url.pathname, ifMatch: request.headers()['if-match'], body: request.postDataJSON() });
    }
  });
  return seen;
}

/** A clean upstream delay profile in the Synthetic Bundle database with one local override. */
function seedEditable(stack: Stack, databaseId: number) {
  return withDatabase(stack, (db) => {
    const { created_at: now } = db.prepare('SELECT created_at FROM users LIMIT 1').get() as { created_at: string };
    const entity = db.prepare('INSERT INTO pcd_entities (created_at, updated_at, kind, name, name_fold, origin, upstream_present, revision, upstream_doc, database_id) VALUES (?, ?, ?, ?, ?, \'upstream\', 1, 1, ?, ?)')
      .run(now, now, 'delay_profile', 'Synthetic Lantern Delay', 'synthetic lantern delay', JSON.stringify({
        name: 'Synthetic Lantern Delay', protocol: { preferred_protocol: 'prefer_usenet' }, usenet_delay: 15, torrent_delay: 30,
        bypass: { bypass_if_highest_quality: true, bypass_if_above_custom_format_score: false }
      }), databaseId);
    const id = Number(entity.lastInsertRowid);
    db.prepare('INSERT INTO pcd_patches (layer, op, path, base, value, state, updated_at, entity_id) VALUES (\'local\', \'set\', \'usenet_delay\', \'15\', \'45\', \'active\', ?, ?)')
      .run(now, id);
    return id;
  });
}

function entityState(stack: Stack, id: number) {
  return withDatabase(stack, (db) => ({
    revision: (db.prepare('SELECT revision FROM pcd_entities WHERE id = ?').get(id) as { revision: number }).revision,
    patches: db.prepare('SELECT layer, path, base, value, state FROM pcd_patches WHERE entity_id = ? ORDER BY path').all(id)
  }));
}

function bumpRevision(stack: Stack, id: number) {
  withDatabase(stack, (db) => db.prepare('UPDATE pcd_entities SET revision = revision + 1 WHERE id = ?').run(id));
}

async function openEntity(page: Page) {
  await page.getByRole('link', { name: 'Profiles', exact: true }).click();
  const panel = region(page, 'Profile databases');
  await panel.getByRole('navigation', { name: 'Linked profile databases' }).getByRole('button', { name: /Synthetic Bundle/ }).click();
  await panel.getByRole('region', { name: 'Entities in Synthetic Bundle' }).getByRole('button', { name: 'Review Synthetic Lantern Delay' }).click();
  const entity = panel.getByRole('region', { name: 'Synthetic Lantern Delay', exact: true });
  await expect(entity).toBeVisible();
  return { panel, entity };
}

test('edit and reset local values of a PCD entity with confirmation, validation and stale revisions', async ({ page, stack }) => {
  await signIn(page, stack);
  const { bundle } = seedProfileDatabases(stack);
  const id = seedEditable(stack, bundle);
  const writes = recordWrites(page);
  const { panel, entity } = await openEntity(page);
  await expect(entity).toContainText('revision 1');
  await expect(entity.getByRole('row', { name: /usenet_delay/ })).toHaveAttribute('data-state', 'overridden');

  // Opening the editor shows every effective path as JSON; nothing is sent yet.
  await entity.getByRole('button', { name: 'Edit local values of Synthetic Lantern Delay' }).click();
  const form = entity.getByRole('form', { name: 'Edit local values of Synthetic Lantern Delay' });
  await expect(form.getByRole('textbox', { name: 'usenet_delay' })).toHaveValue('45');
  await expect(form.getByRole('textbox', { name: 'protocol' })).toHaveValue('{"preferred_protocol":"prefer_usenet"}');
  await expect(entity.getByRole('table')).toHaveCount(0);
  await expectAccessible(page, 'profile entity editor');

  // Reviewing without a change says so; a value that is not JSON is caught in the browser.
  await form.getByRole('button', { name: 'Review changes' }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Nothing has changed yet.' })).toBeVisible();
  const torrent = form.getByRole('textbox', { name: 'torrent_delay' });
  await torrent.fill('ninety');
  await form.getByRole('button', { name: 'Review changes' }).click();
  await expect(torrent).toHaveAttribute('aria-invalid', 'true');
  await expect(torrent).toHaveAccessibleDescription(/Enter a JSON value/);
  await expect(panel.getByRole('alert').filter({ hasText: 'Some values need fixing' })).toBeVisible();
  const add = entity.getByRole('form', { name: 'Add a path to Synthetic Lantern Delay' });
  await add.getByRole('textbox', { name: 'Path' }).fill('usenet_delay');
  await add.getByRole('button', { name: 'Add path' }).click();
  await expect(add.getByText('This path is already listed')).toBeVisible();
  await expectAccessible(page, 'profile entity editor with problems');
  expect(writes).toEqual([]);

  // The server's validation (PRF-035) comes back per path and nothing is stored.
  await torrent.fill('-5');
  await form.getByRole('button', { name: 'Review changes' }).click();
  const confirmSave = entity.getByRole('group', { name: 'Confirm saving local values of Synthetic Lantern Delay' });
  await expect(confirmSave).toContainText('Reviewed at revision 1.');
  await expect(confirmSave.getByRole('listitem')).toHaveText(['torrent_delay: 30 → -5']);
  await expect(torrent).toBeDisabled();
  await confirmSave.getByRole('button', { name: 'Confirm save' }).click();
  await expect(torrent).toHaveAccessibleDescription('torrent_delay must not be negative');
  await expect(panel.getByRole('alert').filter({ hasText: 'The server did not accept these values' })).toBeVisible();
  expect(entityState(stack, id).revision).toBe(1);
  expect(writes).toEqual([{ method: 'PUT', path: `/api/v1/profile-entities/${id}`, ifMatch: '"1"', body: { doc: {
    name: 'Synthetic Lantern Delay', protocol: { preferred_protocol: 'prefer_usenet' }, usenet_delay: 45, torrent_delay: -5,
    bypass: { bypass_if_highest_quality: true, bypass_if_above_custom_format_score: false }
  } } }]);

  // The entity changes behind the browser: the save is refused, the editor
  // moves to the latest revision and keeps the user's edit for review.
  await torrent.fill('90');
  await form.getByRole('button', { name: 'Review changes' }).click();
  bumpRevision(stack, id);
  await confirmSave.getByRole('button', { name: 'Confirm save' }).click();
  await expect(panel.locator('[data-stale]')).toHaveText(/changed after you started editing/);
  expect(writes.at(-1)?.ifMatch).toBe('"1"');
  expect(entityState(stack, id).patches).toEqual([{ layer: 'local', path: 'usenet_delay', base: '15', value: '45', state: 'active' }]);
  await expect(entity).toContainText('revision 2');
  await expect(torrent).toHaveValue('90');
  await expect(confirmSave).toHaveCount(0);

  // Review again and save against revision 2.
  await form.getByRole('button', { name: 'Review changes' }).click();
  await expect(confirmSave).toContainText('Reviewed at revision 2.');
  await confirmSave.getByRole('button', { name: 'Back to editing' }).click();
  await expect(confirmSave).toHaveCount(0);
  await form.getByRole('button', { name: 'Review changes' }).click();
  await confirmSave.getByRole('button', { name: 'Confirm save' }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Saved 1 change to “Synthetic Lantern Delay” in your local layer (revision 3).' })).toBeVisible();
  await expect(panel.locator('[data-stale]')).toHaveCount(0);
  expect(writes.at(-1)?.ifMatch).toBe('"2"');
  await expect(form).toHaveCount(0);
  const torrentRow = entity.getByRole('row', { name: /torrent_delay/ });
  await expect(torrentRow).toHaveAttribute('data-state', 'overridden');
  await expect(torrentRow.getByRole('cell').nth(1)).toHaveText('30');
  await expect(torrentRow.getByRole('cell').nth(2)).toHaveText('90');
  expect(entityState(stack, id)).toEqual({ revision: 3, patches: [
    { layer: 'local', path: 'torrent_delay', base: '30', value: '90', state: 'active' },
    { layer: 'local', path: 'usenet_delay', base: '15', value: '45', state: 'active' }
  ] });

  // Resetting one path is guarded and names the value that comes back (PRF-037).
  const usenetRow = entity.getByRole('row', { name: /usenet_delay/ });
  await usenetRow.getByRole('button', { name: 'Reset Synthetic Lantern Delay usenet_delay' }).click();
  const confirmOne = usenetRow.getByRole('group', { name: 'Confirm reset of Synthetic Lantern Delay usenet_delay' });
  await expect(confirmOne).toContainText('Your local value for “usenet_delay” is deleted and the upstream value 15 takes effect. Reviewed at revision 3.');
  await expectAccessible(page, 'profile entity reset confirmation');
  await confirmOne.getByRole('button', { name: 'Cancel' }).click();
  await expect(confirmOne).toHaveCount(0);
  expect(writes).toHaveLength(3);
  await usenetRow.getByRole('button', { name: 'Reset Synthetic Lantern Delay usenet_delay' }).click();
  await confirmOne.getByRole('button', { name: 'Confirm reset of Synthetic Lantern Delay usenet_delay' }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Reset “usenet_delay” of “Synthetic Lantern Delay” to upstream (revision 4).' })).toBeVisible();
  expect(writes.at(-1)).toEqual({ method: 'POST', path: `/api/v1/profile-entities/${id}/reset`, ifMatch: '"3"', body: { paths: ['usenet_delay'] } });
  await expect(usenetRow).toHaveAttribute('data-state', 'clean');
  await expect(usenetRow.getByRole('cell').nth(2)).toHaveText('15');
  await expect(usenetRow.getByRole('button')).toHaveCount(0);

  // Reset all against a stale revision is refused and reloads; the retry is reviewed again.
  bumpRevision(stack, id);
  await entity.getByRole('button', { name: 'Reset all local overrides of Synthetic Lantern Delay' }).click();
  const confirmAll = entity.getByRole('group', { name: 'Confirm reset of every local override of Synthetic Lantern Delay' });
  await expect(confirmAll).toContainText('Every local override of “Synthetic Lantern Delay” is deleted');
  await expect(confirmAll).toContainText('Reviewed at revision 4.');
  await confirmAll.getByRole('button', { name: /Confirm reset/ }).click();
  await expect(panel.locator('[data-stale]')).toHaveText(/review them before resetting again/);
  expect(writes.at(-1)).toEqual({ method: 'POST', path: `/api/v1/profile-entities/${id}/reset`, ifMatch: '"4"', body: {} });
  await expect(entity).toContainText('revision 5');
  expect(entityState(stack, id).patches).toHaveLength(1);
  await entity.getByRole('button', { name: /Reset all local overrides/ }).click();
  await expect(confirmAll).toContainText('Reviewed at revision 5.');
  await confirmAll.getByRole('button', { name: /Confirm reset/ }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Reset every local override of “Synthetic Lantern Delay” to upstream (revision 6).' })).toBeVisible();
  expect(writes.at(-1)?.ifMatch).toBe('"5"');
  expect(entityState(stack, id)).toEqual({ revision: 6, patches: [] });
  await expect(torrentRow).toHaveAttribute('data-state', 'clean');
  await expect(entity.getByRole('button', { name: /Reset all local overrides/ })).toHaveCount(0);

  // Phone width: the editor and its confirmation stay inside the panel.
  await page.setViewportSize({ width: 390, height: 844 });
  await entity.getByRole('button', { name: 'Edit local values of Synthetic Lantern Delay' }).click();
  await form.getByRole('checkbox', { name: 'Remove bypass' }).check();
  await form.getByRole('button', { name: 'Review changes' }).click();
  await expect(confirmSave.getByRole('listitem')).toHaveText([/^bypass: removed \(was /]);
  await confirmSave.getByRole('button', { name: 'Confirm save' }).scrollIntoViewIfNeeded();
  await expect(confirmSave.getByRole('button', { name: 'Confirm save' })).toBeInViewport();
  const box = await panel.boundingBox();
  expect(box && box.x + box.width).toBeLessThanOrEqual(390);
  expect(await panel.evaluate((node) => node.scrollWidth <= node.clientWidth)).toBe(true);
  expect(await form.evaluate((node) => node.scrollWidth <= node.clientWidth)).toBe(true);
  await confirmSave.getByRole('button', { name: 'Back to editing' }).click();
  await form.getByRole('button', { name: 'Cancel editing' }).click();
  await expect(form).toHaveCount(0);
  expect(writes).toHaveLength(6);
});

test('profile entity edit and reset stay hidden without the profile update permission', async ({ page, stack }) => {
  await page.route('**/api/v1/auth/me', async (route) => {
    const response = await route.fetch();
    const principal: Schema['Principal'] = await response.json();
    await route.fulfill({ response, json: { ...principal, permissions: ['profile:read', 'library:read', 'system:read:health'] } });
  });
  await signIn(page, stack);
  const { bundle } = seedProfileDatabases(stack);
  seedEditable(stack, bundle);
  const writes = recordWrites(page);
  const { entity } = await openEntity(page);
  await expect(entity.getByText('editing or resetting it needs the profile update permission')).toBeVisible();
  await expect(entity.getByRole('button', { name: /Edit local values|Reset/ })).toHaveCount(0);
  await expect(entity.getByRole('row', { name: /usenet_delay/ })).toHaveAttribute('data-state', 'overridden');
  expect(writes).toEqual([]);
});
