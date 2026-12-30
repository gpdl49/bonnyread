//go:build unix

package app

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

type checkpointProcessConfig struct {
	App        Config
	DSN        string
	Checkpoint string
	Method     placement.Method
	JobID      int64
	DownloadID string
	Pack       bool
}

func TestImportCheckpointProcess(t *testing.T) {
	path := os.Getenv("BONNYREAD_CHECKPOINT_CHILD")
	if path == "" {
		t.Skip("subprocess entry point")
	}
	ctx := t.Context()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config checkpointProcessConfig
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	config.App.Database, err = store.ParseDatabaseConfig(config.DSN)
	if err != nil {
		t.Fatal(err)
	}
	app, err := Open(ctx, config.App)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	if config.Checkpoint == "recorded" || config.Checkpoint == "cleaned" {
		crashAfterRecord(t, app, config)
		return
	}
	app.files = interruptedPlacement{mediaRoots: app.files, checkpoint: config.Checkpoint, method: config.Method,
		afterPublication: config.Checkpoint == "committed"}
	row, err := app.store.Queue.JobGet(ctx, config.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if config.Pack {
		err = tv.NewPackImportWorker(app.tvPacks).Work(ctx, &river.Job[tv.PackImportArgs]{
			JobRow: row, Args: tv.PackImportArgs{GrabID: config.DownloadID}})
	} else {
		var args workflow.Args
		if err := json.Unmarshal(row.EncodedArgs, &args); err != nil {
			t.Fatal(err)
		}
		job := &river.Job[workflow.Args]{JobRow: row, Args: args}
		fence, err := app.store.Claim(ctx, workSubject(args), row)
		if err != nil {
			t.Fatal(err)
		}
		err = (attempt{app: app, job: job, fence: fence}).run(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Fatalf("child returned before its crash checkpoint: %v", err)
}

func crashAfterRecord(t *testing.T, app *App, config checkpointProcessConfig) {
	t.Helper()
	ctx := t.Context()
	app.files = methodRoots{mediaRoots: app.files, methods: []placement.Method{config.Method}}
	f := &tvWorkerFixture{tvImportFixture: tvImportFixture{T: t, app: app}}
	if config.Pack {
		job := startPackImport(t, app.store, config.JobID, config.DownloadID)
		fence, err := app.store.Claim(ctx, "tv_pack_import:"+config.DownloadID, job.JobRow)
		f.must(err)
		row, err := downloadrow.ReadTVPack(ctx, app.store.Catalog, config.DownloadID)
		f.must(err)
		work := app.tvPacks().ImportAttempt(job, fence, row.Version)
		legacy := app.store.Catalog.TVPackPlacement.Query().OnlyX(ctx)
		f.must(work.Apply(ctx, legacy.ID, false))
		if config.Checkpoint == "cleaned" {
			plan, found, err := importing.LibraryMutation(ctx, app.store.Catalog, row.ID)
			f.must(err)
			if !found {
				t.Fatal("pack placement was not journalled")
			}
			f.must(importing.CleanPackImportOp(ctx, app.store, func(ctx context.Context, tx *store.Tx) error {
				return app.store.CheckFence(ctx, tx, fence, job.JobRow)
			}, row.ID, plan, func() error { return nil }))
		}
	} else {
		f.row = app.store.Catalog.Download.GetX(ctx, config.DownloadID)
		f.holdQueue()
		f.run(workflow.TVImportAction)
		if config.Checkpoint == "cleaned" {
			clean := f.start(importing.RetireCleanAction)
			f.must(importing.CleanRetired(ctx, app.store, f.row.ID, true, app.files,
				func(ctx context.Context, tx *store.Tx) error {
					return app.store.CheckFence(ctx, tx, clean.fence, clean.job.JobRow)
				}, func(context.Context, func(*store.Tx) error) error {
					return syscall.Kill(os.Getpid(), syscall.SIGKILL)
				}))
		}
	}
	f.must(syscall.Kill(os.Getpid(), syscall.SIGKILL))
	t.Fatal("child returned from SIGKILL")
}

func TestEpisodeAndPackJournalProcessReplay(t *testing.T) {
	for _, kind := range []string{"episode", "pack"} {
		t.Run(kind, func(t *testing.T) {
			for _, engine := range []string{"sqlite", "postgres"} {
				t.Run(engine, func(t *testing.T) {
					for _, checkpoint := range []string{"planned", "staged", "transformed", "retired", "committed", "recorded", "cleaned"} {
						t.Run(checkpoint, func(t *testing.T) {
							t.Parallel()
							dsn := ""
							if engine == "postgres" {
								dsn = storetest.PostgresDSN(t)
							}
							runEpisodeOrPackCheckpoint(t, dsn, checkpoint, placement.MethodCopy, kind == "pack", false)
						})
					}
				})
			}
		})
	}
}

func TestEpisodeReplacementJournalProcessReplay(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			t.Parallel()
			for _, method := range []placement.Method{placement.MethodRename, placement.MethodHardlink, placement.MethodCopy} {
				for _, checkpoint := range []string{"staged", "retired", "committed", "cleaned"} {
					t.Run(string(method)+"/"+checkpoint, func(t *testing.T) {
						t.Parallel()
						dsn := ""
						if engine == "postgres" {
							dsn = storetest.PostgresDSN(t)
						}
						runEpisodeOrPackCheckpoint(t, dsn, checkpoint, method, false, true)
					})
				}
			}
		})
	}
}

