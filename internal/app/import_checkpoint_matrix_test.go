package app

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestImportJournalCheckpointMatrix(t *testing.T) {
	for _, kind := range []string{"movie", "episode"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			for _, method := range []placement.Method{placement.MethodRename, placement.MethodHardlink, placement.MethodCopy} {
				for _, slot := range []string{"empty", "replaced", "with extras"} {
					for _, checkpoint := range []string{"planned", "staged", "transformed", "retired", "committed", "recorded", "cleaned", "done"} {
						t.Run(string(method)+"/"+slot+"/"+checkpoint, func(t *testing.T) {
							t.Parallel()
							runImportCheckpointMatrix(t, kind, method, slot, checkpoint)
						})
					}
				}
			}
		})
	}
}

func TestImportRestoresUpgradeAfterStageDamageOnReplay(t *testing.T) {
	f, _, row := journaledTVFixture(t, store.DatabaseConfig{})
	old := f.seedEpisodeFile(row.LibraryPath, "HDTV-1080p")
	original := f.destination(row)
	oldBytes, err := os.ReadFile(original)
	f.must(err)
	if old.Path != row.LibraryPath {
		t.Fatal("the fixture must replace the file at its original name")
	}
	files := f.app.files
	crashed := errors.New("test crashed after retirement")
	f.app.files = interruptedPlacement{mediaRoots: files, method: placement.MethodCopy, checkpoint: "retired",
		interrupt: func() error { panic(crashed) }}
	working := f.start(workflow.TVImportAction)
	func() {
		defer func() {
			if got := recover(); got != crashed {
				t.Fatalf("expected crash after retirement, got %v", got)
			}
		}()
		_ = f.work(working)
	}()
	expectImportCheckpoint(t, f, row.ID, "retired")
	retired := filepath.Join(f.library, placement.RetiredName(old.Path, row.ID))
	if _, err := os.Stat(original); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("old file was not retired: %v", err)
	}
	_, err = os.Stat(retired)
	f.must(err)
	stages, err := filepath.Glob(filepath.Join(filepath.Dir(original), ".bonnyread-import-*.part"))
	if err != nil || len(stages) != 1 {
		t.Fatalf("stages after crash = %v: %v", stages, err)
	}
	f.must(os.WriteFile(stages[0], []byte("damaged stage"), 0600))

	f.app.files = methodRoots{mediaRoots: files, methods: []placement.Method{placement.MethodCopy}}
	makeInterruptedJobAvailable(t, f, working)
	f.run(workflow.TVImportAction)
	blocked := f.want(download.PhaseImportBlocked, "library_path_conflict")
	expectImportCheckpoint(t, f, row.ID, "failed")
	if restored, err := os.ReadFile(original); err != nil || string(restored) != string(oldBytes) {
		t.Fatalf("original after replay = %q: %v", restored, err)
	}
	if _, err := os.Stat(retired); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("retired copy after restoration: %v", err)
	}

	f.must(os.WriteFile(stages[0], []byte(tvImportContent), 0600))
	web := f.http()
	web.expect(f.retry(web, blocked.Version, web.owner), http.StatusAccepted, "")
	f.run(workflow.TVImportAction)
	f.want(download.PhaseImported, "library_file_recorded")
	if imported, err := os.ReadFile(original); err != nil || string(imported) != tvImportContent {
		t.Fatalf("published after retry = %q: %v", imported, err)
	}
	f.run(importing.RetireCleanAction)
	expectImportCheckpoint(t, f, row.ID, "done")
}

