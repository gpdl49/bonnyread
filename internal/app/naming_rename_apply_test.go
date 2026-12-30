package app

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"os"
	"path/filepath"
	"testing"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
)

func writeLibraryFiles(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func addTestExtra(t *testing.T, client *ent.Client, fileID int64, path string, kind catalogfileextra.Kind) {
	t.Helper()
	if err := client.CatalogFileExtra.Create().SetFileID(fileID).SetPath(path).SetKind(kind).
		SetManaged(kind == catalogfileextra.KindSubtitle).Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func extraPaths(t *testing.T, client *ent.Client, fileID int64) map[string]bool {
	t.Helper()
	rows := client.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(fileID)).AllX(t.Context())
	paths := map[string]bool{}
	for _, row := range rows {
		paths[row.Path] = true
	}
	return paths
}

func exists(root, name string) bool {
	_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name)))
	return err == nil
}

// Applying the plan renames a movie file and its extras inside the root,
// updates the catalog and publishes file.moved (IMP-068, IMP-073).
func TestRenamePlanApplyMovie(t *testing.T) {
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, false)
	ctx := ownerContext(t)
	library, err := libraryroots.DefaultMovieRoot(ctx, core.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	movie := newTestMovie(t, core.store, moviecatalog.MovieInput{Title: "Harbor Light", Year: 2024})
	file := addTestMovieFile(t, core.store, movie.ID, library.ID, "old/Loose.mkv", 1, catalogfile.SourceImport)
	writeLibraryFiles(t, config.LibraryDir, "old/Loose.mkv", "old/Loose.en.srt", "old/poster.jpg")
	addTestExtra(t, core.store.Catalog, file.ID, "old/Loose.en.srt", catalogfileextra.KindSubtitle)
	addTestExtra(t, core.store.Catalog, file.ID, "old/poster.jpg", catalogfileextra.KindImage)

	result, err := core.ApplyRenamePlan(ctx, gen.RenamePlanApplyRequest{MediaFileIds: &[]int{int(file.ID), 987654}})
	if err != nil {
		t.Fatal(err)
	}
	const target = "Harbor Light (2024)/Harbor Light (2024).mkv"
	if len(result.Renamed) != 1 || result.Renamed[0].To != target || result.Renamed[0].Extras != 2 ||
		len(result.Skipped) != 1 || result.Skipped[0].MediaFileId != 987654 || result.Skipped[0].Reason != gen.RenameSkipNotPlanned {
		t.Fatalf("apply = %+v", result)
	}
	if exists(config.LibraryDir, "old") || !exists(config.LibraryDir, target) ||
		!exists(config.LibraryDir, "Harbor Light (2024)/Harbor Light (2024).en.srt") || !exists(config.LibraryDir, "Harbor Light (2024)/poster.jpg") {
		t.Error("the disk does not show the rename")
	}
	if got := core.store.Catalog.CatalogFile.GetX(ctx, file.ID).Path; got != target {
		t.Errorf("catalog path = %q", got)
	}
	if got := extraPaths(t, core.store.Catalog, file.ID); !got["Harbor Light (2024)/Harbor Light (2024).en.srt"] || !got["Harbor Light (2024)/poster.jpg"] {
		t.Errorf("extras = %v", got)
	}
	if n := core.store.Catalog.Event.Query().Where(event.TypeEQ(string(gen.FileMovedEvent))).CountX(ctx); n != 1 {
		t.Errorf("file.moved events = %d", n)
	}
	// The notification contract's file.renamed (IMP-095).
	if renamed := notificationsOf(t, core.store.Catalog, contract.FileRenamed); len(renamed) != 1 || renamed[0]["to"] != target ||
		renamed[0]["extrasMoved"] != float64(2) {
		t.Errorf("file.renamed = %v", renamed)
	}
	again, err := core.ApplyRenamePlan(ctx, gen.RenamePlanApplyRequest{})
	if err != nil || len(again.Renamed) != 0 {
		t.Errorf("second apply = %+v, %v", again, err)
	}
}

// A TV file is rendered with its resolved scheme below the series folder,
// which is kept, and renamed with its subtitle.
func TestRenamePlanApplyTV(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := newTVImportFixture(t, database), ownerContext(t)
		const current, subtitle = "shows/tvdb-101/Harbor.Signal.S01E02.mkv", "shows/tvdb-101/Harbor.Signal.S01E02.en.srt"
		writeLibraryFiles(t, f.library, current, subtitle)
		var file *ent.CatalogFile
		f.must(f.app.store.Transact(ctx, func(tx *store.Tx) (err error) {
			file, err = tvcatalog.RecordTVFileInPlace(ctx, tx, tvcatalog.TVFileInput{RootID: tv.MonitoringRootID, Path: current, SizeBytes: 1,
				Source: catalogfile.SourceRescan, TitleSlotID: f.place.ID, EpisodeIDs: []int64{f.slot.ItemID}})
			return err
		}))
		addTestExtra(t, f.app.store.Catalog, file.ID, subtitle, catalogfileextra.KindSubtitle)

		plan, err := f.app.GetRenamePlan(ctx)
		f.must(err)
		const target = "shows/tvdb-101/Season 1/" + tvImportName
		var entry *gen.RenamePlanEntry
		for i := range plan.Entries {
			if plan.Entries[i].MediaFileId == int(file.ID) {
				entry = &plan.Entries[i]
			}
		}
		if entry == nil || entry.Status != gen.Rename || entry.ProposedPath != target || entry.Kind != gen.RenamePlanEntryTV ||
			valueOf(entry.SchemeId) != namingsvc.BuiltinTVSchemeID || entry.EpisodeIds == nil || len(*entry.EpisodeIds) != 1 {
			t.Fatalf("TV plan entry = %+v", entry)
		}
		result, err := f.app.ApplyRenamePlan(ctx, gen.RenamePlanApplyRequest{})
		f.must(err)
		if len(result.Renamed) != 1 || result.Renamed[0].Extras != 1 {
			t.Fatalf("apply = %+v", result)
		}
		if !exists(f.library, target) || exists(f.library, current) || !exists(f.library, "shows/tvdb-101/Season 1/Harbor Signal - S01E02 - Low - Tide.en.srt") {
			t.Error("the disk does not show the rename")
		}
		if got := f.app.store.Catalog.CatalogFile.GetX(ctx, file.ID).Path; got != target {
			t.Errorf("catalog path = %q", got)
		}
	})
}

// ownerContext carries an all-grants principal so scope filters see every title.
func ownerContext(t *testing.T) context.Context {
	return httpapi.WithPrincipal(t.Context(), access.Principal{UserID: "owner", Grants: []string{"*"}})
}