func runEpisodeOrPackCheckpoint(t *testing.T, dsn, checkpoint string, method placement.Method, pack, replaces bool) {
	t.Helper()
	db, err := store.ParseDatabaseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	var f *tvWorkerFixture
	var jobID int64
	var dst string
	if pack {
		var ctx context.Context
		f, ctx = readyPackFixture(t, db, 2)
		f.finish("Harbor.Signal.S01E02.mkv")
		incumbent := f.app.store.Catalog.CatalogFile.Query().OnlyX(t.Context())
		f.must(os.WriteFile(filepath.Join(f.library, filepath.FromSlash(incumbent.Path)), []byte("existing episode"), 0600))
		jobID = queueImportPack(t, f.app, ctx, f.pack.ID)
		_, plan := f.planPackImport(jobID)
		dst = filepath.Join(f.library, filepath.FromSlash(plan[0].LibraryPath))
	} else {
		fixture, _, row := journaledTVFixture(t, db)
		f = fixture
		if replaces {
			f.seedEpisodeFile(row.LibraryPath, "HDTV-1080p")
		}
		jobID = f.start(workflow.TVImportAction).job.ID
		dst = f.destination(row)
	}
	config := checkpointProcessConfig{App: f.web.config, DSN: dsn, Checkpoint: checkpoint,
		Method: method, DownloadID: f.marker(), JobID: jobID, Pack: pack}
	config.App.NZBFastOrigin, config.App.NZBFastKey, config.App.NZBFastKeepCompleted = f.nzbfastOrigin, "fixture-key", true
	raw, err := json.Marshal(config)
	f.must(err)
	path := filepath.Join(t.TempDir(), "child.json")
	f.must(os.WriteFile(path, raw, 0600))
	f.stopQueue()
	f.must(f.app.Close())

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestImportCheckpointProcess$")
	cmd.Env = append(os.Environ(), "BONNYREAD_CHECKPOINT_CHILD="+path)
	output, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("checkpoint subprocess: %v (%s)", err, output)
	}
	config.App.Database = db
	reopened, err := Open(t.Context(), config.App)
	f.must(err)
	f.app, f.web.core = reopened, reopened
	f.holdQueue()
	op := f.app.store.Catalog.ImportOp.Query().Where(importop.OwnerEQ(f.marker())).OnlyX(t.Context())
	if string(op.State) != checkpoint {
		t.Fatalf("process stopped at %s, want %s", op.State, checkpoint)
	}

	if replaces && (checkpoint == "retired" || checkpoint == "committed") {
		old := filepath.Join(f.library, placement.RetiredName(filepath.FromSlash(f.app.store.Catalog.Download.GetX(t.Context(), f.marker()).LibraryPath), f.marker()))
		if content, err := os.ReadFile(old); err != nil || string(content) != upgradeOldContent {
			t.Fatalf("original payload at %s = %q, %v", checkpoint, content, err)
		}
	}

	// The process is dead. Simulate expiry of only that attempt's keys to
	// exercise its successor without waiting for the real lease interval.
	_, err = f.app.store.State.DB.ExecContext(t.Context(), store.Bind(db.IsPostgres(),
		"UPDATE concurrency_slots SET lock_until_ms = 0 WHERE lock_holder LIKE ?"),
		"job:"+strconv.FormatInt(jobID, 10)+":%")
	f.must(err)

	f.app.keepCompleted = true
	f.app.files = methodRoots{mediaRoots: f.app.files, methods: []placement.Method{method}}
	if pack {
		job := startPackImport(t, f.app.store, jobID, f.pack.ID)
		f.must(tv.NewPackImportWorker(f.app.tvPacks).Work(f.workCtx, job))
		f.wantSlotCoverageAndPackFile(dst)
		source := filepath.Join(f.storage(), "Harbor.Signal.S01E02.mkv")
		if content, err := os.ReadFile(source); err != nil || string(content) != tvImportContent {
			t.Fatalf("retained pack payload = %q, %v", content, err)
		}
	} else {
		f.run(workflow.TVImportAction)
		f.run(importing.RetireCleanAction)
		f.wantSlot("complete", 1)
	}
	if row := f.app.store.Catalog.Download.GetX(t.Context(), f.marker()); row.Phase != download.PhaseImported {
		t.Fatalf("after restart: %s/%s", row.Phase, row.Detail)
	}
	if content, err := os.ReadFile(dst); err != nil || string(content) != tvImportContent {
		t.Fatalf("published payload = %q, %v", content, err)
	}
	stages, err := filepath.Glob(filepath.Join(filepath.Dir(dst), ".bonnyread-import-*.part"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) || len(stages) != 0 {
		t.Fatalf("partial files after replay = %v, %v", stages, err)
	}
}

func (f *tvWorkerFixture) wantSlotCoverageAndPackFile(destination string) {
	f.Helper()
	row := f.app.store.Catalog.TVPackPlacement.Query().OnlyX(f.Context())
	if row.FileID == nil || !row.Cleaned || filepath.Join(f.library, filepath.FromSlash(row.LibraryPath)) != destination {
		f.Fatalf("pack checkpoint did not settle: %v", row)
	}
	if got := pendingPackClaims(f.Context(), f.app.store.Catalog); got != 0 {
		f.Fatalf("pack kept %d claims after Record", got)
	}
}
