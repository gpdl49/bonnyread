package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

type interruptedPlacement struct {
	mediaRoots
	afterPublication bool
	checkpoint       string
	method           placement.Method
	interrupt        func() error
}

func (roots interruptedPlacement) stop() error {
	if roots.interrupt != nil {
		return roots.interrupt()
	}
	return killImportProcess()
}

func killImportProcess() error {
	if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
		return err
	}
	select {}
}

func (roots interruptedPlacement) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	if roots.method != "" {
		effect.Methods = []placement.Method{roots.method}
	}
	if roots.checkpoint == "staged" {
		selectStage := effect.Journal.Select
		effect.Journal.Select = func(stage placement.StagedTransfer) error {
			if err := selectStage(stage); err != nil {
				return err
			}
			return roots.stop()
		}
		return roots.mediaRoots.Commit(ctx, effect)
	}
	if roots.checkpoint == "transformed" {
		checkpoint := effect.Journal.Transformed
		effect.Journal.Transformed = func() error {
			if err := checkpoint(); err != nil {
				return err
			}
			return roots.stop()
		}
		return roots.mediaRoots.Commit(ctx, effect)
	}
	if roots.checkpoint == "retired" {
		before := effect.BeforePublish
		effect.BeforePublish = func(published bool) error {
			if err := before(published); err != nil {
				return err
			}
			return roots.stop()
		}
		return roots.mediaRoots.Commit(ctx, effect)
	}
	if !roots.afterPublication {
		// Model the bytes left by a worker interrupted during its exclusive copy.
		dir := filepath.Dir(filepath.Join(effect.RootPath, effect.Destination))
		if err := os.MkdirAll(dir, 0755); err != nil {
			return placement.Transfer{}, err
		}
		stage := filepath.Join(dir, ".bonnyread-import-"+effect.ID+"."+effect.AttemptID.String()+".part")
		file, err := os.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return placement.Transfer{}, err
		}
		_, err = file.WriteString("interrupted fixture")
		if err := errors.Join(err, file.Close()); err != nil {
			return placement.Transfer{}, err
		}
	} else {
		if _, err := roots.mediaRoots.Commit(ctx, effect); err != nil {
			return placement.Transfer{}, err
		}
	}
	return placement.Transfer{}, roots.stop()
}

func TestHardRestartBeforeImportPublication(t *testing.T) {
	testImportRestart(t, false)
}

func TestHardRestartAfterImportPublication(t *testing.T) {
	testImportRestart(t, true)
}

func TestHardRestartAfterSelectingMovieStage(t *testing.T) {
	testMovieImportCheckpoints(t, "staged")
}

func TestHardRestartAfterMovieTransformCheckpoint(t *testing.T) {
	testMovieImportCheckpoints(t, "transformed")
}

func TestHardRestartAfterMovieRetirementCheckpoint(t *testing.T) {
	testMovieImportCheckpoints(t, "retired")
}

func TestHardRestartMovieUpgradeAfterRetirement(t *testing.T) {
	testMovieImportMatrix(t, "retired", true)
}

func TestHardRestartAfterRecordingMovieImport(t *testing.T) {
	testMovieImportCheckpoints(t, "recorded")
}

func TestHardRestartAfterCleaningMovieImport(t *testing.T) {
	testMovieImportCheckpoints(t, "cleaned")
}

func testImportRestart(t *testing.T, afterPublication bool) {
	t.Helper()
	if afterPublication {
		testMovieImportCheckpoints(t, "committed")
	} else {
		testMovieImportCheckpoints(t, "planned")
	}
}

func testMovieImportCheckpoints(t *testing.T, checkpoint string) {
	t.Helper()
	testMovieImportMatrix(t, checkpoint, false)
}

