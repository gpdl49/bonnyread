package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/riverdriver/riversqlite"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const movieItemIDsMigration = "_movie_item_ids.sql"

// The migration rewrites columns in place, so it needs the pre-release D25
// exception and must be refused after the first release.
func TestMovieItemIDsMigrationIsPrereleaseException(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(files, func(file migrate.File) bool { return strings.HasSuffix(file.Name(), movieItemIDsMigration) })
		if at < 0 {
			t.Fatalf("%s: missing the movie item ids migration", engine)
		}
		file := files[at]
		if file.Version() != movieItemIDsVersion {
			t.Errorf("%s: version %s, want %s", engine, file.Version(), movieItemIDsVersion)
		}
		if err := LintCatalogMigration(file.Name(), file.Bytes(), true); err != nil {
			t.Errorf("%s: %v", engine, err)
		}
		if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err == nil {
			t.Errorf("%s: accepted after the first release", engine)
		}
	}
}

// rawJob inserts River job arguments as they were encoded before the upgrade.
type rawJob struct {
	kind string
	args map[string]any
}

func (job rawJob) Kind() string                 { return job.kind }
func (job rawJob) MarshalJSON() ([]byte, error) { return json.Marshal(job.args) }

// A populated pre-change database: every movie_id becomes the movie's item
// id, a movie that was never projected gets an item, rows naming a missing
// movie are dropped or cleared, and queued jobs follow (RDM-005, D25).
func TestMovieItemIDsUpgradeRewritesReferences(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state, engine := t.Context(), t.TempDir(), dialect.SQLite
		postgres := config.IsPostgres()
		if postgres {
			engine = dialect.Postgres
		}
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(files, func(file migrate.File) bool { return strings.HasSuffix(file.Name(), movieItemIDsMigration) })
		if at < 1 {
			t.Fatal("missing the movie item ids migration or its predecessors")
		}

		var db *sql.DB
		var closeOld func() error
		if postgres {
			pool, pg, err := config.openPostgres(ctx)
			if err != nil {
				t.Fatal(err)
			}
			db, closeOld = pg, func() error { err := pg.Close(); pool.Close(); return err }
		} else {
			lite, err := storage.Open(ctx, state)
			if err != nil {
				t.Fatal(err)
			}
			db, closeOld = lite.DB, lite.Close
		}
		open := true
		defer func() {
			if open {
				_ = closeOld()
			}
		}()
		if err := migrateCatalogDialect(ctx, db, engine, files[at-1].Version()); err != nil {
			t.Fatal(err)
		}
		if err := migrateTestRiver(ctx, db, postgres); err != nil {
			t.Fatal(err)
		}
		// items is unchanged by the migration, so today's client can seed it.
		old := ent.NewClient(ent.Driver(entsql.OpenDB(engine, db)))
		for _, id := range []int64{100, 200} {
			old.Item.Create().SetID(id).SetKind(item.KindMovie).SetTitle("Projected").SetCleanTitle("projected").
				SetSortKey(0).ExecX(ctx)
		}
		bind := func(statement string) string {
			if !postgres {
				return statement
			}
			for n := 1; strings.Contains(statement, "?"); n++ {
				statement = strings.Replace(statement, "?", "$"+string(rune('0'+n)), 1)
			}
			return statement
		}
		now := time.Now().UTC()
		release, err := json.Marshal(model.IndexerRelease{Title: "Synthetic release"})
		if err != nil {
			t.Fatal(err)
		}
		for _, statement := range []string{
			// Only one movie may be monitored; the projected one is adopted.
			`INSERT INTO movies (id, metadata_id, title, year, slot, slot_path, item_id)
				VALUES (1, 'library:tmdb:1', 'Projected', 2024, '1080p', '/adopted/Projected (2024)', 100)`,
			`INSERT INTO movies (id, metadata_id, title, year, runtime_minutes, slot) VALUES (2, 'tmdb:2', 'Ünprojected  Movie', 2023, 95, '1080p')`,
			`INSERT INTO downloads (id, movie_id, release_title, release_id, nzb_url) VALUES ('d1', 1, 'One', 'r1', 'https://indexer.invalid/1')`,
			`INSERT INTO downloads (id, movie_id, release_title, release_id, nzb_url) VALUES ('d2', 2, 'Two', 'r1', 'https://indexer.invalid/2')`,
			`INSERT INTO downloads (id, movie_id, release_title, release_id, nzb_url) VALUES ('orphan', 99, 'Gone', 'r1', 'https://indexer.invalid/3')`,
			// The adopted movie's file and a default movie root let the
			// catch-up projection place both movies before the legacy drop.
			`INSERT INTO media_files (id, movie_id, path, root_id, size_bytes, source) VALUES (1, 1, 'Projected (2024)/projected.mkv', 'movies', 10, 'library_import')`,
		} {
			if _, err := db.ExecContext(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		for _, row := range []struct {
			statement string
			args      []any
		}{
			{`INSERT INTO root_folders (id, path, media_kind, marker, default_import, created_at)
				VALUES ('movies', '/library/movies', 'movie', '00000000-0000-4000-8000-000000000001', ?, ?)`, []any{true, now}},
			{`INSERT INTO quality_profiles (name, items, cutoff, created_at, updated_at) VALUES ('Fixture', '[]', 'WEBDL-1080p', ?, ?)`, []any{now, now}},
			{`INSERT INTO searches (id, movie_id, state, releases, created_at) VALUES ('s1', 2, 'succeeded', '[]', ?)`, []any{now}},
			{`INSERT INTO searches (id, movie_id, state, releases, created_at) VALUES ('s-orphan', 99, 'succeeded', '[]', ?)`, []any{now}},
			{`INSERT INTO blocklists (id, protocol, indexer_id, release_key, title, reason, movie_id, created_at)
				VALUES (1, 'usenet', 'x', 'k1', 'Blocked', 'manual', 1, ?)`, []any{now}},
			{`INSERT INTO blocklists (id, protocol, indexer_id, release_key, title, reason, movie_id, created_at)
				VALUES (2, 'usenet', 'x', 'k2', 'Blocked', 'manual', 99, ?)`, []any{now}},
			{`INSERT INTO unmapped_files (id, root_id, path, reason, movie_id, size_bytes, first_seen_ms, last_seen_ms)
				VALUES (1, 'movies', 'stray.mkv', 'item_folder', 2, 1, 1, 1)`, nil},
			{`INSERT INTO release_decisions (release_key, indexer_id, title, target_kind, movie_id, slot, item_ids, gain_item_ids,
				verdict, codes, params, profile_gen, library_gen, source, created_at)
				VALUES ('k1', 'x', 'Decided', 'slot', 1, '1080p', '[1,2,99]', '[2]', 'accepted', '[]', '[]', 1, 1, 'rss', ?)`, []any{now}},
			{`INSERT INTO grab_slots (movie_id, slot) VALUES (2, '1080p')`, nil},
			{`INSERT INTO pending_grabs (movie_id, slot, release_key, indexer_id, title, release, source, reason,
				first_seen_at, window_start, due_at, created_at, updated_at)
				VALUES (1, '1080p', 'k1', 'x', 'Held', ?, 'rss', 'delay', ?, ?, ?, ?, ?)`, []any{string(release), now, now, now, now, now}},
			{`INSERT INTO grab_decisions (movie_id, slot, release_key, indexer_id, title, protocol, source, verdict, codes, findings,
				slot_version, created_at) VALUES (2, '1080p', 'k1', 'x', 'Seen', 'usenet', 'rss', 'rejected', '[]', '[]', 1, ?)`, []any{now}},
		} {
			if _, err := db.ExecContext(ctx, bind(row.statement), row.args...); err != nil {
				t.Fatalf("%s: %v", row.statement, err)
			}
		}
		subject := map[string]any{"kind": "movie", "id": "2", "slot": "1080p"}
		jobs := []rawJob{
			{"first_live", map[string]any{"action": "search", "movieId": 2, "owner": "admin"}},
			{"pending_resolve", map[string]any{"movieId": 1, "slot": "1080p", "due": 0}},
			{"notify.deliver", map[string]any{"id": 1, "route": map[string]any{
				"event": map[string]any{"subject": subject}, "source": map[string]any{"subject": subject}}}},
			{"event:notify.route", map[string]any{"event": map[string]any{"subject": subject}, "source": map[string]any{"subject": subject}}},
			{"first_live", map[string]any{"action": "search", "movieId": 1, "owner": "admin"}},
		}
		ids := make([]int64, len(jobs))
		insert := func(job rawJob) (int64, error) {
			if postgres {
				client, err := river.NewClient(riverdatabasesql.New(db), &river.Config{})
				if err != nil {
					return 0, err
				}
				result, err := client.Insert(ctx, job, nil)
				if err != nil {
					return 0, err
				}
				return result.Job.ID, nil
			}
			client, err := river.NewClient(riversqlite.New(db), &river.Config{})
			if err != nil {
				return 0, err
			}
			result, err := client.Insert(ctx, job, nil)
			if err != nil {
				return 0, err
			}
			return result.Job.ID, nil
		}
		for n, job := range jobs {
			if ids[n], err = insert(job); err != nil {
				t.Fatal(err)
			}
		}
		// The last job finished before the upgrade and keeps its history.
		if _, err := db.ExecContext(ctx, bind("UPDATE river_job SET state = 'completed', finalized_at = ? WHERE id = ?"), now, ids[4]); err != nil {
			t.Fatal(err)
		}
		open = false
		if err := closeOld(); err != nil {
			t.Fatal(err)
		}

		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		c := upgraded.Catalog
		i2 := c.Item.Query().Where(item.TitleEQ("Ünprojected  Movie")).OnlyIDX(ctx)
		if i2 == 100 || i2 == 200 || (!postgres && i2 != 202) {
			t.Fatalf("unprojected movie item = %d", i2)
		}
		if got, err := catalogrow.MovieByID(ctx, c, 100); err != nil || got.Title != "Projected" || got.Monitored || got.RootID != "movies" ||
			got.Folder != "Projected (2024)" || got.MetadataID != "library:tmdb:1" {
			t.Fatalf("projected movie = %+v, %v", got, err)
		}
		created := c.Item.GetX(ctx, i2)
		if created.Kind != item.KindMovie || created.Title != "Ünprojected  Movie" || created.ReleaseAt == nil ||
			created.ReleaseAt.Year() != 2023 || created.RuntimeMin == nil || *created.RuntimeMin != 95 {
			t.Errorf("created item = %+v", created)
		}

		downloads := map[string]int64{}
		for _, row := range c.Download.Query().AllX(ctx) {
			items, err := downloadrow.DownloadItemIDs(ctx, c, row.ID)
			if err != nil || len(items) != 1 {
				t.Fatalf("download %s items = %v, %v", row.ID, items, err)
			}
			downloads[row.ID] = items[0]
		}
		if len(downloads) != 2 || downloads["d1"] != 100 || downloads["d2"] != i2 {
			t.Errorf("downloads = %v, want d1=100 d2=%d and no orphan", downloads, i2)
		}
		if searches := c.Search.Query().AllX(ctx); len(searches) != 1 || searches[0].ID != "s1" || searches[0].ItemID != i2 {
			t.Errorf("searches = %+v", searches)
		}
		for _, row := range c.Blocklist.Query().AllX(ctx) {
			if (row.ID == 1) != (row.ItemID != nil && *row.ItemID == 100) || (row.ID == 2 && row.ItemID != nil) {
				t.Errorf("blocklist %d item = %v", row.ID, row.ItemID)
			}
		}
		if u := c.UnmappedFile.GetX(ctx, 1); u.ItemID == nil || *u.ItemID != i2 {
			t.Errorf("unmapped file item = %v", u.ItemID)
		}
		decision := c.ReleaseDecision.Query().OnlyX(ctx)
		if decision.ItemID != 100 || !slices.Equal(decision.ItemIds, []int{100, int(i2)}) || !slices.Equal(decision.GainItemIds, []int{int(i2)}) {
			t.Errorf("release decision = %d %v %v", decision.ItemID, decision.ItemIds, decision.GainItemIds)
		}
		if row := c.GrabSlot.Query().OnlyX(ctx); row.ItemID != i2 {
			t.Errorf("grab slot item = %d", row.ItemID)
		}
		if row := c.PendingGrab.Query().OnlyX(ctx); row.ItemID != 100 {
			t.Errorf("pending grab item = %d", row.ItemID)
		}
		if row := c.GrabDecision.Query().OnlyX(ctx); row.ItemID != i2 {
			t.Errorf("grab decision item = %d", row.ItemID)
		}
		// The autograb foreign keys now reference items.
		if err := c.GrabSlot.Create().SetItemID(999_999).SetSlot("720p").Exec(ctx); err == nil {
			t.Error("a grab slot for a missing item was stored")
		}
		if err := c.GrabSlot.Create().SetItemID(200).SetSlot("720p").Exec(ctx); err != nil {
			t.Errorf("grab slot for an item: %v", err)
		}

		args := func(id int64) map[string]any {
			t.Helper()
			var raw []byte
			if err := upgraded.State.DB.QueryRowContext(ctx, bind(map[bool]string{false: "SELECT json(args) FROM river_job WHERE id = ?", true: "SELECT args FROM river_job WHERE id = ?"}[postgres]), id).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var out map[string]any
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
			return out
		}
		path := func(value map[string]any, keys ...string) any {
			var at any = value
			for _, key := range keys {
				m, _ := at.(map[string]any)
				at = m[key]
			}
			return at
		}
		want := float64(i2)
		if got := args(ids[0]); got["itemId"] != want || got["movieId"] != nil || got["action"] != "search" {
			t.Errorf("first_live args = %v", got)
		}
		if got := args(ids[1]); got["itemId"] != float64(100) || got["movieId"] != nil || got["slot"] != "1080p" {
			t.Errorf("pending_resolve args = %v", got)
		}
		wantID := strconv.FormatInt(i2, 10)
		deliver := args(ids[2])
		for _, keys := range [][]string{{"route", "event", "subject", "id"}, {"route", "source", "subject", "id"}} {
			if got := path(deliver, keys...); got != wantID {
				t.Errorf("notify.deliver %v = %v, want %s", keys, got, wantID)
			}
		}
		route := args(ids[3])
		for _, keys := range [][]string{{"event", "subject", "id"}, {"source", "subject", "id"}} {
			if got := path(route, keys...); got != wantID {
				t.Errorf("event:notify.route %v = %v, want %s", keys, got, wantID)
			}
		}
		if got := args(ids[4]); got["movieId"] != float64(1) || got["itemId"] != nil {
			t.Errorf("completed job args changed: %v", got)
		}

		// The catch-up projection before the legacy drop completes the bare item.
		view, err := catalogrow.MovieByID(ctx, c, i2)
		if err != nil || !view.Monitored || view.Year != 2023 || view.Title != "Ünprojected  Movie" || view.MetadataID != "tmdb:2" ||
			view.RootID != "movies" || view.Folder != "Ünprojected  Movie (2023)" {
			t.Fatalf("view = %+v, %v", view, err)
		}
		if slots, err := downloadrow.DownloadItemSlotIDs(ctx, c, "d2"); err != nil || len(slots) != 1 || slots[0] != view.ItemSlotID {
			t.Errorf("download item slots = %v, %v, want %d", slots, err, view.ItemSlotID)
		}
		if files, err := catalogrow.MovieFilesOf(ctx, c, 100); err != nil || len(files) != 1 || files[0].Path != "Projected (2024)/projected.mkv" {
			t.Errorf("adopted movie files = %+v, %v", files, err)
		}
		if got := c.Item.GetX(ctx, i2); got.CleanTitle != "ünprojected movie" {
			t.Errorf("clean title = %q", got.CleanTitle)
		}
		if err := checkMovieItemIDsRerun(ctx, upgraded); err != nil {
			t.Error(err)
		}
	})
}

// checkMovieItemIDsRerun confirms the migration is recorded, so a restart
// does not rewrite queued jobs a second time.
func checkMovieItemIDsRerun(ctx context.Context, s *Store) error {
	revisions, err := readRevisionHistory(ctx, s.State.DB)
	if err != nil {
		return err
	}
	for _, revision := range revisions {
		if revision.Version == movieItemIDsVersion {
			return nil
		}
	}
	return sql.ErrNoRows
}
