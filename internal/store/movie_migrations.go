package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"ariga.io/atlas/sql/migrate"
)

const (
	// movieItemIDsVersion is the D25 migration that rewrites movie_id
	// columns to movie item ids (RDM-005).
	movieItemIDsVersion = "20261227010000"
	// dropLegacyMoviesVersion is the D25 migration that drops movies,
	// media_files and extra_files.
	dropLegacyMoviesVersion = "20261227230000"
)

// movieMigrationSteps runs the Go steps around the movie migrations inside
// the migration transaction.
type movieMigrationSteps struct {
	tx       *sql.Tx
	postgres bool
	// recorded holds the versions applied before this run.
	recorded map[string]bool
	jobsDone bool
}

// beforeLegacyDrop applies the migrations before dropLegacyMoviesVersion
// when that one is pending, rewrites queued jobs while movies still exists,
// projects every legacy movie onto the unified catalog, and refuses the drop,
// naming the movies, while one cannot be projected. Nothing is dropped
// silently.
func (steps *movieMigrationSteps) beforeLegacyDrop(ctx context.Context, executor *migrate.Executor, files []migrate.File, target string) error {
	if steps.recorded[dropLegacyMoviesVersion] || (target != "" && target < dropLegacyMoviesVersion) {
		return nil
	}
	var previous string
	for _, file := range files {
		if file.Version() < dropLegacyMoviesVersion {
			previous = file.Version()
		}
	}
	if previous == "" {
		return nil
	}
	if !steps.recorded[previous] {
		if err := executor.ExecuteTo(ctx, previous); err != nil && !errors.Is(err, migrate.ErrNoPendingFiles) {
			return err
		}
	}
	if err := steps.afterMovieItemIDs(ctx); err != nil {
		return err
	}
	unprojected, err := catchUpLegacyMovies(ctx, steps.tx, steps.postgres)
	if err != nil {
		return err
	}
	if len(unprojected) > 0 {
		return unprojectedMoviesError(unprojected)
	}
	// Safety net: never drop a movie or a movie file that is not in the
	// unified catalog.
	var movies, legacyFiles int
	if err := steps.tx.QueryRowContext(ctx, `SELECT count(*) FROM movies WHERE item_id IS NULL
		OR NOT EXISTS (SELECT 1 FROM item_slots WHERE item_slots.item_id = movies.item_id)`).Scan(&movies); err != nil {
		return err
	}
	if err := steps.tx.QueryRowContext(ctx, `SELECT count(*) FROM media_files WHERE catalog_file_id IS NULL`).Scan(&legacyFiles); err != nil {
		return err
	}
	if movies > 0 || legacyFiles > 0 {
		return fmt.Errorf("%d movies and %d movie files are not in the unified catalog, and migration %s drops the legacy movie tables; nothing was changed",
			movies, legacyFiles, dropLegacyMoviesVersion)
	}
	return nil
}

// afterMovieItemIDs rewrites queued jobs once, if this run applied
// movieItemIDsVersion.
func (steps *movieMigrationSteps) afterMovieItemIDs(ctx context.Context) error {
	if steps.jobsDone || steps.recorded[movieItemIDsVersion] {
		return nil
	}
	var applied int
	query := Bind(steps.postgres, "SELECT count(*) FROM bonnyread_atlas_revisions WHERE version = ?")
	if err := steps.tx.QueryRowContext(ctx, query, movieItemIDsVersion).Scan(&applied); err != nil || applied == 0 {
		return err
	}
	steps.jobsDone = true
	return rewriteMovieJobArgs(ctx, steps.tx, steps.postgres)
}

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