func testMovieImportMatrix(t *testing.T, checkpoint string, replace bool) {
	t.Helper()
	if childConfig := os.Getenv("BONNYREAD_IMPORT_TEST_CHILD_CONFIG"); childConfig != "" {
		importCrashChild(t, childConfig, checkpoint)
		return
	}
	if (checkpoint == "planned" || checkpoint == "committed") && os.Getenv("BONNYREAD_TEST_PROCESS_REPLAY") == "" {
		t.Skip("set BONNYREAD_TEST_PROCESS_REPLAY=1 to exercise River's real rescue interval")
	}
	t.Parallel()
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			t.Parallel()
			for _, method := range []placement.Method{placement.MethodRename, placement.MethodHardlink, placement.MethodCopy} {
				t.Run(string(method), func(t *testing.T) {
					t.Parallel()
					dsn := ""
					if engine == "postgres" {
						dsn = storetest.PostgresDSN(t)
					}
					testMovieImportRestart(t, checkpoint, method, dsn, replace)
				})
			}
		})
	}
}

func testMovieImportRestart(t *testing.T, checkpoint string, method placement.Method, dsn string, replace bool) {
	t.Helper()
	afterRecord := checkpoint == "recorded" || checkpoint == "cleaned"
	afterPublication := checkpoint == "committed" || afterRecord
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config := Config{
		StateDir: filepath.Join(root, "state"), DownloadDir: filepath.Join(root, "download"), LibraryDir: filepath.Join(root, "library"),
		IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture-indexer",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader",
		OwnerName: "fixture-owner", OwnerPasswordFile: filepath.Join(root, "owner"),
	}
	config.Database, err = store.ParseDatabaseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.OwnerPasswordFile, []byte("fixture testing password"), 0600); err != nil {
		t.Fatal(err)
	}
	const marker = "018f29b0-7a50-7afe-aada-7a1bee152001"
	storage := filepath.Join(config.DownloadDir, nzbfast.Category, marker)
	for _, dir := range []string{storage, config.LibraryDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	payload, err := os.ReadFile("../platform/fixture/lantern-harbor.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, fixture.MediaName), payload, 0644); err != nil {
		t.Fatal(err)
	}
	app, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	schemeInput := gen.NamingSchemeInput{Name: "Import restart", Templates: httpapi.NamingSchemeToWire(namingsvc.BuiltinMovieScheme()).Templates, Options: httpapi.NamingSchemeToWire(namingsvc.BuiltinMovieScheme()).Options}
	schemeInput.Templates.ContainerFolder = "Assigned {Movie Title}"
	schemeInput.Options.Rename = false
	scheme, err := app.CreateNamingScheme(ctx, schemeInput)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.SetNamingAssignment(ctx, "", gen.NamingAssignmentInput{SchemeId: nullable.NewNullableWithValue(scheme.Id)}); err != nil {
		t.Fatal(err)
	}
	work := attempt{app: app}
	effect, err := work.inspectImportPayload(ctx, marker, storage)
	if err != nil {
		t.Fatal(err)
	}
	var movieID, movieSlotID int64
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		movie, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: fixture.MovieTitle, Year: fixture.MovieYear, Slot: Slot})
		if err != nil {
			return err
		}
		movieID, movieSlotID = movie.ID, movie.ItemSlotID
		effect, err = work.movieAttempt().PlanImport(ctx, tx, movie, fixture.AcceptedTitle, effect)
		if err != nil {
			return err
		}
		err = tx.Catalog.Download.Create().SetID(marker).SetPhase(download.PhaseImporting).
			SetReleaseTitle(fixture.AcceptedTitle).SetReleaseID(fixture.AcceptedGUID).
			SetClientID("NZB-test").SetAddIntent(true).SetNzbURL("http://127.0.0.1:1/example").
			SetLibraryPath(effect.Destination).SetSourcePath(effect.Source).
			SetSha256(effect.Fingerprint.SHA256).SetSizeBytes(effect.Fingerprint.Size).Exec(ctx)
		if err != nil {
			return err
		}
		if _, err = downloadrow.AddDownloadTargets(ctx, tx.Catalog, marker, movie.ItemSlotID); err != nil {
			return err
		}
		_, err = app.enqueue(ctx, tx, workflow.Args{Action: "import", ItemID: movie.ID, Target: marker, Owner: config.OwnerName}, 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join("Assigned "+fixture.MovieTitle, fixture.MediaName)
	if effect.Destination != want {
		t.Fatalf("assigned scheme destination = %q, want %q", effect.Destination, want)
	}
	const incumbent = "previous edition"
	var oldName string
	if replace {
		root, err := libraryroots.DefaultMovieRoot(ctx, app.store.Catalog)
		if err != nil {
			t.Fatal(err)
		}
		oldName = filepath.Join(filepath.Dir(effect.Destination), "Old.720p.HDTV.mkv")
		full := filepath.Join(config.LibraryDir, oldName)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(incumbent), 0600); err != nil {
			t.Fatal(err)
		}
		file := addTestMovieFile(t, app.store, movieID, root.ID, oldName, int64(len(incumbent)), catalogfile.SourceImport)
		app.store.Catalog.CatalogFile.UpdateOneID(file.ID).SetQuality("HDTV-720p").ExecX(ctx)
		slot := app.store.Catalog.ItemSlot.GetX(ctx, movieSlotID)
		titleSlot := app.store.Catalog.TitleSlot.GetX(ctx, slot.TitleSlotID)
		app.store.Catalog.QualityProfile.UpdateOneID(titleSlot.QualityProfileID).SetItems([]model.QualityProfileItem{
			{Name: "HDTV-720p", Qualities: []string{"HDTV-720p"}, Allowed: true},
			{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		}).SetCutoff("WEBDL-1080p").ExecX(ctx)
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	configData, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "config.json")
	if err := os.WriteFile(configPath, configData, 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	command.Env = append(os.Environ(), "BONNYREAD_IMPORT_TEST_CHILD_CONFIG="+configPath,
		"BONNYREAD_IMPORT_TEST_DSN="+dsn, "BONNYREAD_IMPORT_TEST_METHOD="+string(method))
	output, err := command.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("import subprocess result: %v (%s)", err, output)
	}
	target := filepath.Join(config.LibraryDir, effect.Destination)
	published, err := os.Stat(target)
	if afterPublication && err != nil {
		t.Fatalf("file not published before interruption: %v", err)
	}
	if !afterPublication && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file already published before placement: %v", err)
	}
	restored, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	restored.files = methodRoots{mediaRoots: restored.files, methods: []placement.Method{method}}
	var fold func() error
	var foldTarget int64
	if checkpoint == "committed" {
		if !restored.store.Catalog.ImportOp.Query().Where(importop.OwnerEQ(marker), importop.StateEQ(importop.StateCommitted)).ExistX(ctx) {
			t.Fatal("expected placement to be published but catalogue recording to be incomplete")
		}
		if err := restored.store.Transact(ctx, func(tx *store.Tx) error {
			if err := tx.Catalog.ExternalID.Create().SetProvider("tmdb").SetNamespace("movie").SetValue("987654321").SetItemID(movieID).Exec(ctx); err != nil {
				return err
			}
			survivor, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: "Surviving Movie", Year: fixture.MovieYear, Slot: Slot,
				ExternalIDs: []string{"tmdb:987654322"}})
			if err == nil {
				foldTarget = survivor.ID
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		fold = func() error {
			return restored.store.Transact(ctx, func(tx *store.Tx) error {
				source, err := metadatarepo.FindIdentity(ctx, tx.Catalog, "tmdb", "movie", "987654321")
				if err != nil {
					return err
				}
				return moviecatalog.MergeMovie(ctx, tx, source, "987654322", time.Now().UTC())
			})
		}
		if err := fold(); !errors.Is(err, importing.ErrCatalogueFoldBusy) {
			t.Fatalf("fold while recovery owns a published file: %v", err)
		}
		if target, err := downloadrow.DownloadItemID(ctx, restored.store.Catalog, marker); err != nil || target != movieID {
			t.Fatalf("blocked fold changed the recovery target: %d, %v", target, err)
		}
	}
	wantFiles := 0
	if afterRecord {
		wantFiles = 1
	}
	if replace {
		wantFiles = 1
		retired := filepath.Join(config.LibraryDir, placement.RetiredName(oldName, marker))
		if content, err := os.ReadFile(retired); err != nil || string(content) != incumbent {
			t.Fatalf("old movie after process stopped: %q, %v", content, err)
		}
	}
	if count := len(testMovieFiles(t, restored.store, 0)); count != wantFiles {
		t.Fatalf("catalog has %d files before restart, want %d", count, wantFiles)
	}
	// The fixture schema keeps metadata immutable through the app. Change it
	// directly to simulate a catalog refresh before the rescued attempt.
	if _, err := restored.store.Catalog.Item.Update().Where(item.KindEQ(item.KindMovie)).SetTitle("Renamed Movie").
		SetReleaseAt(time.Date(1999, time.January, 1, 0, 0, 0, 0, time.UTC)).Save(ctx); err != nil {
		t.Fatal(err)
	}
	schemeInput.Templates.ContainerFolder = "Changed {Movie Title}"
	schemeInput.Options.Rename = true
	if _, err := restored.ReplaceNamingScheme(ctx, scheme.Id, httpapi.NamingETag(scheme.Version), schemeInput); err != nil {
		t.Fatal(err)
	}
	switch checkpoint {
	case "staged", "transformed", "retired":
		makeKilledMovieJobAvailable(t, ctx, restored.store, marker, "import")
	case "cleaned":
		makeKilledMovieJobAvailable(t, ctx, restored.store, marker, importing.RetireCleanAction)
	}
	if err := restored.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = restored.Stop(shutdown)
	}()
	waitUntil(t, ctx, func() bool {
		row, err := restored.store.Catalog.Download.Get(ctx, marker)
		return err == nil && row.Phase == download.PhaseImported
	})
	if afterRecord || fold != nil {
		waitUntil(t, ctx, func() bool {
			return restored.store.Catalog.ImportOp.Query().Where(importop.OwnerEQ(marker), importop.StateEQ(importop.StateDone)).ExistX(ctx)
		})
	}
	if fold != nil {
		if err := fold(); err != nil {
			t.Fatalf("fold after replay completed: %v", err)
		}
		if target, err := downloadrow.DownloadItemID(ctx, restored.store.Catalog, marker); err != nil || target != foldTarget {
			t.Fatalf("finished operation did not follow survivor: %d, %v", target, err)
		}
	}
	replayed, err := os.Stat(target)
	if err != nil || published != nil && !os.SameFile(published, replayed) {
		t.Fatalf("recovery changed the published inode: %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != string(payload) {
		t.Fatalf("recovered file differs from payload: %v", err)
	}
	if !afterPublication {
		stages, err := filepath.Glob(filepath.Join(filepath.Dir(target), ".bonnyread-import-*.part"))
		if err != nil || len(stages) != 0 {
			t.Fatalf("interrupted stage remains after replay: %v (%v)", stages, err)
		}
	}
	row, err := restored.store.Catalog.Download.Get(ctx, marker)
	if err != nil || row.LibraryPath != effect.Destination {
		t.Fatalf("recovery changed the destination journal: %v, %v", row, err)
	}
	entries, err := os.ReadDir(config.LibraryDir)
	entries = slices.DeleteFunc(entries, func(entry fs.DirEntry) bool { return entry.Name() == placement.RootMarker })
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Dir(effect.Destination) {
		t.Fatalf("unexpected library directories after recovery: %v, %v", entries, err)
	}
	files := testMovieFiles(t, restored.store, 0)
	if len(files) != 1 || files[0].Path != effect.Destination {
		t.Fatalf("recovery file catalog: %v", files)
	}
}

