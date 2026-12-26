import { expect, expectAccessible, signIn, test } from './support/fixtures';
import { withDatabase } from './support/pcd';
import { region } from './support/workflow';

// A git database seeded with a recorded pull, then driven over the real link,
// pull and pulls routes. The repository host is invented and unresolvable, so
// the queued pull fails and is recorded as such. No network is needed.
test('show a git profile database, queue a pull and see it recorded, and reject a non-https link', async ({ page, stack }) => {
  await signIn(page, stack);
  const remote = 'https://git.synthetic.invalid/synthetic/profiles';
  const pinned = 'a'.repeat(40);
  withDatabase(stack, (db) => {
    const { created_at: now } = db.prepare('SELECT created_at FROM users LIMIT 1').get() as { created_at: string };
    const id = Number(db.prepare(`INSERT INTO pcd_databases (created_at, updated_at, name, short_name, kind, conflict_strategy, writable,
      repo_url, branch, priority, pinned_commit, remote_head, schema_version, extension_version) VALUES (?, ?, 'Synthetic Remote', 'synremote', 'git', 'override', 0, ?, 'main', 1, ?, ?, '1.1.0', '0.1.0')`)
      .run(now, now, remote, pinned, 'b'.repeat(40)).lastInsertRowid);
    db.prepare(`INSERT INTO pcd_pulls (from_commit, to_commit, trigger, status, stats, started_at, finished_at, database_id)
      VALUES (NULL, ?, 'link', 'applied', ?, ?, ?, ?)`)
      .run(pinned, JSON.stringify({ added: 2, changed: 0, removed: 0, detached: 0, unchanged: 0, conflicts: 0,
        renames: [{ kind: 'custom_format', oldName: 'Old Synthetic', newName: 'New Synthetic', journal: true }] }), now, now, id);
    // A notify check would have built this preview of the head (PRF-094).
    db.prepare('UPDATE pcd_databases SET update_preview = ? WHERE id = ?').run(JSON.stringify({
      // The preview is JSON, so it needs RFC 3339, not the column's time format.
      commit: 'b'.repeat(40), fromCommit: pinned, builtAt: new Date().toISOString(),
      stats: { added: 0, changed: 1, removed: 0, detached: 0, unchanged: 3, conflicts: 0 },
      changes: [{ entityId: 1, kind: 'custom_format', name: 'Synthetic HDR', change: 'changed', fields: [{ path: 'conditions', before: 1, after: 2 }] }],
      conflicts: [], profiles: [{ profileId: 1, name: 'Synthetic HD', mediaKind: 'movie', entityId: 2, slots: 4, becomeMet: 0, becomeUnmet: 1 }],
    }), id);
  });

  await page.getByRole('link', { name: 'Profiles', exact: true }).click();
  const panel = region(page, 'Profile databases');
  const repo = panel.getByRole('region', { name: 'Repository of Synthetic Remote' });
  await expect(repo).toContainText(remote);
  await expect(repo).toContainText('Healthy');
  await expect(repo).toContainText('aaaaaaaaaaaa');
  await expect(repo).toContainText('schema 1.1.0');
  await expect(repo).toContainText('Not Profilarr-compatible');
  await expect(repo).toContainText('extension schema 0.1.0');
  await expect(repo).toContainText('update available');
  await expect(repo.locator('li.record').first()).toContainText('2 added');
  await expect(repo.locator('li.record').first()).toContainText('Old Synthetic → New Synthetic');
  await expectAccessible(page, 'git profile database');

  await repo.getByRole('button', { name: 'Preview update' }).click();
  const preview = repo.getByRole('region', { name: 'Update preview' });
  await expect(preview).toContainText('Synthetic HDR');
  await expect(preview).toContainText('1 changed');
  await expect(preview).toContainText('1 would fall below it');

  await repo.getByRole('button', { name: 'Pull now' }).click();
  await expect(panel.getByRole('status').filter({ hasText: 'Queued a pull of “Synthetic Remote”.' })).toBeVisible();
  await expect(async () => {
    await repo.getByRole('button', { name: 'Refresh' }).click();
    // The preview above also lists records; the pulls follow their heading.
    await expect(repo.locator('h4 + ul > li.record').first()).toContainText('failed', { timeout: 1000 });
  }).toPass({ timeout: 60_000 });
  await expect(repo).toContainText('Last pull failed');
  // The pin is kept when a pull fails.
  await expect(repo).toContainText('aaaaaaaaaaaa');

  // Adding the extension schema warns first (PRF-068). The seeded database
  // already uses it, so it is made a writable, compatible one. It has no
  // access token, so the server refuses before anything leaves this host.
  await expect(repo.getByRole('button', { name: 'Add extension schema' })).toHaveCount(0);
  withDatabase(stack, (db) => {
    db.prepare("UPDATE pcd_databases SET extension_version = NULL, writable = 1 WHERE short_name = 'synremote'").run();
  });
  await repo.getByRole('button', { name: 'Refresh' }).click();
  await repo.getByRole('button', { name: 'Add extension schema' }).click();
  const confirmation = repo.getByRole('region', { name: 'Add the extension schema to Synthetic Remote?' });
  await expect(confirmation).toContainText('not Profilarr-compatible');
  await expect(confirmation).toContainText('pushed to the repository as a commit');
  await expectAccessible(page, 'extension schema confirmation');
  await confirmation.getByRole('button', { name: 'Add and push' }).click();
  await expect(panel.getByRole('alert')).toContainText('access token');

  await panel.getByRole('button', { name: 'Link a repository' }).click();
  const form = panel.getByRole('form', { name: 'Link a profile database' });
  await form.getByLabel('Name', { exact: true }).fill('Synthetic Plain');
  await form.getByLabel('Short name').fill('synplain');
  await form.getByLabel('Repository URL').fill('http://git.synthetic.invalid/plain');
  await form.getByRole('button', { name: 'Link', exact: true }).click();
  await expect(panel.getByRole('alert')).toContainText('https');
});
