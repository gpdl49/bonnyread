package store

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/downloadtarget"
)

// A grab of the release a submitting or downloading Download of the same
// Title already fetches attaches targets to it (EVL-091, ACQ-133); in a later
// phase there is nothing to attach to, so the caller creates a new grab.
func TestAttachDownloadTargets(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		db, ctx := openTVAcquisition(t, config), t.Context()
		release := tvTestRelease("shared")
		row, created, err := db.claimGrab(ctx, db.first.ID, release)
		if err != nil || !created {
			t.Fatalf("claim = %v, %t", err, created)
		}
		attach := func(slots ...int64) (got *ent.Download, added []*ent.DownloadTarget, err error) {
			err = db.Transact(ctx, func(tx *Tx) error {
				got, added, err = tx.AttachDownloadTargets(ctx, release.ID, slots...)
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
		if slots, err := DownloadItemSlotIDs(ctx, db.Catalog, row.ID); err != nil || len(slots) != 2 {
			t.Fatalf("download slots = %v, %v", slots, err)
		}
		// Both slots now have the same InFlight incumbent (EVL-061).
		if n := db.Catalog.DownloadTarget.Query().Where(InFlightTargets(db.first.ID, db.second.ID)).CountX(ctx); n != 2 {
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
		if n := db.Catalog.DownloadTarget.Query().Where(InFlightTargets(db.first.ID)).CountX(ctx); n != 1 {
			t.Errorf("import_blocked in-flight targets = %d, want 1", n)
		}
		db.Catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseFailed).ExecX(ctx)
		if n := db.Catalog.DownloadTarget.Query().Where(InFlightTargets(db.first.ID, db.second.ID)).CountX(ctx); n != 0 {
			t.Errorf("failed download still in flight: %d", n)
		}
		if _, _, err := attach(); !errors.Is(err, ErrDownloadTargetsMissing) {
			t.Errorf("attach without slots: %v", err)
		}
	})
}
