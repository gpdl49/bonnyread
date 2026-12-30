package app

import (
	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"os"
	"path/filepath"
	"testing"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// interruptEffect fails the first placement of one effect after it was
// published.
type interruptEffect struct {
	mediaRoots
	id  string
	err error
}

func (roots *interruptEffect) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	transfer, err := roots.mediaRoots.Commit(ctx, effect)
	if err == nil && effect.ID == roots.id && roots.err != nil {
		err, roots.err = roots.err, nil
	}
	return transfer, err
}

// attachTVSlot adds a second slot of the fixture episode, placed at path
// under the fixture's TV root, as a pending target of the download, as a
// late grab of the same release does (EVL-091).
func (f *tvWorkerFixture) attachTVSlot(row *ent.Download, path string) *ent.ItemSlot {
	f.Helper()
	ctx, catalog := f.Context(), f.app.store.Catalog
	const uhd = "tv-uhd-target"
	// The fixture root is bound to the first slot's definition; an unbound
	// root takes both.
	catalog.RootFolder.UpdateOneID(f.place.RootFolderID).ClearSlotDefinitionID().ExecX(ctx)
	catalog.SlotDefinition.Create().SetID(uhd).SetName("UHD target").SetMediaKind(slotdefinition.MediaKindTv).
		SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("UHD").ExecX(ctx)
	placed := catalog.TitleSlot.Create().SetTitleID(f.place.TitleID).SetSlotDefinitionID(uhd).
		SetRootFolderID(f.place.RootFolderID).SetPath(path).SetQualityProfileID(f.place.QualityProfileID).SaveX(ctx)
	slot := catalog.ItemSlot.Create().SetItemID(f.slot.ItemID).SetTitleSlotID(placed.ID).SetSlotDefinitionID(uhd).
		SetMonitored(true).SaveX(ctx)
	f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
		_, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, row.ID, slot.ID)
		return err
	}))
	return slot
}

func (f *tvWorkerFixture) target(row *ent.Download, slotID int64) *ent.DownloadTarget {
	f.Helper()
	return f.app.store.Catalog.DownloadTarget.Query().
		Where(downloadtarget.DownloadIDEQ(row.ID), downloadtarget.ItemSlotIDEQ(slotID)).OnlyX(f.Context())
}

func wantTarget(t *testing.T, target *ent.DownloadTarget, outcome downloadtarget.Outcome, reason string) {
	t.Helper()
	if target.Outcome != outcome || (reason == "") != (target.Reason == nil) || reason != "" && *target.Reason != reason {
		got := ""
		if target.Reason != nil {
			got = *target.Reason
		}
		t.Errorf("target %d = %s %q, want %s %q", target.ID, target.Outcome, got, outcome, reason)
	}
}

// An attached TV target gets its own library file in its own slot, and its
// placement replays after a crash between publish and Record (EVL-090).
func TestTVImportPlacesAttachedTarget(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, roots, row := journaledTVFixture(t, database)
		extra := f.attachTVSlot(row, "shows/tvdb-101 UHD")
		interrupted := errors.New("synthetic interruption")
		work := f.start(workflow.TVImportAction)
		// The first target's placement succeeds; the extra target's is
		// published and then interrupted.
		roots.mediaRoots = &interruptEffect{mediaRoots: roots.mediaRoots, id: importing.TargetEffectID(row.ID, f.target(row, extra.ID).ID), err: interrupted}
		if err := f.work(work); !errors.Is(err, interrupted) {
			t.Fatalf("interrupted import: %v; extra target %+v", err, f.target(row, extra.ID))
		}
		journaled := f.target(row, extra.ID)
		if journaled.LibraryPath == nil || journaled.RootFolderID == nil || *journaled.RootFolderID != f.place.RootFolderID {
			t.Fatalf("extra target journal = %+v", journaled)
		}
		path := *journaled.LibraryPath
		published, err := os.Stat(filepath.Join(f.library, filepath.FromSlash(path)))
		f.must(err)
		f.wantSlot(itemslot.CoverageNone, 0)

		f.must(f.work(work))
		f.want(download.PhaseImported, "library_file_recorded")
		after := f.target(row, extra.ID)
		wantTarget(t, after, downloadtarget.OutcomeImported, "")
		if after.LibraryPath == nil || *after.LibraryPath != path {
			t.Errorf("the replay moved the journaled destination to %v", after.LibraryPath)
		}
		wantTarget(t, f.target(row, f.slot.ID), downloadtarget.OutcomeImported, "")
		replayed, err := os.Stat(filepath.Join(f.library, filepath.FromSlash(path)))
		f.must(err)
		if !os.SameFile(published, replayed) {
			t.Error("the replay placed the extra target's file again")
		}
		catalog := f.app.store.Catalog
		for _, id := range []int64{f.slot.ID, extra.ID} {
			if slot := catalog.ItemSlot.GetX(t.Context(), id); slot.Coverage != itemslot.CoverageComplete {
				t.Errorf("slot %d coverage = %s", id, slot.Coverage)
			}
		}
		if files := catalog.CatalogFile.Query().CountX(t.Context()); files != 2 {
			t.Errorf("%d library files, want 2", files)
		}
		if content, err := os.ReadFile(f.destination(row)); err != nil || string(content) != tvImportContent {
			t.Errorf("first target's file = %q, %v", content, err)
		}
	})
}

// A refused extra target does not hold back the first one: it is settled
// under the reason policy and the download completes (EVL-090).
func TestTVImportSettlesRefusedAttachedTarget(t *testing.T) {
	for name, c := range map[string]struct {
		path    string
		prepare func(*tvWorkerFixture, *ent.ItemSlot)
		outcome downloadtarget.Outcome
		reason  string
	}{
		// The second slot shares the first one's folder, so both render
		// the same destination (IMP-040).
		"same destination": {path: "shows/tvdb-101", outcome: downloadtarget.OutcomeRejected, reason: "DestinationOccupied"},
		"slot covered": {
			path: "shows/tvdb-101 UHD",
			prepare: func(f *tvWorkerFixture, slot *ent.ItemSlot) {
				f.must(f.app.store.Catalog.ItemSlot.UpdateOneID(slot.ID).SetCoverage(itemslot.CoverageComplete).Exec(f.Context()))
			},
			outcome: downloadtarget.OutcomeNotWanted,
		},
		"root bound to another slot": {
			path: "shows/tvdb-101 UHD",
			prepare: func(f *tvWorkerFixture, _ *ent.ItemSlot) {
				f.must(f.app.store.Catalog.RootFolder.UpdateOneID(f.place.RootFolderID).SetSlotDefinitionID(f.slot.SlotDefinitionID).Exec(f.Context()))
			},
			outcome: downloadtarget.OutcomeRejected, reason: "RootFolderMissing",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, row := journaledTVFixture(t, store.DatabaseConfig{})
			extra := f.attachTVSlot(row, c.path)
			if c.prepare != nil {
				c.prepare(f, extra)
			}
			f.run(workflow.TVImportAction)
			f.want(download.PhaseImported, "library_file_recorded")
			wantTarget(t, f.target(row, f.slot.ID), downloadtarget.OutcomeImported, "")
			wantTarget(t, f.target(row, extra.ID), c.outcome, c.reason)
			if files := f.app.store.Catalog.CatalogFile.Query().CountX(t.Context()); files != 1 {
				t.Errorf("%d library files, want 1", files)
			}
			if content, err := os.ReadFile(f.destination(row)); err != nil || string(content) != tvImportContent {
				t.Errorf("first target's file = %q, %v", content, err)
			}
		})
	}
}
