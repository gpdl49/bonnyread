package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

// A grab of the release a submitting or downloading Download of the same
// Title already fetches attaches targets to it (EVL-091, ACQ-133); in a later
// phase there is nothing to attach to, so the caller creates a new grab.
func TestAttachDownloadTargets(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		release := tvTestRelease("shared")
		row, created, err := db.claimGrab(ctx, db.first.ID, release)
		if err != nil || !created {
			t.Fatalf("claim = %v, %t", err, created)
		}
		attach := func(slots ...int64) (got *ent.Download, added []*ent.DownloadTarget, err error) {
			err = db.Transact(ctx, func(tx *store.Tx) error {
				got, added, err = downloadrow.AttachDownloadTargets(ctx, tx.Catalog, release.ID, slots...)
				return err
			})
			return got, added, err
		}
		before := db.Catalog.ItemSlot.GetX(ctx, db.second.ID).Version
		got, added, err := attach(db.second.ID)
		if err != nil || got == nil || got.ID != row.ID || len(added) != 1 || added[0].ItemSlotID != db.second.ID ||
			added[0].ItemID != db.second.ItemID || added[0].Outcome != downloadtarget.OutcomePending {
			t.Fatalf("attach = %+v, %+v, %v", got, added, err)
		}
		if after := db.Catalog.ItemSlot.GetX(ctx, db.second.ID).Version; after != before+1 {
			t.Errorf("attached slot version = %d, want %d", after, before+1)
		}
		if slots, err := downloadrow.DownloadItemSlotIDs(ctx, db.Catalog, row.ID); err != nil || len(slots) != 2 {
			t.Fatalf("download slots = %v, %v", slots, err)
		}
		// Both slots now have the same InFlight incumbent (EVL-061).
		if n := db.Catalog.DownloadTarget.Query().Where(downloadrow.InFlightTargets(db.first.ID, db.second.ID)).CountX(ctx); n != 2 {
			t.Errorf("in-flight targets = %d, want 2", n)
		}
		// Attaching again adds nothing.
		if got, added, err := attach(db.second.ID); err != nil || got == nil || len(added) != 0 {
			t.Errorf("repeat attach = %+v, %+v, %v", got, added, err)
		}

		db.Catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseDownloading).SetAddIntent(true).ExecX(ctx)
		if got, _, err := attach(db.second.ID); err != nil || got == nil {
			t.Errorf("attach while downloading = %+v, %v", got, err)
		}
		// import_blocked is in flight but no longer attachable.
		db.Catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseImportBlocked).ExecX(ctx)
		if got, _, err := attach(db.second.ID); err != nil || got != nil {
			t.Errorf("attach while import_blocked = %+v, %v", got, err)
		}
		if n := db.Catalog.DownloadTarget.Query().Where(downloadrow.InFlightTargets(db.first.ID)).CountX(ctx); n != 1 {
			t.Errorf("import_blocked in-flight targets = %d, want 1", n)
		}
		db.Catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseFailed).ExecX(ctx)
		if n := db.Catalog.DownloadTarget.Query().Where(downloadrow.InFlightTargets(db.first.ID, db.second.ID)).CountX(ctx); n != 0 {
			t.Errorf("failed download still in flight: %d", n)
		}
		if _, _, err := attach(); !errors.Is(err, downloadrow.ErrDownloadTargetsMissing) {
			t.Errorf("attach without slots: %v", err)
		}
	})
}

// A TV grab of a release that a fetching Download of the series already
// fetches attaches the slot to it, but only when the slot is free; the
// Download's first target stays the slot it was grabbed for (EVL-091).
func TestAttachTVGrab(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		shared, other := tvTestRelease("shared"), tvTestRelease("other")
		attach := func(slot int64, releaseID string) (got *ent.Download, err error) {
			err = db.Transact(ctx, func(tx *store.Tx) error {
				got, err = AttachTVGrab(ctx, tx, slot, releaseID)
				return err
			})
			return got, err
		}
		if got, err := attach(db.second.ID, shared.ID); err != nil || got != nil {
			t.Fatalf("attach without a download = %+v, %v", got, err)
		}
		row, created, err := db.claimGrab(ctx, db.first.ID, shared)
		if err != nil || !created {
			t.Fatalf("claim shared = %v, %t", err, created)
		}
		busy, created, err := db.claimGrab(ctx, db.second.ID, other)
		if err != nil || !created {
			t.Fatalf("claim other = %v, %t", err, created)
		}
		if _, err := attach(db.second.ID, shared.ID); !errors.Is(err, store.ErrTVSlotBusy) {
			t.Fatalf("attach to a busy slot: %v", err)
		}
		db.Catalog.Download.UpdateOneID(busy.ID).SetPhase(download.PhaseFailed).ExecX(ctx)
		got, err := attach(db.second.ID, shared.ID)
		if err != nil || got == nil || got.ID != row.ID {
			t.Fatalf("attach = %+v, %v", got, err)
		}
		if slot, err := downloadrow.DownloadItemSlot(ctx, db.Catalog, row.ID); err != nil || slot != db.first.ID {
			t.Errorf("grabbed slot = %d, %v; want %d", slot, err, db.first.ID)
		}
		if got, err := attach(db.second.ID, shared.ID); err != nil || got != nil {
			t.Errorf("repeat attach = %+v, %v", got, err)
		}
		// The repeated grab is the active selection, not a second Download.
		if again, created, err := db.claimGrab(ctx, db.second.ID, shared); err != nil || created || again.ID != row.ID {
			t.Errorf("claim after attach = %+v, %t, %v", again, created, err)
		}
		if n := db.Catalog.Download.Query().Where(download.ReleaseIDEQ(shared.ID)).CountX(ctx); n != 1 {
			t.Errorf("downloads of the shared release = %d, want 1", n)
		}
		// Extracting still attaches (OPN-116); importing does not.
		db.Catalog.DownloadTarget.Delete().Where(downloadtarget.DownloadIDEQ(row.ID), downloadtarget.ItemSlotIDEQ(db.second.ID)).ExecX(ctx)
		db.Catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseDownloading).ExecX(ctx)
		db.Catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseExtracting).ExecX(ctx)
		if got, err := attach(db.second.ID, shared.ID); err != nil || got == nil {
			t.Errorf("attach while extracting = %+v, %v", got, err)
		}
		db.Catalog.DownloadTarget.Delete().Where(downloadtarget.DownloadIDEQ(row.ID), downloadtarget.ItemSlotIDEQ(db.second.ID)).ExecX(ctx)
		db.Catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseImporting).ExecX(ctx)
		if got, err := attach(db.second.ID, shared.ID); err != nil || got != nil {
			t.Errorf("attach while importing = %+v, %v", got, err)
		}
	})
}
