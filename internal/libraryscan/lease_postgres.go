package libraryscan

import "context"

const databaseMillis = "floor(extract(epoch FROM clock_timestamp()) * 1000)::bigint"

const watcherCapacity = `WITH instant AS (SELECT ` + databaseMillis + ` AS ms),
	watched AS (
		SELECT 'watch:' || r.id AS name FROM root_folders r
		LEFT JOIN library_scans s ON s.id = r.id
		WHERE r.media_kind = 'movie' AND coalesce(s.watch, true)
	), members AS (
		SELECT id FROM watcher_nodes, instant WHERE heartbeat_at_ms >= ms - 30000
	), capacity AS (
		SELECT ms, EXISTS(SELECT 1 FROM members WHERE id = $1) AS live,
			ceil((SELECT count(*) FROM watched)::numeric /
				greatest((SELECT count(*) FROM members), 1))::bigint AS max_held
		FROM instant
	), held AS (
		SELECT l.id FROM leases l JOIN watched w ON w.name = l.id, instant
		WHERE holder_node = $1 AND expires_at_ms >= ms
	)`

// Heartbeat registers a PostgreSQL watcher node or refreshes its liveness.
func (leases *Leases) Heartbeat(ctx context.Context) error {
	_, err := leases.DB.ExecContext(ctx, `INSERT INTO watcher_nodes (id, heartbeat_at_ms)
		VALUES ($1, `+databaseMillis+`) ON CONFLICT (id) DO UPDATE
		SET heartbeat_at_ms = excluded.heartbeat_at_ms`, leases.Node)
	return err
}

// Leave removes a PostgreSQL watcher node from the set of live participants.
func (leases *Leases) Leave(ctx context.Context) error {
	_, err := leases.DB.ExecContext(ctx, `WITH removed AS (
		DELETE FROM watcher_nodes WHERE id = $1 RETURNING id
	) SELECT pg_notify('bonnyread_lease', current_schema()) FROM removed`, leases.Node)
	return err
}
