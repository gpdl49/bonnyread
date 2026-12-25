package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// movieItemIDsVersion is the D25 migration that rewrites movie_id columns to
// movie item ids (RDM-005).
const movieItemIDsVersion = "20261226130000"

// rewriteMovieJobArgs gives queued River jobs the movie item ids that the
// movieItemIDsVersion migration gave the catalog, in the same transaction.
// Movie work jobs carried the legacy movie id as movieId; notification jobs
// carry it as the id of a movie subject, which also decides who may receive
// the notification. Finalized jobs keep their history. A database without
// River tables has no queued jobs. River stores SQLite arguments as JSONB.
func rewriteMovieJobArgs(ctx context.Context, tx *sql.Tx, postgres bool) error {
	var exists bool
	query := "SELECT count(*) > 0 FROM sqlite_schema WHERE type = 'table' AND name = 'river_job'"
	if postgres {
		query = "SELECT to_regclass('river_job') IS NOT NULL"
	}
	if err := tx.QueryRowContext(ctx, query).Scan(&exists); err != nil || !exists {
		return err
	}
	const live = "state NOT IN ('completed', 'cancelled', 'discarded')"
	subjects := []struct{ kind, path string }{
		{"event:notify.route", "source.subject"},
		{"event:notify.route", "event.subject"},
		{"notify.deliver", "route.source.subject"},
		{"notify.deliver", "route.event.subject"},
	}
	var statements []string
	if postgres {
		statements = append(statements, `UPDATE river_job SET args = (river_job.args - 'movieId') || jsonb_build_object('itemId', m.item_id)
			FROM movies m WHERE river_job.kind IN ('first_live', 'pending_resolve') AND river_job.`+live+`
			AND m.id = CASE WHEN river_job.args->>'movieId' ~ '^[0-9]+$' THEN (river_job.args->>'movieId')::bigint END`)
		for _, s := range subjects {
			path := "'{" + strings.ReplaceAll(s.path, ".", ",") + "}'"
			id := "'{" + strings.ReplaceAll(s.path, ".", ",") + ",id}'"
			statements = append(statements, fmt.Sprintf(`UPDATE river_job SET args = jsonb_set(river_job.args, %[2]s, to_jsonb(m.item_id::text))
				FROM movies m WHERE river_job.kind = '%[1]s' AND river_job.%[4]s AND river_job.args #>> %[3]s = 'movie'
				AND m.id = CASE WHEN river_job.args #>> %[2]s ~ '^[0-9]+$' THEN (river_job.args #>> %[2]s)::bigint END`,
				s.kind, id, strings.TrimSuffix(path, "}'")+",kind}'", live))
		}
	} else {
		movie := "(SELECT item_id FROM movies WHERE movies.id = json_extract(river_job.args, '$.movieId'))"
		statements = append(statements, `UPDATE river_job SET args = jsonb_remove(jsonb_set(args, '$.itemId', `+movie+`), '$.movieId')
			WHERE kind IN ('first_live', 'pending_resolve') AND `+live+` AND `+movie+` IS NOT NULL`)
		for _, s := range subjects {
			subject := "(SELECT item_id FROM movies WHERE movies.id = CAST(json_extract(river_job.args, '$." + s.path + ".id') AS INTEGER))"
			statements = append(statements, fmt.Sprintf(`UPDATE river_job SET args = jsonb_set(args, '$.%[2]s.id', CAST(%[3]s AS TEXT))
				WHERE kind = '%[1]s' AND %[4]s AND json_extract(args, '$.%[2]s.kind') = 'movie' AND %[3]s IS NOT NULL`,
				s.kind, s.path, subject, live))
		}
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rewrite queued movie jobs: %w", err)
		}
	}
	return nil
}
