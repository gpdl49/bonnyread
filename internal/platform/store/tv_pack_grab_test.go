package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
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

func (db tvAcquisitionFixture) claimPack(ctx context.Context, release model.Release) (*ent.Download, error) {
	var row *ent.Download
	err := db.Transact(ctx, func(tx *Tx) error {
		var err error
		row, err = tx.ClaimTVPackGrab(ctx, 42, time.Now().UTC(), "synthetic", release)
		return err
	})
	return row, err
}

// A pack's claims are its gain targets (D30): the pack and an episode grab
// of a gain slot exclude each other, while a covered slot that gains nothing
// is not claimed.
func (db tvAcquisitionFixture) attachGrab(ctx context.Context, slot int64, releaseID string) (row *ent.Download, err error) {
	err = db.Transact(ctx, func(tx *Tx) error {
		row, err = tx.AttachTVGrab(ctx, slot, releaseID)
		return err
	})
	return row, err
}

func TestTVPackGrabExclusionAndRollback(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, db := t.Context(), openTVAcquisition(t, config)
		sentinel := errors.New("abort after reservation")
		pack := db.packRelease(t, "pack-a")
		abort := db.Transact(ctx, func(tx *Tx) error {
			row, err := tx.ClaimTVPackGrab(ctx, 42, time.Now().UTC(), "synthetic", pack)
			if err != nil {
				return err
			}
			if len(row.Edges.Targets) != 1 || row.Edges.Targets[0].ItemSlotID != db.first.ID || row.Edges.TvPack == nil ||
				row.Phase != download.PhaseSubmitting || row.Detail != "" {
				t.Errorf("pack Download = %+v, targets %+v", row, row.Edges.Targets)
			}
			return sentinel
		})
		if !errors.Is(abort, sentinel) || db.Catalog.Download.Query().ExistX(ctx) || db.Catalog.TVPackDownload.Query().ExistX(ctx) ||
			db.Catalog.ItemSlot.GetX(ctx, db.first.ID).Version != db.first.Version || db.Catalog.ItemSlot.GetX(ctx, db.second.ID).Version != db.second.Version {
			t.Fatalf("aborted reservation left state behind: %v", abort)
		}

		single, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("single-first"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.claimPack(ctx, pack); !errors.Is(err, ErrTVSlotBusy) {
			t.Fatalf("single on gain slot did not exclude pack: %v", err)
		}
		if db.Catalog.TVPackDownload.Query().ExistX(ctx) || db.Catalog.Download.Query().CountX(ctx) != 1 {
			t.Fatal("conflicting reservation left state behind")
		}
		db.Catalog.Download.DeleteOneID(single.ID).ExecX(ctx)

		alternatives := []model.Release{pack, db.packRelease(t, "pack-b")}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var outcomes [3]error
		for i, release := range alternatives {
			wg.Go(func() {
				<-start
				_, outcomes[i] = db.claimPack(ctx, release)
			})
		}
		wg.Go(func() {
			<-start
			_, _, outcomes[2] = db.claimGrab(ctx, db.first.ID, tvTestRelease("single-racer"))
		})
		close(start)
		wg.Wait()
		var wins int
		for _, err := range outcomes {
			switch {
			case err == nil:
				wins++
			case errors.Is(err, ErrTVSlotBusy):
			default:
				t.Fatal(err)
			}
		}
		if wins != 1 {
			t.Fatalf("concurrent claims have %d winners", wins)
		}
		if outcomes[2] == nil {
			if db.Catalog.TVPackDownload.Query().ExistX(ctx) {
				t.Fatal("single winner left a pack")
			}
			db.Catalog.Download.Delete().ExecX(ctx)
			start = make(chan struct{})
			for i, release := range alternatives {
				wg.Go(func() {
					<-start
					_, outcomes[i] = db.claimPack(ctx, release)
				})
			}
			close(start)
			wg.Wait()
			if !(outcomes[0] == nil && errors.Is(outcomes[1], ErrTVSlotBusy) ||
				outcomes[1] == nil && errors.Is(outcomes[0], ErrTVSlotBusy)) {
				t.Fatalf("overlapping pack claims: %v and %v", outcomes[0], outcomes[1])
			}
		}
		if _, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("after-pack")); !errors.Is(err, ErrTVSlotBusy) {
			t.Fatalf("pack did not exclude single on its gain slot: %v", err)
		}
		// Every committed grab bumps its slots (EVL-093), single or pack.
		for _, slot := range []*ent.ItemSlot{db.first, db.second} {
			if got := db.Catalog.ItemSlot.GetX(ctx, slot.ID).Version; got <= slot.Version {
				t.Fatalf("slot %d version = %d, want above %d", slot.ID, got, slot.Version)
			}
		}
		if db.Catalog.TVPackDownload.Query().CountX(ctx) != 1 || db.Catalog.DownloadTarget.Query().CountX(ctx) != 1 {
			t.Fatal("winner did not persist exactly one pack with its gain target")
		}
		// An episode grab of the pack's own release does not join the pack.
		won := db.Catalog.TVPackDownload.Query().OnlyX(ctx)
		if attached, err := db.attachGrab(ctx, db.second.ID, won.ReleaseID); err != nil || attached != nil {
			t.Fatalf("episode grab attached to a pack: %v, %v", attached, err)
		}
		// The covered slot that gains nothing is not claimed (D30).
		if _, _, err := db.claimGrab(ctx, db.second.ID, tvTestRelease("non-gain")); err != nil {
			t.Fatalf("pack claimed its non-gain slot: %v", err)
		}
		// A failed pack no longer holds its claims (EVL-061).
		row := db.Catalog.Download.GetX(ctx, won.DownloadID)
		if err := db.Transact(ctx, func(tx *Tx) error {
			return downloadrow.TransitionDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, download.PhaseFailed, "user_failed")
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("after-failed-pack")); err != nil {
			t.Fatalf("failed pack still claims its slot: %v", err)
		}
	})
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
		addLaterItemSlotColumns(t, db)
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

