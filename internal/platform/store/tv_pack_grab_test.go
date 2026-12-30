package store

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func (db tvAcquisitionFixture) packRelease(t *testing.T, key string) model.Release {
	t.Helper()
	ctx := t.Context()
	item := db.Catalog.Item.GetX(ctx, db.first.ItemID)
	placement := db.Catalog.TitleSlot.GetX(ctx, db.first.TitleSlotID)
	release := tvTestRelease(key)
	release.TVPack = &model.TVPackOffer{
		TitleSlotID: placement.ID, SeasonID: *item.ContainerID, RootID: placement.RootFolderID, Path: placement.Path,
		FullSeason: true, Targets: []model.TVPackTarget{
			{ItemSlotID: db.first.ID, Episode: 1, Gain: true},
			{ItemSlotID: db.second.ID, Episode: 2, Gain: false},
		},
	}
	return release
}

func TestTVPackGrabMigrationUpgrade(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		engine := dialect.SQLite
		var db *sql.DB
		var closeDB func()
		var err error
		if config.IsPostgres() {
			engine = dialect.Postgres
			db, closeDB, err = config.OpenPostgresDB(ctx)
		} else {
			var old *storage.SQLite
			old, err = storage.Open(ctx, state)
			if err == nil {
				db, closeDB = old.DB, func() { _ = old.Close() }
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		defer closeDB()
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		packIndex := slices.IndexFunc(files, func(file migrate.File) bool {
			return strings.HasSuffix(file.Name(), "_tv_pack_grabs.sql")
		})
		if packIndex <= 0 {
			t.Fatal("missing pack migration or its predecessor")
		}
		last, previous := files[packIndex], files[packIndex-1]

		if err := LintCatalogMigration(last.Name(), last.Bytes(), false); err != nil {
			t.Fatal(err)
		}
		if err := migrateCatalogDialect(ctx, db, engine, previous.Version()); err != nil {
			t.Fatal(err)
		}
		// Seed a real active single with the old schema, using its existing
		// writable catalog connection.
		old := &Store{Catalog: ent.NewClient(ent.Driver(entsql.OpenDB(engine, db))), State: &State{DB: db}}
		if config.IsPostgres() {
			old.postgres, err = pgxpool.New(ctx, config.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer old.postgres.Close()
		}

		// These steps stop long before the migration that adds these columns.
		storetest.AddLaterItemSlotColumns(t, db)
		fixture := seedTVAcquisition(t, old)
		insertLegacyTVActive(t, db, engine == dialect.Postgres, fixture.second.ID, "pre-pack-active")
		before := dumpTestTable(t, db, "tv_downloads")
		if err := migrateCatalogDialect(ctx, db, engine, last.Version()); err != nil {
			t.Fatal(err)
		}
		if after := dumpTestTable(t, db, "tv_downloads"); len(before) != 2 || !slices.Equal(before, after) {
			t.Fatal("pack migration changed active single downloads")
		}
		// Select one column: a cached SELECT * would outlive later ALTERs.
		if len(dumpTestSelect(t, db, "SELECT id FROM tv_pack_grabs")) > 1 || len(dumpTestSelect(t, db, "SELECT id FROM tv_pack_grab_targets")) > 1 {
			t.Fatal("pack migration created reservations")
		}
		// Insert a reservation in the pre-worker schema using precisely its old
		// columns. The submission migration must keep the existing claim.
		pack := fixture.packRelease(t, "legacy-pack")
		o := pack.TVPack
		_, err = db.ExecContext(ctx, Bind(config.IsPostgres(), `
			INSERT INTO tv_pack_grabs
			(id, created_at, search_job_id, search_created_at, requester_id, placement_path, release_id, indexer_id,
			 release_title, release_size_bytes, nzb_url, full_season, title_slot_id, season_id, root_folder_id)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			"legacy-pack", time.Now().UTC(), 43, time.Now().UTC(), "synthetic", o.Path, pack.ID, "indexer",
			pack.Title, pack.SizeBytes, pack.NZBURL, true, o.TitleSlotID, o.SeasonID, o.RootID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, Bind(config.IsPostgres(), `INSERT INTO tv_pack_grab_targets (grab_id, item_slot_id, episode, gain)
			VALUES ('legacy-pack', ?, 1, ?)`), fixture.first.ID, true); err != nil {
			t.Fatal(err)
		}
		claims := dumpTestTable(t, db, "tv_pack_grab_targets")
		if err := migrateCatalogDialect(ctx, db, engine, files[packIndex+1].Version()); err != nil {
			t.Fatal(err)
		}
		var phase, nzbURL string
		var intent, snapshot bool
		var version int64
		if err := db.QueryRowContext(ctx, `SELECT phase, add_intent, version, offer_snapshot IS NOT NULL, nzb_url FROM tv_pack_grabs WHERE id = 'legacy-pack'`).
			Scan(&phase, &intent, &version, &snapshot, &nzbURL); err != nil {
			t.Fatal(err)
		}
		if phase != "prepared" || intent || version != 1 || snapshot ||
			nzbURL != pack.NZBURL || !slices.Equal(claims, dumpTestTable(t, db, "tv_pack_grab_targets")) {
			t.Fatal("submission migration lost or enabled an existing claim")
		}

		journalIndex := slices.IndexFunc(files, func(file migrate.File) bool {
			return strings.HasSuffix(file.Name(), "_tv_pack_placements.sql")
		})
		if journalIndex <= packIndex+1 {
			t.Fatal("missing pack journal migration")
		}
		// Upgrade a populated #127 reservation and its active claims.
		if _, err := db.ExecContext(ctx, Bind(config.IsPostgres(), `UPDATE tv_pack_grabs SET phase = 'payload_ready', add_intent = ?, client_id = 'fixture-client', version = version + 1 WHERE id = 'legacy-pack'`), true); err != nil {
			t.Fatal(err)
		}
		grabs := dumpTestTable(t, db, "tv_pack_grabs")
		journal := files[journalIndex]
		if err := LintCatalogMigration(journal.Name(), journal.Bytes(), false); err != nil {
			t.Fatal(err)
		}
		if err := migrateCatalogDialect(ctx, db, engine, journal.Version()); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(grabs, dumpTestTable(t, db, "tv_pack_grabs")) ||
			!slices.Equal(claims, dumpTestTable(t, db, "tv_pack_grab_targets")) ||
			len(dumpTestSelect(t, db, "SELECT id FROM tv_pack_placements")) > 1 {
			t.Fatal("journal migration changed existing reservations or claims")
		}

	})
}

func tvTestRelease(key string) model.Release {
	return model.Release{Protocol: model.ProtocolUsenet, ID: "managed:" + tvAcquisitionIndexer + ":" + key,
		Title: "The.Paper.Lighthouse.S01E01.1080p.WEB-DL", NZBURL: "http://127.0.0.1/api?t=get&id=" + key, SizeBytes: 1234, Accepted: true}
}
