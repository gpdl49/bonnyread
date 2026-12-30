package app

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestNamingRenamePlan(t *testing.T) {
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, false)
	ctx := ownerContext(t)
	const title = "Café Harbor"
	item := newTestMovie(t, core.store, moviecatalog.MovieInput{Title: title, Year: 2024})
	core.store.Catalog.RootFolder.Create().SetID("read-only-root").SetPath(t.TempDir()).SetMediaKind(rootfolder.MediaKindMovie).
		SetMarker(uuid.New()).SetReadOnly(true).ExecX(ctx)
	adopted := newTestMovie(t, core.store, moviecatalog.MovieInput{Title: title, Year: 2024,
		Placement: &moviecatalog.MoviePlacement{RootID: "read-only-root", Folder: "Archive"}})
	addTestMovieFile(t, core.store, adopted.ID, "read-only-root", "Archive/External.mkv", 1, catalogfile.SourceLibraryImport)
	library, err := libraryroots.DefaultMovieRoot(ctx, core.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	type expected struct {
		status gen.RenamePlanEntryStatus
		reason gen.RenamePlanEntryReason
		path   string
	}
	want := map[string]expected{
		title + "/Ready.mkv":   {gen.Unchanged, "", title + "/Ready.mkv"},
		title + "/Catalog.mkv": {gen.Unchanged, "", title + "/Catalog.mkv"},
		"old/Loose.mkv":        {gen.Rename, "", title + "/Loose.mkv"},
		"old/Occupied.mkv":     {gen.Blocked, gen.Collision, title + "/Occupied.mkv"},
		"old/Écho.mkv":         {gen.Blocked, gen.Collision, title + "/Écho.mkv"},
		"old/Catalog.mkv":      {gen.Blocked, gen.Collision, title + "/Catalog.mkv"},
		"old/.mkv":             {gen.Blocked, gen.EmptyPath, ""},
		"duplicate-a/Duo.mkv":  {gen.Blocked, gen.Collision, title + "/Duo.mkv"},
		"duplicate-b/Duo.mkv":  {gen.Blocked, gen.Collision, title + "/Duo.mkv"},
		"Archive/External.mkv": {gen.Blocked, gen.AdoptedReadOnly, ""},
	}
	for name := range want {
		if name == "Archive/External.mkv" {
			continue
		}
		addTestMovieFile(t, core.store, item.ID, library.ID, name, 1, catalogfile.SourceImport)
	}

	dir := filepath.Join(config.LibraryDir, title)
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"Ready.mkv", "oCCUPIED.mkv", "E\u0301cho.MKV"} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(file), 0444); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{dir, config.LibraryDir} {
		if err := os.Chmod(dir, 0555); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0755)
	}
	snapshot := func() map[string]string {
		t.Helper()
		files := make(map[string]string)
		err := filepath.WalkDir(config.LibraryDir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				files[path] = "directory"
				return nil
			}
			content, err := os.ReadFile(path)
			files[path] = string(content)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	before := snapshot()
	input := namingInput("Rename plan")
	input.Templates = gen.NamingTemplates{ContainerFolder: "{Movie Title}", File: "{Original Filename}"}
	scheme, err := core.CreateNamingScheme(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.SetNamingAssignment(ctx, "", gen.NamingAssignmentInput{SchemeId: nullable.NewNullableWithValue(scheme.Id)}); err != nil {
		t.Fatal(err)
	}
	eventCount, err := core.store.Catalog.Event.Query().Count(ctx)
	if err != nil {
		t.Fatal(err)
	}
	send := namingRequest(t, core, config)
	plan := namingBody[gen.RenamePlan](t, send("GET", "naming/rename-plan", nil, "", 200))
	if plan.SchemeId != scheme.Id || len(plan.Entries) != len(want) {
		t.Fatalf("plan = %+v", plan)
	}
	var paths []string
	for _, entry := range plan.Entries {
		var reason gen.RenamePlanEntryReason
		if entry.Reason != nil {
			reason = *entry.Reason
		}
		if got := (expected{entry.Status, reason, entry.ProposedPath}); got != want[entry.CurrentPath] {
			t.Errorf("%s: got %+v, want %+v", entry.CurrentPath, got, want[entry.CurrentPath])
		}
		paths = append(paths, entry.CurrentPath)
	}
	if !slices.IsSorted(paths) {
		t.Fatalf("plan order = %v", paths)
	}
	if !reflect.DeepEqual(before, snapshot()) {
		t.Fatal("rename plan changed the read-only fixture root")
	}
	if n, err := core.store.Catalog.Event.Query().Count(ctx); err != nil || n != eventCount {
		t.Fatalf("rename plan wrote events: %d, %v", n, err)
	}

	if err := core.store.Catalog.NamingScheme.UpdateOneID(scheme.Id).SetTemplates(model.NamingTemplates{
		ContainerFolder: "{Unknown}", File: "{Original Filename}",
	}).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	bad, err := core.GetRenamePlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range bad.Entries {
		wantReason := gen.InvalidScheme
		if int64(entry.MovieId) == adopted.ID {
			wantReason = gen.AdoptedReadOnly
		}
		if entry.Status != gen.Blocked || entry.Reason == nil || *entry.Reason != wantReason || entry.ProposedPath != "" {
			t.Errorf("invalid scheme entry = %+v, want blocked/%s", entry, wantReason)
		}
	}
}