func TestTVPackGrabLogicalBackup(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, db := t.Context(), openTVAcquisition(t, config)
		release := db.packRelease(t, "backup")
		release.NZBURL = "https://example.invalid/nzb?id=synthetic-private-value"
		release.TVPack.Seeders = "synthetic-private-offer"
		row, err := db.claimPack(ctx, release)
		if err != nil {
			t.Fatal(err)
		}
		err = db.Transact(ctx, func(tx *Tx) error {
			row, err = downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, download.PhaseDuplicateHeld, func(update *ent.DownloadUpdateOne) {
				update.SetAddIntent(true).SetDetail("synthetic-private-detail").
					SetClientID("synthetic-client-id").SetHeldClientID("synthetic-held-id")
			})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		engine := backup.DialectSQLite
		if config.IsPostgres() {
			engine = backup.DialectPostgres
		}
		version, err := backup.CurrentSchemaVersion(ctx, db.State.DB)
		if err != nil {
			t.Fatal(err)
		}
		for _, sanitised := range []bool{false, true} {
			options := backup.LogicalOptions{Meta: backup.Meta{AppVersion: "test", Node: "test", SchemaVersion: version, CreatedAt: time.Now().UTC()},
				Dialect: engine, Sanitised: sanitised, ConfirmSanitised: sanitised}
			path := filepath.Join(t.TempDir(), "pack.tar.zst")
			if _, err := backup.ExportLogical(ctx, db.State.DB, path, options); err != nil {
				t.Fatal(err)
			}
			targetConfig := DatabaseConfig{}
			if config.IsPostgres() {
				targetConfig = PostgreSQL(storetest.PostgresDSN(t))
			}
			target, err := OpenConfigured(ctx, t.TempDir(), targetConfig, BackupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			file, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = backup.ImportLogical(ctx, target.State.DB, file, options)
			_ = file.Close()
			if err != nil {
				t.Fatal(err)
			}
			got, err := ReadTVPack(ctx, target.Catalog, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			pack := got.Edges.TvPack
			if sanitised {
				// A sanitised restore is never resumed (CheckTVDownloadResumable).
				if got.NzbURL != "" || pack.OfferSnapshot != nil || got.Detail != "credentials_removed" {
					t.Fatal("sanitised backup retained pack submission data")
				}
			} else if got.NzbURL != row.NzbURL || pack.OfferSnapshot == nil || pack.OfferSnapshot.Seeders != release.TVPack.Seeders ||
				got.Detail != row.Detail || got.ClientID != row.ClientID || got.HeldClientID != row.HeldClientID {
				t.Fatal("full backup lost reconciliation data")
			}
			if got.ID != row.ID || got.ReleaseID != row.ReleaseID || pack.RootFolderID != release.TVPack.RootID ||
				!got.AddIntent || got.Phase != row.Phase || got.Version != row.Version || len(got.Edges.Targets) != 1 ||
				got.Edges.Targets[0].ItemSlotID != db.first.ID {
				t.Fatal("logical round trip changed the pack reservation")
			}
			restored := tvAcquisitionFixture{Store: target}
			if _, _, err := restored.claimGrab(ctx, db.first.ID, tvTestRelease("after-restore")); !errors.Is(err, ErrTVSlotBusy) {
				t.Fatalf("restored reservation failed to exclude singles: %v", err)
			}
		}
	})
}
