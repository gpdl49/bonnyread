package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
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
	err := db.Transact(ctx, func(tx *store.Tx) error {
		var err error
		row, err = ClaimTVPackGrab(ctx, tx, 42, time.Now().UTC(), "synthetic", release)
		return err
	})
	return row, err
}

// A pack's claims are its gain targets (D30): the pack and an episode grab
// of a gain slot exclude each other, while a covered slot that gains nothing
// is not claimed.
func (db tvAcquisitionFixture) attachGrab(ctx context.Context, slot int64, releaseID string) (row *ent.Download, err error) {
	err = db.Transact(ctx, func(tx *store.Tx) error {
		row, err = AttachTVGrab(ctx, tx, slot, releaseID)
		return err
	})
	return row, err
}

func TestTVPackGrabExclusionAndRollback(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx, db := t.Context(), openTVAcquisition(t, config)
		sentinel := errors.New("abort after reservation")
		pack := db.packRelease(t, "pack-a")
		abort := db.Transact(ctx, func(tx *store.Tx) error {
			row, err := ClaimTVPackGrab(ctx, tx, 42, time.Now().UTC(), "synthetic", pack)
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
		if _, err := db.claimPack(ctx, pack); !errors.Is(err, store.ErrTVSlotBusy) {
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
			case errors.Is(err, store.ErrTVSlotBusy):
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
			if !(outcomes[0] == nil && errors.Is(outcomes[1], store.ErrTVSlotBusy) ||
				outcomes[1] == nil && errors.Is(outcomes[0], store.ErrTVSlotBusy)) {
				t.Fatalf("overlapping pack claims: %v and %v", outcomes[0], outcomes[1])
			}
		}
		if _, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("after-pack")); !errors.Is(err, store.ErrTVSlotBusy) {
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
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			return downloadrow.TransitionDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, download.PhaseFailed, "user_failed")
		}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := db.claimGrab(ctx, db.first.ID, tvTestRelease("after-failed-pack")); err != nil {
			t.Fatalf("failed pack still claims its slot: %v", err)
		}
	})
}

func TestTVPackGrabLogicalBackup(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx, db := t.Context(), openTVAcquisition(t, config)
		release := db.packRelease(t, "backup")
		release.NZBURL = "https://example.invalid/nzb?id=synthetic-private-value"
		release.TVPack.Seeders = "synthetic-private-offer"
		row, err := db.claimPack(ctx, release)
		if err != nil {
			t.Fatal(err)
		}
		err = db.Transact(ctx, func(tx *store.Tx) error {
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
			targetConfig := store.DatabaseConfig{}
			if config.IsPostgres() {
				targetConfig = store.PostgreSQL(storetest.PostgresDSN(t))
			}
			target, err := store.OpenConfigured(ctx, t.TempDir(), targetConfig, store.BackupOptions{})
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
			got, err := downloadrow.ReadTVPack(ctx, target.Catalog, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			pack := got.Edges.TvPack
			if sanitised {
				// A sanitised restore is never resumed (store.CheckTVDownloadResumable).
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
			if _, _, err := restored.claimGrab(ctx, db.first.ID, tvTestRelease("after-restore")); !errors.Is(err, store.ErrTVSlotBusy) {
				t.Fatalf("restored reservation failed to exclude singles: %v", err)
			}
		}
	})
}

func TestTVPackClaimRefusesCoveredGain(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx, db := t.Context(), openTVAcquisition(t, config)
		release := db.packRelease(t, "covered-gain")
		offer := release.TVPack
		file := db.Catalog.CatalogFile.Create().SetTitleSlotID(offer.TitleSlotID).SetRootFolderID(offer.RootID).
			SetPath("Season 01/Existing episode.mkv").SetSizeBytes(1024).SaveX(ctx)
		db.Catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(db.first.ID).ExecX(ctx)
		// The file link is authoritative even before coverage is refreshed.
		if _, err := db.claimPack(ctx, release); !errors.Is(err, ErrTVPackFilesChanged) {
			t.Fatalf("covered gain claim: %v", err)
		}
		if db.Catalog.Download.Query().ExistX(ctx) {
			t.Fatal("covered gain was reserved")
		}
		offer.Targets[0].Gain = false
		offer.Targets[1].Gain = true
		row, err := db.claimPack(ctx, release)
		if err != nil || len(row.Edges.Targets) != 1 || row.Edges.Targets[0].ItemSlotID != db.second.ID {
			t.Fatalf("missing-only gain claim: %v, %v", row, err)
		}
	})
}