// The original before/after tests exercise River's rescue clock. The
// additional checkpoint tests make just the dead attempt reclaimable so the
// matrix stays short while the real worker still picks up the import.
func makeKilledMovieJobAvailable(t *testing.T, ctx context.Context, db *store.Store, marker, action string) {
	t.Helper()
	jobs, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).States(rivertype.JobStateRunning))
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs.Jobs {
		var args workflow.Args
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			t.Fatal(err)
		}
		if args.Action != action || args.Target != marker {
			continue
		}
		_, err := db.State.DB.ExecContext(ctx, store.Bind(db.IsPostgres(),
			"UPDATE concurrency_slots SET lock_until_ms = 0 WHERE lock_holder LIKE ?"), "job:"+strconv.FormatInt(job.ID, 10)+":%")
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.State.DB.ExecContext(ctx, store.Bind(db.IsPostgres(),
			"UPDATE river_job SET state = 'available', scheduled_at = CURRENT_TIMESTAMP WHERE id = ? AND state = 'running'"), job.ID)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatal("no interrupted movie import job found")
}

func importCrashChild(t *testing.T, path string, checkpoint string) {
	t.Helper()
	ctx := context.Background()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config Config
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	config.Database, err = store.ParseDatabaseConfig(os.Getenv("BONNYREAD_IMPORT_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	app, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if checkpoint == "recorded" || checkpoint == "cleaned" {
		killMovieAfterRecord(t, app, checkpoint)
		return
	}
	app.files = interruptedPlacement{mediaRoots: app.files, afterPublication: checkpoint == "committed", checkpoint: checkpoint,
		method: placement.Method(os.Getenv("BONNYREAD_IMPORT_TEST_METHOD"))}
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// The wrapper kills this process around filesystem placement, leaving
	// the River claim in flight.
	time.Sleep(20 * time.Second)
	t.Fatal("import did not reach placement before the subprocess timeout")
}

func killMovieAfterRecord(t *testing.T, app *App, checkpoint string) {
	t.Helper()
	f := &tvWorkerFixture{tvImportFixture: tvImportFixture{T: t, app: app}}
	f.holdQueue()
	app.files = methodRoots{mediaRoots: app.files, methods: []placement.Method{placement.Method(os.Getenv("BONNYREAD_IMPORT_TEST_METHOD"))}}
	importJob := claimMovieCheckpointJob(t, app, "import")
	f.must(importJob.run(f.workCtx))
	if checkpoint == "cleaned" {
		clean := claimMovieCheckpointJob(t, app, importing.RetireCleanAction)
		f.must(importing.CleanRetired(f.workCtx, app.store, clean.job.Args.Target, false, app.files,
			func(ctx context.Context, tx *store.Tx) error {
				return app.store.CheckFence(ctx, tx, clean.fence, clean.job.JobRow)
			}, func(context.Context, func(*store.Tx) error) error {
				return killImportProcess()
			}))
	}
	f.must(killImportProcess())
	t.Fatal("child returned from SIGKILL")
}

func claimMovieCheckpointJob(t *testing.T, app *App, action string) attempt {
	t.Helper()
	ctx := t.Context()
	jobs, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).
		States(rivertype.JobStateAvailable, rivertype.JobStateScheduled))
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range jobs.Jobs {
		var args workflow.Args
		if err := json.Unmarshal(candidate.EncodedArgs, &args); err != nil {
			t.Fatal(err)
		}
		if args.Action != action {
			continue
		}
		_, err := app.store.State.DB.ExecContext(ctx, store.Bind(app.store.IsPostgres(),
			"UPDATE river_job SET state = 'running', attempt = attempt + 1, attempted_at = CURRENT_TIMESTAMP WHERE id = ?"), candidate.ID)
		if err != nil {
			t.Fatal(err)
		}
		row, err := app.store.Queue.JobGet(ctx, candidate.ID)
		if err != nil {
			t.Fatal(err)
		}
		fence, err := app.store.Claim(ctx, workSubject(args), row)
		if err != nil {
			t.Fatal(err)
		}
		return attempt{app: app, job: &river.Job[workflow.Args]{JobRow: row, Args: args}, fence: fence}
	}
	t.Fatalf("no %s job available", action)
	return attempt{}
}