func runImportCheckpointMatrix(t *testing.T, kind string, method placement.Method, slot, checkpoint string) {
	t.Helper()
	ctx := t.Context()
	var f *tvWorkerFixture
	var row *ent.Download
	var old *ent.CatalogFile
	var movieID int64
	if kind == "episode" {
		f, _, row = journaledTVFixture(t, store.DatabaseConfig{})
		if slot != "empty" {
			old = f.seedEpisodeFile(row.LibraryPath, "HDTV-1080p")
		}
	} else {
		f, row, old, movieID = movieMatrixFixture(t, slot != "empty")
	}
	if slot == "with extras" {
		path := filepath.ToSlash(filepath.Join(filepath.Dir(old.Path), "old.en.srt"))
		f.must(os.WriteFile(filepath.Join(f.library, filepath.FromSlash(path)), []byte("old extra"), 0600))
		addTestExtra(t, f.app.store.Catalog, old.ID, path, catalogfileextra.KindSubtitle)
	}

	start := func(clean bool) attempt {
		if kind == "episode" {
			if clean {
				return f.start(importing.RetireCleanAction)
			}
			return f.start(workflow.TVImportAction)
		}
		action := "import"
		if clean {
			action = importing.RetireCleanAction
		}
		return claimMovieCheckpointJob(t, f.app, action)
	}

	original := f.app.files
	interrupted := errors.New("test stopped after checkpoint")
	switch checkpoint {
	case "planned", "staged", "transformed", "retired", "committed":
		f.app.files = interruptedPlacement{mediaRoots: original, checkpoint: checkpoint, method: method,
			afterPublication: checkpoint == "committed", interrupt: func() error { return interrupted }}
		working := start(false)
		if err := f.work(working); !errors.Is(err, interrupted) {
			t.Fatalf("stop at %s: %v", checkpoint, err)
		}
		expectImportCheckpoint(t, f, row.ID, checkpoint)
		f.app.files = methodRoots{mediaRoots: original, methods: []placement.Method{method}}
		makeInterruptedJobAvailable(t, f, working)
		f.must(f.work(start(false)))
	default:
		f.app.files = methodRoots{mediaRoots: original, methods: []placement.Method{method}}
		f.must(f.work(start(false)))
		switch checkpoint {
		case "recorded":
			expectImportCheckpoint(t, f, row.ID, checkpoint)
		case "cleaned":
			working := start(true)
			err := importing.CleanRetired(ctx, f.app.store, row.ID, false, f.app.files,
				func(ctx context.Context, tx *store.Tx) error {
					return f.app.store.CheckFence(ctx, tx, working.fence, working.job.JobRow)
				},
				func(context.Context, func(*store.Tx) error) error { return interrupted })
			if !errors.Is(err, interrupted) {
				t.Fatalf("stop at Cleaned: %v", err)
			}
			expectImportCheckpoint(t, f, row.ID, checkpoint)
			makeInterruptedJobAvailable(t, f, working)
		case "done":
			f.must(f.work(start(true)))
			expectImportCheckpoint(t, f, row.ID, checkpoint)
			if kind == "movie" {
				f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
					_, err := f.app.enqueue(ctx, tx, workflow.Args{Action: importing.RetireCleanAction,
						ItemID: movieID, Target: row.ID, Owner: "fixture-owner"}, 0)
					return err
				}))
			}
		}
	}
	f.must(f.work(start(true)))
	expectImportCheckpoint(t, f, row.ID, "done")
	published, err := os.ReadFile(f.destination(row))
	if err != nil || string(published) != tvImportContent {
		t.Fatalf("published file = %q: %v", published, err)
	}
	if kind == "movie" {
		if files := testMovieFiles(t, f.app.store, movieID); len(files) != 1 || files[0].Path != row.LibraryPath {
			t.Fatalf("movie files = %v", files)
		}
	} else {
		f.wantSlot("complete", 1)
	}
	if old != nil && f.app.store.Catalog.CatalogFile.Query().CountX(ctx) != 1 {
		t.Fatal("retirement left a duplicate catalogue file")
	}
	stages, err := filepath.Glob(filepath.Join(filepath.Dir(f.destination(row)), ".bonnyread-import-*.part"))
	if err != nil || len(stages) != 0 {
		t.Fatalf("retained stages %v: %v", stages, err)
	}
	retired, err := filepath.Glob(filepath.Join(filepath.Dir(f.destination(row)), ".*.retired"))
	if err != nil || len(retired) != 0 {
		t.Fatalf("retained retirements %v: %v", retired, err)
	}
	if _, err := os.Stat(filepath.Join(f.app.downloadDir, filepath.FromSlash(row.SourcePath))); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("source after cleanup: %v", err)
	}
}

