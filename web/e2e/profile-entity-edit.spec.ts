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

type Write = { method: string; path: string; ifMatch: string | undefined; body: unknown; raw: string | null };

function recordWrites(page: Page) {
  const seen: Write[] = [];
  page.on('request', (request) => {
    const url = new URL(request.url());
    if (/^\/api\/v1\/profile-entities\/\d+(\/reset)?$/.test(url.pathname) && request.method() !== 'GET') {
      seen.push({ method: request.method(), path: url.pathname, ifMatch: request.headers()['if-match'], body: request.postDataJSON(), raw: request.postData() });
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

/** Inserts one more upstream delay profile into a database, with optional patches. */
function seedDelay(stack: Stack, databaseId: number, name: string, upstream: string, patches: { layer: string; path: string; base: string; value: string }[] = []) {
  return withDatabase(stack, (db) => {
    const { created_at: now } = db.prepare('SELECT created_at FROM users LIMIT 1').get() as { created_at: string };
    const id = Number(db.prepare('INSERT INTO pcd_entities (created_at, updated_at, kind, name, name_fold, origin, upstream_present, revision, upstream_doc, database_id) VALUES (?, ?, \'delay_profile\', ?, ?, \'upstream\', 1, 1, ?, ?)')
      .run(now, now, name, name.toLowerCase(), upstream, databaseId).lastInsertRowid);
    const patch = db.prepare('INSERT INTO pcd_patches (layer, op, path, base, value, state, updated_at, entity_id) VALUES (?, \'set\', ?, ?, ?, \'active\', ?, ?)');
    for (const p of patches) patch.run(p.layer, p.path, p.base, p.value, now, id);
    return id;
  });
}

async function openNamed(page: Page, name: string) {
  await page.getByRole('link', { name: 'Profiles', exact: true }).click();
  const panel = region(page, 'Profile databases');
  await panel.getByRole('navigation', { name: 'Linked profile databases' }).getByRole('button', { name: /Synthetic Bundle/ }).click();
  await panel.getByRole('region', { name: 'Entities in Synthetic Bundle' }).getByRole('button', { name: `Review ${name}` }).click();
  const entity = panel.getByRole('region', { name, exact: true });
  await expect(entity).toBeVisible();
  return { panel, entity };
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
  expect(writes).toMatchObject([{ method: 'PUT', path: `/api/v1/profile-entities/${id}`, ifMatch: '"1"', body: { doc: {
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
  await expect(panel.getByRole('status').filter({ hasText: 'Reset “usenet_delay” of “Synthetic Lantern Delay” (revision 4); it is now 15 from upstream.' })).toBeVisible();
  expect(writes.at(-1)).toMatchObject({ method: 'POST', path: `/api/v1/profile-entities/${id}/reset`, ifMatch: '"3"', body: { paths: ['usenet_delay'] } });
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
  expect(writes.at(-1)).toMatchObject({ method: 'POST', path: `/api/v1/profile-entities/${id}/reset`, ifMatch: '"4"', body: {} });
  expect(writes.at(-1)?.raw).toBe('{}');
  await expect(entity).toContainText('revision 5');
  expect(entityState(stack, id).patches).toHaveLength(1);
  await entity.getByRole('button', { name: /Reset all local overrides/ }).click();
  await expect(confirmAll).toContainText('Reviewed at revision 5.');
  await confirmAll.getByRole('button', { name: /Confirm reset/ }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Reset every local override of “Synthetic Lantern Delay” (revision 6).' })).toBeVisible();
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

// Values JSON.parse cannot hold: an integer beyond 2^53 and a number beyond
// float64 range. The server keeps both exactly (json.Number); the editor must too.
const precise = '{"preferred_protocol":"prefer_usenet","synthetic_huge":1e400,"synthetic_precision":12345678901234567890123}';

test('editing one path never rewrites values the browser cannot represent, and arbitrary path keys are kept', async ({ page, stack }) => {
  await signIn(page, stack);
  const { bundle } = seedProfileDatabases(stack);
  const id = seedDelay(stack, bundle, 'Synthetic Precise Delay', `{"name":"Synthetic Precise Delay","protocol":${precise},"usenet_delay":15,"torrent_delay":30,"bypass":{"bypass_if_highest_quality":true,"bypass_if_above_custom_format_score":false}}`);
  const writes = recordWrites(page);
  const { panel, entity } = await openNamed(page, 'Synthetic Precise Delay');

  // Provenance shows the exact values, not 12345678901234567000000 and null.
  await expect(entity.getByRole('row', { name: /protocol/ }).getByRole('cell').nth(2)).toHaveText(precise);
  await entity.getByRole('button', { name: 'Edit local values of Synthetic Precise Delay' }).click();
  const form = entity.getByRole('form', { name: 'Edit local values of Synthetic Precise Delay' });
  await expect(form.getByRole('textbox', { name: 'protocol' })).toHaveValue(precise);

  // An unrelated edit: the untouched protocol goes back byte for byte and gets no patch.
  await form.getByRole('textbox', { name: 'torrent_delay' }).fill('90');
  await form.getByRole('button', { name: 'Review changes' }).click();
  const confirmSave = entity.getByRole('group', { name: 'Confirm saving local values of Synthetic Precise Delay' });
  await expect(confirmSave.getByRole('listitem')).toHaveText(['torrent_delay: 30 → 90']);
  await confirmSave.getByRole('button', { name: 'Confirm save' }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Saved 1 change to “Synthetic Precise Delay”' })).toBeVisible();
  expect(writes[0]?.raw).toContain(`"protocol":${precise}`);
  expect(entityState(stack, id).patches).toEqual([{ layer: 'local', path: 'torrent_delay', base: '30', value: '90', state: 'active' }]);
  await expect(entity.getByRole('row', { name: /protocol/ }).getByRole('cell').nth(2)).toHaveText(precise);

  // A nested edit keeps the user's digits exactly, including those of untouched siblings.
  await entity.getByRole('button', { name: 'Edit local values of Synthetic Precise Delay' }).click();
  const edited = precise.replace('12345678901234567890123', '9007199254740993');
  await form.getByRole('textbox', { name: 'protocol' }).fill(edited);
  await form.getByRole('button', { name: 'Review changes' }).click();
  await expect(confirmSave.getByRole('listitem')).toHaveText([`protocol: ${precise} → ${edited}`]);
  await confirmSave.getByRole('button', { name: 'Confirm save' }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Saved 1 change to “Synthetic Precise Delay”' })).toBeVisible();
  expect(writes[1]?.raw).toContain(`"protocol":${edited}`);
  expect(entityState(stack, id).patches).toEqual([
    { layer: 'local', path: 'protocol', base: precise, value: edited, state: 'active' },
    { layer: 'local', path: 'torrent_delay', base: '30', value: '90', state: 'active' }
  ]);
  await expect(entity.getByRole('row', { name: /protocol/ }).getByRole('cell').nth(2)).toHaveText(edited);

  // A key repeated inside an edited object, even spelled with an escape, is
  // refused before review: the server would silently keep only the last one.
  await entity.getByRole('button', { name: 'Edit local values of Synthetic Precise Delay' }).click();
  const protocolField = form.getByRole('textbox', { name: 'protocol' });
  await protocolField.fill('{"preferred_protocol":"prefer_usenet","synthetic":{"a":1,"\\u0061":2}}');
  await form.getByRole('button', { name: 'Review changes' }).click();
  await expect(protocolField).toHaveAttribute('aria-invalid', 'true');
  await expect(protocolField).toHaveAccessibleDescription(/The key "a" appears more than once in one object/);
  await expect(confirmSave).toHaveCount(0);
  await protocolField.fill('{"preferred_protocol":"prefer_usenet","preferred_protocol":"only_usenet"}');
  await form.getByRole('button', { name: 'Review changes' }).click();
  await expect(protocolField).toHaveAccessibleDescription(/The key "preferred_protocol" appears more than once/);
  await form.getByRole('button', { name: 'Cancel editing' }).click();
  expect(writes).toHaveLength(2);

  // A path named __proto__ is an ordinary key: it is sent as typed and the
  // server's refusal of the unknown path is shown with the edit.
  await entity.getByRole('button', { name: 'Edit local values of Synthetic Precise Delay' }).click();
  const add = entity.getByRole('form', { name: 'Add a path to Synthetic Precise Delay' });
  await add.getByRole('textbox', { name: 'Path' }).fill('__proto__');
  await add.getByRole('textbox', { name: 'Value (JSON)' }).fill('{"synthetic":1}');
  await add.getByRole('button', { name: 'Add path' }).click();
  const proto = form.getByRole('textbox', { name: '__proto__' });
  await expect(proto).toHaveValue('{"synthetic":1}');
  await add.getByRole('textbox', { name: 'Path' }).fill('__proto__');
  await add.getByRole('button', { name: 'Add path' }).click();
  await expect(add.getByText('This path is already listed')).toBeVisible();
  await form.getByRole('button', { name: 'Review changes' }).click();
  await expect(confirmSave.getByRole('listitem')).toHaveText(['__proto__: added as {"synthetic":1}']);
  await confirmSave.getByRole('button', { name: 'Confirm save' }).click();
  await expect(panel.getByRole('alert').filter({ hasText: 'The server did not accept these values' })).toBeVisible();
  expect(writes[2]?.raw).toContain('"__proto__":{"synthetic":1}');
  await expect(form.getByRole('list', { name: 'Problems with this edit' })).toContainText('__proto__');
  expect(entityState(stack, id).revision).toBe(3);
  await form.getByRole('button', { name: 'Discard new path __proto__' }).click();
  await form.getByRole('button', { name: 'Cancel editing' }).click();
  expect(writes).toHaveLength(3);
});

test('resetting a local value that sits on a draft patch says the draft value takes effect', async ({ page, stack }) => {
  await signIn(page, stack);
  const { bundle } = seedProfileDatabases(stack);
  const id = seedDelay(stack, bundle, 'Synthetic Drafted Delay',
    '{"name":"Synthetic Drafted Delay","protocol":{"preferred_protocol":"prefer_usenet"},"usenet_delay":15,"torrent_delay":30,"bypass":{"bypass_if_highest_quality":true,"bypass_if_above_custom_format_score":false}}',
    [{ layer: 'draft', path: 'torrent_delay', base: '30', value: '75' }, { layer: 'local', path: 'torrent_delay', base: '30', value: '90' },
      { layer: 'local', path: 'usenet_delay', base: '15', value: '20' }]);
  const writes = recordWrites(page);
  const { panel, entity } = await openNamed(page, 'Synthetic Drafted Delay');
  const torrentRow = entity.getByRole('row', { name: /torrent_delay/ });
  await expect(torrentRow.getByRole('cell').nth(2)).toHaveText('90');

  // Reset all names the drafted path before anything is sent.
  await entity.getByRole('button', { name: 'Reset all local overrides of Synthetic Drafted Delay' }).click();
  const confirmAll = entity.getByRole('group', { name: 'Confirm reset of every local override of Synthetic Drafted Delay' });
  await expect(confirmAll).toContainText('“torrent_delay” then takes the draft layer\'s value, not upstream');
  await confirmAll.getByRole('button', { name: 'Cancel' }).click();

  await torrentRow.getByRole('button', { name: 'Reset Synthetic Drafted Delay torrent_delay' }).click();
  const confirmOne = torrentRow.getByRole('group', { name: 'Confirm reset of Synthetic Drafted Delay torrent_delay' });
  await expect(confirmOne).toContainText('Your local value for “torrent_delay” is deleted. This path has a draft patch, so the draft value 75 takes effect, not the upstream value 30.');
  expect(writes).toEqual([]);
  await confirmOne.getByRole('button', { name: /Confirm reset/ }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Reset “torrent_delay” of “Synthetic Drafted Delay” (revision 2); it is now 75 from the draft layer.' })).toBeVisible();
  await expect(torrentRow.getByRole('cell').nth(2)).toHaveText('75');
  expect(entityState(stack, id).patches).toEqual([
    { layer: 'draft', path: 'torrent_delay', base: '30', value: '75', state: 'active' },
    { layer: 'local', path: 'usenet_delay', base: '15', value: '20', state: 'active' }
  ]);
  // Only the draft is left on torrent_delay, so it offers no local reset.
  await expect(torrentRow.getByRole('button')).toHaveCount(0);
});

test('conflict values that round to the same browser number stay distinct, also on later pages', async ({ page, stack }) => {
  await signIn(page, stack);
  seedProfileDatabases(stack);
  // 2^53 + 1 and 2^53 both parse to 9007199254740992 in JavaScript.
  const [was, upstreamNow, yours] = ['9007199254740993', '9007199254740992', '9007199254740995'];
  withDatabase(stack, (db) => {
    const { created_at: now } = db.prepare('SELECT created_at FROM users LIMIT 1').get() as { created_at: string };
    const database = Number(db.prepare('INSERT INTO pcd_databases (created_at, updated_at, name, short_name, kind, conflict_strategy, writable) VALUES (?, ?, \'Synthetic Precision\', \'synprecision\', \'git\', \'ask\', 0)')
      .run(now, now).lastInsertRowid);
    const entity = db.prepare('INSERT INTO pcd_entities (created_at, updated_at, kind, name, name_fold, origin, upstream_present, revision, upstream_doc, database_id) VALUES (?, ?, \'delay_profile\', ?, ?, \'upstream\', 1, 1, ?, ?)');
    const patch = db.prepare('INSERT INTO pcd_patches (layer, op, path, base, value, state, conflict_reason, pending_upstream, updated_at, entity_id) VALUES (\'local\', \'set\', \'torrent_delay\', ?, ?, \'pending\', \'guard_mismatch\', ?, ?, ?)');
    // 50 ordinary conflicts fill the first page; the precise one is listed 51st.
    for (let n = 1; n <= 51; n++) {
      const name = n === 51 ? 'Synthetic Precise Conflict' : `Synthetic Filler ${String(n).padStart(2, '0')}`;
      const upstream = n === 51 ? upstreamNow : '30';
      const id = Number(entity.run(now, now, name, name.toLowerCase(), `{"name":${JSON.stringify(name)},"protocol":{"preferred_protocol":"prefer_usenet"},"usenet_delay":15,"torrent_delay":${upstream},"bypass":{"bypass_if_highest_quality":true,"bypass_if_above_custom_format_score":false}}`, database).lastInsertRowid);
      if (n === 51) patch.run(was, yours, upstreamNow, now, id);
      else patch.run('60', '120', '30', now, id);
    }
  });

  await page.getByRole('link', { name: 'Profiles', exact: true }).click();
  const panel = region(page, 'Profile databases');
  await panel.getByRole('navigation', { name: 'Linked profile databases' }).getByRole('button', { name: /Synthetic Precision/ }).click();
  const conflicts = panel.getByRole('region', { name: 'Pending conflicts in Synthetic Precision' });
  await expect(conflicts.getByRole('listitem', { name: /^Conflicts for / })).toHaveCount(50);
  const precise = conflicts.getByRole('listitem', { name: 'Conflicts for Synthetic Precise Conflict' });
  await expect(precise).toHaveCount(0);
  await conflicts.getByRole('button', { name: 'More conflicts' }).click();
  await expect(precise).toBeVisible();
  const values = precise.locator('.pcd-conflicts > li dd');
  await expect(values).toHaveText([was, upstreamNow, yours]);

  // Opening keep for review keeps the distinct values in view next to the decision.
  await precise.getByRole('button', { name: 'Keep mine for Synthetic Precise Conflict torrent_delay' }).click();
  await expect(precise.getByRole('group', { name: 'Confirm keep mine for Synthetic Precise Conflict torrent_delay' })).toBeVisible();
  await expect(values).toHaveText([was, upstreamNow, yours]);
  await precise.getByRole('button', { name: 'Cancel' }).click();

  // The entity's provenance shows the same exact values.
  await precise.getByRole('button', { name: 'Review Synthetic Precise Conflict' }).click();
  const entity = panel.getByRole('region', { name: 'Synthetic Precise Conflict', exact: true });
  const row = entity.getByRole('row', { name: /torrent_delay/ });
  await expect(row.getByRole('cell').nth(1)).toHaveText(upstreamNow);
  await expect(row.getByRole('cell').nth(2)).toHaveText(yours);
  await expect(row.getByRole('cell').nth(3)).toContainText(`upstream now ${upstreamNow}, was ${was}`);
});
