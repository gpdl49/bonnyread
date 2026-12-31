package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	scanrow "github.com/gpdl49/bonnyread/internal/platform/store/ent/libraryscan"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/unmappedfile"
)

// TestTVLibraryScanReconciles covers IMP-079 and IMP-080 for a TV root: a
// new episode file in a series folder is linked in place, other videos are
// unmapped, a missing file uncovers its episode without changing
// monitoring, a reappearing file covers it again, and a file missing past
// the grace period is deleted.
func TestTVLibraryScanReconciles(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		f := newTVImportFixture(t, database, model.TVCatalogEpisode{TVDBID: 303, Title: "Undertow", Number: 3})
		core, catalog := f.app, f.app.store.Catalog
		third, err := core.store.TVEpisodeByTVDBID(ctx, 303)
		f.must(err)

		existing := "shows/tvdb-101/Season 01/Harbor Signal - S01E02 - Low Tide.mkv"
		fresh := "shows/tvdb-101/Season 01/Harbor Signal - S01E03 - Undertow.mkv"
		duplicate := "shows/tvdb-101/Harbor.Signal.S01E02.720p.mkv"
		other := "Other Show/Other.Show.S01E01.mkv"
		writeTree(t, f.library, map[string]string{
			existing: "episode two",
			fresh:    "episode three",
			"shows/tvdb-101/Season 01/Harbor Signal - S01E03 - Undertow.en.srt": "1\n",
			duplicate: "episode two again",
			other:     "another series",
		})
		f.must(core.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := tvcatalog.RecordTVFileInPlace(ctx, tx, tvcatalog.TVFileInput{RootID: tv.MonitoringRootID, Path: existing, SizeBytes: 11,
				Source: catalogfile.SourceImport, TitleSlotID: f.place.ID, EpisodeIDs: []int64{f.info.ID}})
			return err
		}))
		scan := func() libraryscan.Counts {
			t.Helper()
			f.must(core.scanService().Run(ctx, scanning.Args{RootID: tv.MonitoringRootID, Mode: string(libraryscan.ModeFull), Trigger: scanning.TriggerManual}))
			row := catalog.LibraryScan.GetX(ctx, tv.MonitoringRootID)
			if row.Status != scanrow.StatusCompleted {
				t.Fatalf("scan status = %s %s", row.Status, row.Error)
			}
			var counts libraryscan.Counts
			f.must(json.Unmarshal(row.Counts, &counts))
			return counts
		}
		slotOf := func(itemID int64) *ent.ItemSlot {
			t.Helper()
			return catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(itemID), itemslot.TitleSlotIDEQ(f.place.ID)).OnlyX(ctx)
		}

		// First scan: the new episode file is linked in place, its sidecar
		// adopted; the duplicate of a covered episode and the unknown series
		// are unmapped.
		mark := lastEventID(t, core)
		counts := scan()
		if counts.New != 1 || counts.Unmapped != 2 || counts.ExtrasAdded != 1 || counts.Missing != 0 {
			t.Fatalf("first scan counts = %+v", counts)
		}
		linked := catalog.CatalogFile.Query().Where(catalogfile.PathEQ(fresh)).OnlyX(ctx)
		if valueOf(linked.Source) != catalogfile.SourceRescan || valueOf(linked.Transfer) != catalogfile.TransferInPlace ||
			linked.TitleSlotID == nil || *linked.TitleSlotID != f.place.ID || linked.FileKey == nil {
			t.Fatalf("linked file = %+v", linked)
		}
		if slot := slotOf(third.ID); slot.Monitored || slot.Coverage != itemslot.CoverageComplete ||
			!catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(linked.ID), catalogfilelink.ItemSlotIDEQ(slot.ID)).ExistX(ctx) {
			t.Fatalf("third episode slot = %+v", slot)
		}
		if !catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(linked.ID), catalogfileextra.LanguageEQ("en")).ExistX(ctx) {
			t.Fatal("the subtitle sidecar was not adopted")
		}
		unmapped := catalog.UnmappedFile.Query().Order(ent.Asc(unmappedfile.FieldPath)).AllX(ctx)
		if len(unmapped) != 2 || unmapped[0].Path != other || unmapped[0].Folder != "Other Show" || unmapped[0].Reason != unmappedfile.ReasonNewFolder ||
			unmapped[1].Path != duplicate || unmapped[1].Reason != unmappedfile.ReasonItemFolder || unmapped[1].Folder != "shows/tvdb-101" {
			t.Fatalf("unmapped = %+v", unmapped)
		}
		types := eventTypes(scanEvents(t, core, mark))
		if !slices.Contains(types, string(gen.ScanCompletedEvent)) || !slices.Contains(types, string(gen.UnmappedFoundEvent)) {
			t.Fatalf("events = %v", types)
		}

		// The original file disappears: it is missing, its episode is no
		// longer covered and stays monitored (IMP-080).
		f.must(os.Remove(filepath.Join(f.library, filepath.FromSlash(existing))))
		f.must(os.Remove(filepath.Join(f.library, filepath.FromSlash(duplicate))))
		if counts = scan(); counts.Missing != 1 {
			t.Fatalf("missing scan counts = %+v", counts)
		}
		if slot := slotOf(f.info.ID); slot.Coverage != itemslot.CoverageNone || !slot.Monitored || slot.SearchHold {
			t.Fatalf("episode slot after missing = %+v", slot)
		}
		missing, err := core.ListMissingFiles(scanOwnerContext(t, core), "")
		f.must(err)
		if len(missing.Files) != 1 || missing.Files[0].Path != existing || missing.Files[0].Title != "Harbor Signal" ||
			missing.Files[0].Episodes == nil || *missing.Files[0].Episodes != "S01E02" ||
			missing.Files[0].MediaKind == nil || *missing.Files[0].MediaKind != gen.LibraryMediaKindTv {
			t.Fatalf("missing files = %+v", missing.Files)
		}

		// It reappears: present and covered again.
		writeTree(t, f.library, map[string]string{existing: "episode two"})
		if counts = scan(); counts.Reappeared != 1 {
			t.Fatalf("reappear scan counts = %+v", counts)
		}
		if slot := slotOf(f.info.ID); slot.Coverage != itemslot.CoverageComplete || !slot.Monitored {
			t.Fatalf("episode slot after reappearing = %+v", slot)
		}

		// Missing past the grace period: the row is deleted with
		// file.deleted and the episode is uncovered.
		f.must(os.Remove(filepath.Join(f.library, filepath.FromSlash(existing))))
		scan()
		catalog.CatalogFile.Update().Where(catalogfile.PathEQ(existing)).
			SetMissingSince(time.Now().Add(-scanGrace - time.Hour).UTC()).ExecX(ctx)
		mark = lastEventID(t, core)
		if counts = scan(); counts.Deleted != 1 {
			t.Fatalf("expiry scan counts = %+v", counts)
		}
		if catalog.CatalogFile.Query().Where(catalogfile.PathEQ(existing)).ExistX(ctx) {
			t.Fatal("the expired file is still catalogued")
		}
		if slot := slotOf(f.info.ID); slot.Coverage != itemslot.CoverageNone || !slot.Monitored || slot.SearchHold {
			t.Fatalf("episode slot after expiry = %+v", slot)
		}
		if types := eventTypes(scanEvents(t, core, mark)); !slices.Contains(types, string(gen.FileDeletedEvent)) {
			t.Fatalf("expiry events = %v", types)
		}
		if notices := fileDeletedNotices(t, core, mark); len(notices) != 1 || notices[0].source.Subject.Kind != access.KindTV ||
			notices[0].data.Reason != gen.NotificationFileDeletedMissingFromDisk || notices[0].data.File.Path != existing ||
			notices[0].data.Slot == nil || notices[0].source.Subject.Slot != *notices[0].data.Slot {
			t.Fatalf("TV file.deleted notices = %+v", notices)
		}

		// The scan API lists the TV root with its kind.
		scans, err := core.ListLibraryScans(scanOwnerContext(t, core))
		f.must(err)
		found := false
		for _, root := range scans.Roots {
			if root.RootId == tv.MonitoringRootID {
				found = root.MediaKind != nil && *root.MediaKind == gen.LibraryMediaKindTv
			}
		}
		if !found {
			t.Fatalf("scan list = %+v", scans.Roots)
		}
	})
}
