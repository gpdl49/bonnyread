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

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/storage"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrab"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrabtarget"
	"github.com/gpdl49/bonnyread/internal/store/model"
	"github.com/gpdl49/bonnyread/internal/store/storetest"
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

func (db tvAcquisitionFixture) claimPack(ctx context.Context, release model.Release) (*ent.TVPackGrab, error) {
	var row *ent.TVPackGrab
	err := db.Transact(ctx, func(tx *Tx) error {
		var err error
		row, err = tx.ClaimTVPackGrab(ctx, 42, time.Now().UTC(), "synthetic", release)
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
			if len(row.Edges.Targets) != 2 || row.Edges.Targets[1].Gain {
				t.Error("non-gaining payload slot missing from reservation")
			}
			return sentinel
		})
		if !errors.Is(abort, sentinel) || db.Catalog.TVPackGrab.Query().ExistX(ctx) || db.Catalog.TVPackGrabTarget.Query().ExistX(ctx) ||
			db.Catalog.ItemSlot.GetX(ctx, db.first.ID).Version != db.first.Version || db.Catalog.ItemSlot.GetX(ctx, db.second.ID).Version != db.second.Version {
			t.Fatalf("aborted reservation left state behind: %v", abort)
		}

		single, _, err := db.claimGrab(ctx, db.second.ID, tvTestRelease("single-first"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.claimPack(ctx, pack); !errors.Is(err, ErrTVSlotBusy) {
			t.Fatalf("single on non-gain slot did not exclude pack: %v", err)
		}
		if db.Catalog.TVPackGrab.Query().ExistX(ctx) || db.Catalog.TVPackGrabTarget.Query().ExistX(ctx) {
			t.Fatal("conflicting reservation left state behind")
		}
		db.Catalog.TVDownload.DeleteOneID(single.ID).ExecX(ctx)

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
			_, _, outcomes[2] = db.claimGrab(ctx, db.second.ID, tvTestRelease("single-racer"))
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
			if db.Catalog.TVPackGrabTarget.Query().ExistX(ctx) {
				t.Fatal("single winner left pack targets")
			}
			db.Catalog.TVDownload.Delete().ExecX(ctx)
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
		for _, slot := range []*ent.ItemSlot{db.first, db.second} {
			if _, _, err := db.claimGrab(ctx, slot.ID, tvTestRelease("after-pack")); !errors.Is(err, ErrTVSlotBusy) {
				t.Fatalf("pack did not exclude single on slot %d: %v", slot.ID, err)
			}
			if got := db.Catalog.ItemSlot.GetX(ctx, slot.ID).Version; got != slot.Version+1 {
				t.Fatalf("slot %d version = %d, want %d", slot.ID, got, slot.Version+1)
			}
		}
		if db.Catalog.TVPackGrab.Query().CountX(ctx) != 1 || db.Catalog.TVPackGrabTarget.Query().CountX(ctx) != 2 {
			t.Fatal("winner did not persist exactly one complete reservation")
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
		fixture.download(fixture.second, "pre-pack-active").ExecX(ctx)
		before := dumpTestTable(t, db, "tv_downloads")
		if err := migrateCatalogDialect(ctx, db, engine, last.Version()); err != nil {
			t.Fatal(err)
		}
		if after := dumpTestTable(t, db, "tv_downloads"); len(before) != 2 || !slices.Equal(before, after) {
			t.Fatal("pack migration changed active single downloads")
		}
		if fixture.Catalog.TVPackGrab.Query().ExistX(ctx) || fixture.Catalog.TVPackGrabTarget.Query().ExistX(ctx) {
			t.Fatal("pack migration created reservations")
		}
		if _, err := fixture.claimPack(ctx, fixture.packRelease(t, "after-upgrade")); !errors.Is(err, ErrTVSlotBusy) {
			t.Fatalf("pack ignored a pre-upgrade single: %v", err)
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
		fixture.Catalog.TVPackGrabTarget.Create().SetGrabID("legacy-pack").SetItemSlotID(fixture.first.ID).
			SetEpisode(1).SetGain(true).ExecX(ctx)
		claims := dumpTestTable(t, db, "tv_pack_grab_targets")
		if err := migrateCatalogDialect(ctx, db, engine, files[packIndex+1].Version()); err != nil {
			t.Fatal(err)
		}
		legacy := fixture.Catalog.TVPackGrab.GetX(ctx, "legacy-pack")
		if legacy.Phase != tvpackgrab.PhasePrepared || legacy.AddIntent || legacy.Version != 1 || legacy.OfferSnapshot != nil ||
			legacy.NzbURL != pack.NZBURL || !slices.Equal(claims, dumpTestTable(t, db, "tv_pack_grab_targets")) {
			t.Fatal("submission migration lost or enabled an existing claim")
		}

		journalIndex := slices.IndexFunc(files, func(file migrate.File) bool {
			return strings.HasSuffix(file.Name(), "_tv_pack_placements.sql")
		})
		if journalIndex <= packIndex+1 {
			t.Fatal("missing pack journal migration")
		}
		// Upgrade a populated #127 reservation and its active claims.
		legacy.Update().SetPhase(tvpackgrab.PhasePayloadReady).SetAddIntent(true).SetClientID("fixture-client").ExecX(ctx)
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
			fixture.Catalog.TVPackPlacement.Query().ExistX(ctx) {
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
		row = db.Catalog.TVPackGrab.UpdateOneID(row.ID).SetAddIntent(true).AddVersion(1).
			SetPhase(tvpackgrab.PhaseDuplicateHeld).SetDetail("synthetic-private-detail").
			SetClientID("synthetic-client-id").SetHeldClientID("synthetic-held-id").SaveX(ctx)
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
			got := target.Catalog.TVPackGrab.Query().WithTargets(func(q *ent.TVPackGrabTargetQuery) {
				q.Order(tvpackgrabtarget.ByEpisode())
			}).OnlyX(ctx)
			if sanitised {
				if got.NzbURL != "" || got.OfferSnapshot != nil || got.Detail != "credentials_removed" ||
					got.ClientID != "" || got.HeldClientID != "" {
					t.Fatal("sanitised backup retained pack submission data")
				}
			} else if got.NzbURL != row.NzbURL || got.OfferSnapshot == nil || got.OfferSnapshot.Seeders != release.TVPack.Seeders ||
				got.Detail != row.Detail || got.ClientID != row.ClientID || got.HeldClientID != row.HeldClientID {
				t.Fatal("full backup lost reconciliation data")
			}
			if got.ID != row.ID || got.ReleaseID != row.ReleaseID || got.RootFolderID != row.RootFolderID ||
				!got.AddIntent || got.Phase != row.Phase || got.Version != row.Version || len(got.Edges.Targets) != 2 || !got.Edges.Targets[0].Gain || got.Edges.Targets[1].Gain ||
				got.Edges.Targets[1].ItemSlotID != db.second.ID {
				t.Fatal("logical round trip changed the pack reservation")
			}
			restored := tvAcquisitionFixture{Store: target}
			if _, _, err := restored.claimGrab(ctx, db.second.ID, tvTestRelease("after-restore")); !errors.Is(err, ErrTVSlotBusy) {
				t.Fatalf("restored reservation failed to exclude singles: %v", err)
			}
		}
	})
}