func movieMatrixFixture(t *testing.T, replaces bool) (*tvWorkerFixture, *ent.Download, *ent.CatalogFile, int64) {
	t.Helper()
	ctx := t.Context()
	f := newTVWorkerServices(newTVImportFixture(t, store.DatabaseConfig{}))
	db := f.app.store
	id := uuid.NewString()
	root, err := libraryroots.DefaultMovieRoot(ctx, db.Catalog)
	f.must(err)
	f.library = root.Path
	movie := newTestMovie(t, db, moviecatalog.MovieInput{Title: fixture.MovieTitle, Year: fixture.MovieYear})
	source := filepath.Join(nzbfast.MovieCategory, id, fixture.MediaName)
	f.must(os.MkdirAll(filepath.Dir(filepath.Join(f.app.downloadDir, source)), 0700))
	f.must(os.WriteFile(filepath.Join(f.app.downloadDir, source), []byte(tvImportContent), 0600))
	fingerprint, err := f.app.files.Inspect(ctx, source)
	f.must(err)
	const dest = "films/movie.mkv"
	var old *ent.CatalogFile
	if replaces {
		const oldPath = "films/Old.720p.HDTV.mkv"
		writeLibraryFiles(t, f.library, oldPath)
		old = addTestMovieFile(t, db, movie.ID, root.ID, oldPath, int64(len(oldPath)), catalogfile.SourceImport)
		db.Catalog.CatalogFile.UpdateOneID(old.ID).SetQuality("HDTV-720p").ExecX(ctx)
		slot := db.Catalog.ItemSlot.GetX(ctx, movie.ItemSlotID)
		titleSlot := db.Catalog.TitleSlot.GetX(ctx, slot.TitleSlotID)
		db.Catalog.QualityProfile.UpdateOneID(titleSlot.QualityProfileID).SetItems([]model.QualityProfileItem{
			{Name: "HDTV-720p", Qualities: []string{"HDTV-720p"}, Allowed: true},
			{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		}).SetCutoff("WEBDL-1080p").ExecX(ctx)
	}
	f.must(db.Transact(ctx, func(tx *store.Tx) error {
		var err error
		f.row, err = tx.Catalog.Download.Create().SetID(id).SetPhase(download.PhaseImporting).
			SetReleaseTitle(fixture.AcceptedTitle).SetReleaseID(fixture.AcceptedGUID).SetNzbURL("https://indexer.invalid/fixture").
			SetLibraryPath(dest).SetSourcePath(source).SetSha256(fingerprint.SHA256).SetSizeBytes(fingerprint.Size).Save(ctx)
		if err != nil {
			return err
		}
		if _, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, id, movie.ItemSlotID); err != nil {
			return err
		}
		_, err = f.app.enqueue(ctx, tx, workflow.Args{Action: "import", ItemID: movie.ID, Target: id, Owner: "fixture-owner"}, 0)
		return err
	}))
	return f, f.row, old, movie.ID
}

func makeInterruptedJobAvailable(t *testing.T, f *tvWorkerFixture, working attempt) {
	t.Helper()
	_, err := f.app.store.State.DB.ExecContext(t.Context(),
		"UPDATE river_job SET state = 'available', scheduled_at = CURRENT_TIMESTAMP WHERE id = ?", working.job.ID)
	f.must(err)
}

func expectImportCheckpoint(t *testing.T, f *tvWorkerFixture, owner, expected string) {
	t.Helper()
	stored := f.app.store.Catalog.ImportOp.Query().Where(importop.OwnerEQ(owner)).OnlyX(t.Context())
	if string(stored.State) != expected {
		t.Fatalf("checkpoint = %s, want %s", stored.State, expected)
	}
}
