package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"errors"
	"strconv"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/unmappedfile"
)

// TestTVLibraryImportAdoptsFolderInPlace covers IMP-084 to IMP-086: a scan
// proposes an unmapped series folder with the id from its tvshow.nfo, and
// confirming it places the series in that folder and records the episode
// files and their extras in place, without touching the disk or episode
// monitoring.
func TestTVLibraryImportAdoptsFolderInPlace(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		f := newTVImportFixture(t, database)
		core, catalog := f.app, f.app.store.Catalog
		year := 2019
		series, _, err := tvcatalog.IngestTVSeries(ctx, core.store, model.TVCatalogSeries{TVDBID: 202, Title: "Quiet Coast", Year: &year,
			Seasons: []model.TVCatalogSeason{{TVDBID: 401, Number: 1, Episodes: []model.TVCatalogEpisode{
				{TVDBID: 501, Title: "Arrival", Number: 1}, {TVDBID: 502, Title: "Fog", Number: 2},
			}}}})
		f.must(err)

		folder := "Quiet Coast (2019)"
		first := folder + "/Season 01/Quiet Coast - S01E01 - Arrival.mkv"
		second := folder + "/Season 01/Quiet.Coast.S01E02.720p.mkv"
		stray := folder + "/Season 01/Quiet Coast - S01E09.mkv"
		writeTree(t, f.library, map[string]string{
			folder + "/tvshow.nfo": `<tvshow><title>Quiet Coast</title><uniqueid type="tvdb" default="true">202</uniqueid></tvshow>`,
			first:                  "episode one",
			folder + "/Season 01/Quiet Coast - S01E01 - Arrival.en.forced.srt": "1\n",
			folder + "/Season 01/Quiet Coast - S01E01 - Arrival.nfo":           "<episodedetails/>",
			second: "episode two",
			stray:  "unknown episode",
		})
		before := diskState(t, f.library)
		owner := scanOwnerContext(t, core)
		f.must(core.scanService().Run(ctx, scanning.Args{RootID: tv.MonitoringRootID, Mode: string(libraryscan.ModeFull), Trigger: scanning.TriggerManual}))

		proposals, err := core.ListTVLibraryImportProposals(owner, "")
		f.must(err)
		if len(proposals.Proposals) != 1 {
			t.Fatalf("proposals = %+v", proposals.Proposals)
		}
		proposal := proposals.Proposals[0]
		if proposal.Folder != folder || proposal.Title != "Quiet Coast" || proposal.Year == nil || *proposal.Year != 2019 ||
			proposal.Match != gen.TVImportMatchExternalID || proposal.MetadataId == nil || *proposal.MetadataId != "tvdb:202" ||
			proposal.SeriesId == nil || *proposal.SeriesId != strconv.FormatInt(series.ID, 10) || proposal.VideoFiles != 3 {
			t.Fatalf("proposal = %+v", proposal)
		}

		confirm := gen.TVLibraryImportConfirmation{RootId: tv.MonitoringRootID, Folder: folder, MetadataId: "tvdb:202"}
		result, err := core.ConfirmTVLibraryImport(owner, confirm)
		f.must(err)
		if len(result.Adopted) != 2 || result.Adopted[0].Path != first || result.Adopted[0].Episodes != "S01E01" ||
			result.Adopted[1].Episodes != "S01E02" || len(result.Unmatched) != 1 || result.Unmatched[0].Path != stray ||
			result.Unmatched[0].Reason == nil || *result.Unmatched[0].Reason != gen.TVImportFileUnidentified || result.ExtrasAdded != 2 {
			t.Fatalf("result = %+v", result)
		}
		if !maps(diskState(t, f.library), before) {
			t.Fatal("library import changed the root")
		}
		placement := catalog.TitleSlot.Query().Where(titleslot.HasTitleWith(title.EntityIDEQ(series.ID))).OnlyX(ctx)
		if placement.Path != folder || placement.RootFolderID != tv.MonitoringRootID {
			t.Fatalf("placement = %+v", placement)
		}
		if !catalog.Intent.Query().Where(intent.OriginEQ(intent.OriginDiskImport), intent.EntityIDEQ(series.ID)).ExistX(ctx) {
			t.Fatal("no disk_import intent for the adopted series")
		}
		files := catalog.CatalogFile.Query().Where(catalogfile.TitleSlotIDEQ(placement.ID)).Order(ent.Asc(catalogfile.FieldPath)).AllX(ctx)
		if len(files) != 2 || valueOf(files[0].Source) != catalogfile.SourceLibraryImport || valueOf(files[0].Transfer) != catalogfile.TransferInPlace {
			t.Fatalf("files = %+v", files)
		}
		extras := catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(files[0].ID)).Order(ent.Asc(catalogfileextra.FieldPath)).AllX(ctx)
		if len(extras) != 2 || !extras[0].Managed || !extras[0].Forced || extras[0].Language != "en" || extras[1].Kind != catalogfileextra.KindNfo || extras[1].Managed {
			t.Fatalf("extras = %+v", extras)
		}
		for _, slot := range catalog.ItemSlot.Query().Where(itemslot.TitleSlotIDEQ(placement.ID)).AllX(ctx) {
			if slot.Monitored || slot.Coverage != itemslot.CoverageComplete {
				t.Fatalf("adopted episode slot = %+v", slot)
			}
		}

		// Confirming again reports the same files and records nothing new.
		again, err := core.ConfirmTVLibraryImport(owner, confirm)
		f.must(err)
		if len(again.Adopted) != 2 || again.ExtrasAdded != 0 || catalog.CatalogFile.Query().Where(catalogfile.TitleSlotIDEQ(placement.ID)).CountX(ctx) != 2 {
			t.Fatalf("repeat = %+v", again)
		}
		// A series placed elsewhere cannot be adopted into the folder.
		_, err = core.ConfirmTVLibraryImport(owner, gen.TVLibraryImportConfirmation{RootId: tv.MonitoringRootID, Folder: folder, MetadataId: "tvdb:101"})
		var problem *httpapi.Problem
		if !errors.As(err, &problem) || problem.Code != "tv_series_placed" {
			t.Fatalf("placed elsewhere = %v", err)
		}

		// A rescan keeps the adopted files and lists the stray as an
		// unmapped file of the series folder.
		f.must(core.scanService().Run(ctx, scanning.Args{RootID: tv.MonitoringRootID, Mode: string(libraryscan.ModeFull), Trigger: scanning.TriggerManual}))
		unmapped := catalog.UnmappedFile.Query().AllX(ctx)
		if len(unmapped) != 1 || unmapped[0].Path != stray || unmapped[0].Reason != unmappedfile.ReasonItemFolder {
			t.Fatalf("unmapped after adoption = %+v", unmapped)
		}
		if catalog.CatalogFile.Query().Where(catalogfile.TitleSlotIDEQ(placement.ID), catalogfile.StateEQ(catalogfile.StatePresent)).CountX(ctx) != 2 {
			t.Fatal("the rescan changed the adopted files")
		}
		if proposals, err := core.ListTVLibraryImportProposals(owner, ""); err != nil || len(proposals.Proposals) != 0 {
			t.Fatalf("proposals after adoption = %+v %v", proposals, err)
		}
	})
}
