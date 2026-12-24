import { DatabaseSync } from 'node:sqlite';
import type { Stack } from './stack';

// No served route links a PCD database or pulls upstream yet, so the test seeds
// synthetic databases, entities and pending patches straight into the
// disposable stack's SQLite state, then drives the real #136 and #142 routes.
// Every name and value is invented for this test.

export type Seeded = { ask: number; bundle: number; delay: number; hdr: number };

export function withDatabase<T>(stack: Stack, work: (db: DatabaseSync) => T): T {
  const db = new DatabaseSync(stack.database);
  try {
    db.exec('PRAGMA busy_timeout = 5000');
    return work(db);
  } finally {
    db.close();
  }
}

export function seedProfileDatabases(stack: Stack): Seeded {
  return withDatabase(stack, (db) => {
    // Reuse the stored datetime format of a row the server wrote.
    const { created_at: now } = db.prepare('SELECT created_at FROM users LIMIT 1').get() as { created_at: string };
    const database = db.prepare('INSERT INTO pcd_databases (created_at, updated_at, name, short_name, kind, conflict_strategy, writable) VALUES (?, ?, ?, ?, ?, ?, 0)');
    const entity = db.prepare('INSERT INTO pcd_entities (created_at, updated_at, kind, name, name_fold, origin, upstream_present, revision, upstream_doc, database_id) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?)');
    const patch = db.prepare('INSERT INTO pcd_patches (layer, op, path, base, value, state, conflict_reason, pending_upstream, updated_at, entity_id) VALUES (\'local\', \'set\', ?, ?, ?, ?, ?, ?, ?, ?)');
    const id = (result: { lastInsertRowid: number | bigint }) => Number(result.lastInsertRowid);

    const bundle = id(database.run(now, now, 'Synthetic Bundle', 'synbundle', 'bundled', 'override'));
    const ask = id(database.run(now, now, 'Synthetic Harbor', 'synharbor', 'git', 'ask'));
    entity.run(now, now, 'custom_format', 'Bundle Remux', 'bundle remux', 'upstream', 1,
      JSON.stringify({ name: 'Bundle Remux', include_in_rename: false }), bundle);

    // An upstream pull moved both delays while the user's overrides were in place (PRF-041 ask).
    const delay = id(entity.run(now, now, 'delay_profile', 'Synthetic Delay', 'synthetic delay', 'upstream', 3, JSON.stringify({
      name: 'Synthetic Delay', protocol: { preferred_protocol: 'prefer_usenet' }, usenet_delay: 15, torrent_delay: 30,
      bypass: { bypass_if_highest_quality: true, bypass_if_above_custom_format_score: false, minimum_custom_format_score: 0 }
    }), ask));
    patch.run('torrent_delay', '60', '120', 'pending', 'guard_mismatch', '30', now, delay);
    patch.run('usenet_delay', '0', '5', 'pending', 'guard_mismatch', '15', now, delay);

    const hdr = id(entity.run(now, now, 'custom_format', 'Synthetic HDR', 'synthetic hdr', 'upstream', 2,
      JSON.stringify({ name: 'Synthetic HDR', include_in_rename: false }), ask));
    patch.run('include_in_rename', 'false', 'true', 'active', null, null, now, hdr);
    entity.run(now, now, 'custom_format', 'Synthetic Detached', 'synthetic detached', 'detached', 1,
      JSON.stringify({ name: 'Synthetic Detached', include_in_rename: false }), ask);
    return { ask, bundle, delay, hdr };
  });
}

export function patchRow(stack: Stack, entityId: number, path: string) {
  return withDatabase(stack, (db) => db.prepare('SELECT state, base, value, pending_upstream FROM pcd_patches WHERE entity_id = ? AND path = ?')
    .get(entityId, path)) as { state: string; base: string | null; value: string | null; pending_upstream: string | null } | undefined;
}
