package app

import (
	"errors"
	"testing"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"
	store "github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

// The download lifecycle settles pending targets only, and finishes a
// Download whose targets were all not wanted as imported(not_an_upgrade)
// (DLD-086).
func TestSettleDownloadTargetsAndFinishNotWanted(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		f := newTVWorkerFixture(t, config)
		db, ctx, row := f.app.store, t.Context(), f.row
		f.attachTVSlot(row, "shows/tvdb-101 UHD")
		targets, err := db.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID)).
			Order(downloadtarget.ByID()).IDs(ctx)
		if err != nil || len(targets) != 2 {
			t.Fatalf("targets = %v, %v", targets, err)
		}
		row = db.Catalog.Download.UpdateOneID(row.ID).SetPhase(download.PhaseImporting).SetAddIntent(true).AddVersion(1).SaveX(ctx)
		settle := func(s ...importing.TargetSettlement) error {
			return db.Transact(ctx, func(tx *store.Tx) error { return importing.SettleDownloadTargets(ctx, tx, row.ID, s) })
		}
		if err := settle(importing.TargetSettlement{TargetID: targets[0], Outcome: downloadtarget.OutcomeRejected, Reason: "DestinationOccupied"},
			importing.TargetSettlement{TargetID: targets[1], Outcome: downloadtarget.OutcomeNotWanted, Reason: "ignored"}); err != nil {
			t.Fatal(err)
		}
		first, second := db.Catalog.DownloadTarget.GetX(ctx, targets[0]), db.Catalog.DownloadTarget.GetX(ctx, targets[1])
		if first.Outcome != downloadtarget.OutcomeRejected || first.Reason == nil || *first.Reason != "DestinationOccupied" ||
			second.Outcome != downloadtarget.OutcomeNotWanted || second.Reason != nil {
			t.Fatalf("settled = %+v, %+v", first, second)
		}
		// A settled target keeps its outcome.
		if err := settle(importing.TargetSettlement{TargetID: targets[0], Outcome: downloadtarget.OutcomeSkipped}); err != nil {
			t.Fatal(err)
		}
		if got := db.Catalog.DownloadTarget.GetX(ctx, targets[0]); got.Outcome != downloadtarget.OutcomeRejected {
			t.Errorf("resettled target = %s", got.Outcome)
		}
		var finished error
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			_, finished = importing.FinishImportNotWanted(ctx, tx, row.ID, row.Version-1)
			return nil
		}); err != nil || !errors.Is(finished, downloadrow.ErrDownloadMoved) {
			t.Fatalf("stale finish = %v, %v", err, finished)
		}
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			updated, err := importing.FinishImportNotWanted(ctx, tx, row.ID, row.Version)
			if err == nil && (updated.Phase != download.PhaseImported || updated.Detail != importing.ImportNotAnUpgrade || updated.Version != row.Version+1) {
				t.Errorf("finished = %s/%s v%d", updated.Phase, updated.Detail, updated.Version)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
}
