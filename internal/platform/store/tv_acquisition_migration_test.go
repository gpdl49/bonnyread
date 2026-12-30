package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"entgo.io/ent/dialect"
	"github.com/google/uuid"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

const tvAcquisitionMigration = "_tv_acquisition.sql"

func eachTVAcquisitionEngine(t *testing.T, test func(*testing.T, DatabaseConfig)) {
	t.Run("sqlite", func(t *testing.T) { test(t, DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { test(t, PostgreSQL(storetest.PostgresDSN(t))) })
}

// The migration must stay expand-only without a D25 exception, so that older
// PostgreSQL nodes keep running beside it.
func TestTVAcquisitionMigrationIsExpandOnly(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		if _, err := schemaVersions(engine); err != nil { // validates atlas.sum
			t.Fatalf("%s: %v", engine, err)
		}
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, file := range files {
			if strings.HasSuffix(file.Name(), tvAcquisitionMigration) {
				found = true
				if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err != nil {
					t.Errorf("%s: %v", engine, err)
				}
			}
		}
		if !found {
			t.Errorf("%s: missing the TV acquisition migration", engine)
		}
	}
}

func TestTVAcquisitionUpgradeKeepsMovieRowsAndJobs(t *testing.T) {
	eachTVAcquisitionEngine(t, testTVAcquisitionUpgrade)
}

func testTVAcquisitionUpgrade(t *testing.T, config DatabaseConfig) {
	ctx, state := t.Context(), t.TempDir()
	engine := dialect.SQLite
	if config.IsPostgres() {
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
	previous := ""
	for i, file := range files {
		if strings.HasSuffix(file.Name(), tvAcquisitionMigration) && i > 0 {
			previous = files[i-1].Version()
		}
	}
	if previous == "" {
		t.Fatal("missing the TV acquisition migration or its predecessors")
	}

	var db *sql.DB
	var closeOld func()
	if config.IsPostgres() {
		db, closeOld, err = config.OpenPostgresDB(ctx)
	} else {
		var old *storage.SQLite
		old, err = storage.Open(ctx, state)
		if err == nil {
			db, closeOld = old.DB, func() { _ = old.Close() }
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	closeOld = sync.OnceFunc(closeOld)
	defer closeOld()
	if err := migrateCatalogDialect(ctx, db, engine, previous); err != nil {
		t.Fatal(err)
	}
	if err := migrateTestRiver(ctx, db, config.IsPostgres()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "SELECT 1 FROM tv_downloads"); err == nil {
		t.Fatal("tv_downloads exists before its migration")
	}
	for _, statement := range []string{
		`INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (1, 'tmdb:7', 'Synthetic Movie', 2024, '1080p')`,
		`INSERT INTO searches (id, movie_id, state, releases, created_at)
			VALUES ('0190d3c0-0000-7000-8000-000000000010', 1, 'succeeded', '[]', '2026-12-20 10:00:00')`,
		`INSERT INTO downloads (id, movie_id, release_title, release_id, nzb_url, phase, detail, add_intent, client_id, version)
			VALUES ('0190d3c0-0000-7000-8000-000000000011', 1, 'Synthetic.Movie.2024', 'managed:idx:key', 'http://127.0.0.1/nzb', 'downloading', 'queue_observed', true, 'NZB-1', 4)`,
		`INSERT INTO media_files (id, movie_id, path, root_id, size_bytes, source)
			VALUES (3, 1, 'Synthetic Movie (2024)/movie.mkv', 'movies', 42, 'import')`,
		`INSERT INTO river_job (args, kind, max_attempts, queue, state)
			VALUES ('{"action":"observe","movieId":1,"target":"0190d3c0-0000-7000-8000-000000000011","owner":"fixture"}', 'first_live', 12, 'default', 'available')`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	// The movie root and profile let the legacy movie drop place the movie.
	now := time.Now().UTC()
	if _, err := db.ExecContext(ctx, Bind(config.IsPostgres(), `INSERT INTO root_folders (id, path, media_kind, marker, default_import, created_at)
		VALUES ('movies', '/fixtures/movies', 'movie', '8ffdae14-4da9-402b-b2ff-039dd87783af', ?, ?)`), true, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, Bind(config.IsPostgres(), `INSERT INTO quality_profiles (name, media_kind, items, cutoff, created_at, updated_at)
		VALUES ('Movies', 'movie', '[]', 'fixture', ?, ?)`), now, now); err != nil {
		t.Fatal(err)
	}
	tables := []string{"searches", "downloads", "river_job"}
	before := make(map[string][]string)
	for _, table := range tables {
		before[table] = dumpTestTable(t, db, table)
		if len(before[table]) != 2 { // the header and one row
			t.Fatalf("%s fixture = %v", table, before[table])
		}
	}
	// movie_item_ids rewrites the queued job's arguments, checked below.
	before["river_job"] = dumpTestColumns(t, db, "river_job",
		strings.Join(slices.DeleteFunc(strings.Split(before["river_job"][0], ","), func(c string) bool { return c == "args" }), ","))
	closeOld()

	upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	fixture, err := catalogrow.MonitoredMovie(ctx, upgraded.Catalog)
	if err != nil || fixture.Title != "Synthetic Movie" {
		t.Fatalf("movie after the upgrade = %+v, %v", fixture, err)
	}
	if files, err := catalogrow.MovieFilesOf(ctx, upgraded.Catalog, fixture.ID); err != nil || len(files) != 1 || files[0].Path != "Synthetic Movie (2024)/movie.mkv" {
		t.Errorf("movie files after the upgrade = %+v, %v", files, err)
	}
	for _, table := range tables {
		var after []string
		if table == "searches" || table == "downloads" {
			// movie_item_ids rewrote the movie reference to its item id.
			after = dumpMovieRefsAsAnchor(t, upgraded.State.DB, table, before[table][0], fixture.ID, 1)
		} else {
			after = dumpTestColumns(t, upgraded.State.DB, table, before[table][0])
		}
		if !slices.Equal(after, before[table]) {
			t.Errorf("%s changed:\n%v\nwant\n%v", table, after, before[table])
		}
	}
	var args []byte
	query := "SELECT json(args) FROM river_job"
	if config.IsPostgres() {
		query = "SELECT args FROM river_job"
	}
	if err := upgraded.State.DB.QueryRowContext(ctx, query).Scan(&args); err != nil {
		t.Fatal(err)
	}
	var job map[string]any
	if err := json.Unmarshal(args, &job); err != nil {
		t.Fatal(err)
	}
	if job["itemId"] != float64(fixture.ID) || job["movieId"] != nil || job["target"] != "0190d3c0-0000-7000-8000-000000000011" {
		t.Errorf("queued job args = %v, movie item %d", job, fixture.ID)
	}
	if rows := dumpTestTable(t, upgraded.State.DB, "tv_searches"); len(rows) != 1 {
		t.Errorf("tv_searches has rows after the upgrade: %v", rows)
	}
	if tableExists(t, upgraded.State.DB, config.IsPostgres(), "tv_downloads") {
		t.Error("tv_downloads exists after the upgrade")
	}
}

func migrateTestRiver(ctx context.Context, db *sql.DB, postgres bool) error {
	if postgres {
		migrator, err := rivermigrate.New(riverdatabasesql.New(db), nil)
		if err == nil {
			_, err = migrator.Migrate(ctx, rivermigrate.DirectionUp, nil)
		}
		return err
	}
	migrator, err := rivermigrate.New(riversqlite.New(db), nil)
	if err == nil {
		_, err = migrator.Migrate(ctx, rivermigrate.DirectionUp, nil)
	}
	return err
}

// dumpTestTable returns the column names followed by every row.
func dumpTestTable(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	return dumpTestSelect(t, db, "SELECT * FROM "+table+" ORDER BY id")
}

// dumpTestColumns dumps only the columns of an earlier dump's header, so a
// later expand-only migration that adds a column does not count as a change.
func dumpTestColumns(t *testing.T, db *sql.DB, table, header string) []string {
	t.Helper()
	columns := strings.Split(header, ",")
	for i, column := range columns {
		columns[i] = `"` + column + `"`
	}
	return dumpTestSelect(t, db, "SELECT "+strings.Join(columns, ", ")+" FROM "+table+" ORDER BY id")
}

// dumpMovieRefsAsAnchor dumps an earlier dump's columns after the movie item
// ids migration, showing item_id as the legacy movie id it replaced.
func dumpMovieRefsAsAnchor(t *testing.T, db *sql.DB, table, header string, itemID, movieID int64) []string {
	t.Helper()
	columns := strings.Split(header, ",")
	item := "item_id"
	if table == "downloads" {
		// A Download's item is its target's item (DLD-047).
		item = "(SELECT min(t.item_id) FROM download_targets t WHERE t.download_id = downloads.id)"
	}
	for i, column := range columns {
		switch {
		case column == "movie_id":
			columns[i] = fmt.Sprintf("CASE WHEN %s = %d THEN %d END AS movie_id", item, itemID, movieID)
		default:
			columns[i] = `"` + column + `"`
		}
	}
	return dumpTestSelect(t, db, "SELECT "+strings.Join(columns, ", ")+" FROM "+table+" ORDER BY id")
}

func dumpTestSelect(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	dump := []string{strings.Join(columns, ",")}
	for rows.Next() {
		values, targets := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			t.Fatal(err)
		}
		dump = append(dump, fmt.Sprintf("%#v", values))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return dump
}

const (
	tvAcquisitionIndexer = "0190d3c0-0000-7000-8000-0000000000aa"
	tvAcquisitionRoot    = "tv-acquisition-root"
)

type tvAcquisitionFixture struct {
	*Store
	first, second *ent.ItemSlot
}

func openTVAcquisition(t *testing.T, config DatabaseConfig) tvAcquisitionFixture {
	t.Helper()
	ctx := t.Context()
	db, err := OpenConfigured(ctx, t.TempDir(), config, BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return seedTVAcquisition(t, db)
}

// seedTVAcquisition adds a series with two monitored episodes.
func seedTVAcquisition(t *testing.T, db *Store) tvAcquisitionFixture {
	t.Helper()
	ctx := t.Context()
	var series *ent.Entity
	if err := db.Transact(ctx, func(tx *Tx) (err error) {
		series, err = storetest.SeedTVSeries(t, ctx, tx.Catalog, storetest.TVSeriesFixture())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const slotID = "tv-acquisition-hd"
	if err := db.Catalog.SlotDefinition.Create().SetID(slotID).SetName("TV Acquisition HD").
		SetMediaKind(slotdefinition.MediaKindTv).SetQualityFamily(slotdefinition.QualityFamilyVideo).
		SetScoreDomain("tv").SetDiscriminator("HD").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.RootFolder.Create().SetID(tvAcquisitionRoot).SetPath("/fixtures/acquisition-tv").
		SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).SetSlotDefinitionID(slotID).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	profile, err := db.Catalog.QualityProfile.Create().SetName("TV Acquisition HD").SetMediaKind(qualityprofile.MediaKindTv).
		SetItems([]model.QualityProfileItem{}).SetCutoff("fixture").Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slot := func(tvdbID int64) (row *ent.ItemSlot) {
		episode, err := db.TVEpisodeByTVDBID(ctx, tvdbID)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Transact(ctx, func(tx *Tx) error {
			// Upgrade tests seed schemas older than the intents table, so the
			// fixture records no Intent for the placement.
			row, err = storetest.SeedTVItemSlot(ctx, tx.Catalog, series.ID, episode.ID, profile.ID, tvAcquisitionRoot, slotID, "tvdb-900", false)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return row
	}
	return tvAcquisitionFixture{Store: db, first: slot(930), second: slot(931)}
}

// download creates a TV download row with its one target, bypassing the
// store's grab rules.
func (db tvAcquisitionFixture) download(t *testing.T, slot *ent.ItemSlot, key string) *ent.Download {
	t.Helper()
	ctx := t.Context()
	row := db.Catalog.Download.Create().SetID(uuid.NewString()).
		SetReleaseID("managed:" + tvAcquisitionIndexer + ":" + key).SetIndexerID(tvAcquisitionIndexer).
		SetReleaseTitle("The.Paper.Lighthouse.S01E01.1080p.WEB-DL").SetNzbURL("http://127.0.0.1/api?t=get&id=" + key).SaveX(ctx)
	db.Catalog.DownloadTarget.Create().SetDownloadID(row.ID).SetItemID(slot.ItemID).
		SetSlotDefinitionID(slot.SlotDefinitionID).SetItemSlotID(slot.ID).ExecX(ctx)
	return row
}

func wantConstraint(t *testing.T, name string, err error) {
	t.Helper()
	if !ent.IsConstraintError(err) {
		t.Errorf("%s: error = %v, want a constraint error", name, err)
	}
}

// wantRestricted does not inspect the error class: PostgreSQL 18 reports
// RESTRICT as SQLSTATE 23001, which ent does not call a constraint error.
func wantRestricted(t *testing.T, name string, err error, exists bool) {
	t.Helper()
	if err == nil || !exists {
		t.Errorf("%s: error = %v, row exists = %t; want an error and the row kept", name, err, exists)
	}
}

// One active TV download per slot, release provenance and the journal's
// completeness are store rules now (TestClaimTVGrab, TestRecordTVObservation);
// the shared downloads table keeps the references.
func TestTVDownloadReferences(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		// The indexer need not exist: history outlives a deleted indexer.
		row := db.download(t, db.first, "chosen")
		row = row.Update().SetPhase(download.PhaseImporting).SetAddIntent(true).SetRootFolderID(tvAcquisitionRoot).
			SetSourcePath("bonnyread-tv/x/a.mkv").SetLibraryPath("tvdb-900/Season 1/a.mkv").SetSha256(strings.Repeat("a", 64)).SaveX(ctx)
		// Moving the series elsewhere leaves the journaled destination alone.
		// root_folder_id is not a foreign key; root removal refuses a root
		// with journaled downloads (TestRootReferencedByJournaledDownload).
		db.Catalog.RootFolder.Create().SetID("tv-next-root").SetPath("/fixtures/next-tv").
			SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
		db.Catalog.TitleSlot.UpdateOneID(db.first.TitleSlotID).SetRootFolderID("tv-next-root").ExecX(ctx)
		row = db.Catalog.Download.GetX(ctx, row.ID)
		if row.RootFolderID == nil || *row.RootFolderID != tvAcquisitionRoot || row.IndexerID == nil || *row.IndexerID != tvAcquisitionIndexer {
			t.Fatalf("journal or provenance changed: %+v", row)
		}
		if slots, err := downloadrow.DownloadItemSlotIDs(ctx, db.Catalog, row.ID); err != nil || len(slots) != 1 || slots[0] != db.first.ID {
			t.Fatalf("download slots = %v, %v", slots, err)
		}

		search := db.Catalog.TVSearch.Create().SetID(uuid.NewString()).SetItemSlotID(db.first.ID).SaveX(ctx)
		if search.State != tvsearch.StateQueued || time.Since(search.CreatedAt) > time.Minute {
			t.Fatalf("search defaults: %+v", search)
		}
		err := db.Catalog.ItemSlot.DeleteOneID(db.first.ID).Exec(ctx)
		wantRestricted(t, "delete a slot with downloads", err, db.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(db.first.ID)).ExistX(ctx))
		// Searches are transient and go with their slot.
		db.Catalog.TVSearch.Create().SetID(uuid.NewString()).SetItemSlotID(db.second.ID).ExecX(ctx)
		db.Catalog.ItemSlot.DeleteOneID(db.second.ID).ExecX(ctx)
		if count := db.Catalog.TVSearch.Query().CountX(ctx); count != 1 {
			t.Fatalf("searches after deleting a slot = %d, want 1", count)
		}
	})
}
