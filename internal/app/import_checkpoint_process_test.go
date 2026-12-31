//go:build unix

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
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
	if config.Checkpoint == "recorded" || config.Checkpoint == "cleaned" || config.Checkpoint == "done" {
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
		pack, err := tv.ReadPackJournal(ctx, app.store.Catalog, row.ID)
		f.must(err)
		legacy := pack[0]
		f.must(work.Apply(ctx, legacy.ID, false))
		if config.Checkpoint == "done" {
			f.must(work.Apply(ctx, legacy.ID, true))
		}
		if config.Checkpoint == "cleaned" {
			recorded := app.store.Catalog.ImportOp.Query().Where(importop.OwnerEQ(row.ID), importop.StateEQ(importop.StateRecorded)).OnlyX(ctx)
			var plan importing.ImportOpPlan
			f.must(json.Unmarshal(recorded.Plan, &plan))
			f.must(importing.CleanPackImportOp(ctx, app.store, func(ctx context.Context, tx *store.Tx) error {
				return app.store.CheckFence(ctx, tx, fence, job.JobRow)
			}, row.ID, plan, func() error {
				target := app.store.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID),
					downloadtarget.ItemSlotIDEQ(legacy.ItemSlotIds[0])).OnlyX(ctx)
				return importing.CleanRetirement(ctx, app.store.Catalog, plan.EffectID, target.Retire)
			}))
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
					return killImportProcess()
				}))
		}
	}
	f.must(killImportProcess())
	t.Fatal("child returned from SIGKILL")
}

func TestEpisodeAndPackJournalProcessReplay(t *testing.T) {
	for _, kind := range []string{"episode", "pack"} {
		t.Run(kind, func(t *testing.T) {
			for _, engine := range []string{"sqlite", "postgres"} {
				t.Run(engine, func(t *testing.T) {
					methods := []placement.Method{placement.MethodCopy}
					checkpoints := []string{"planned", "staged", "transformed", "retired", "committed", "recorded", "cleaned"}
					if kind == "pack" {
						methods = append(methods, placement.MethodHardlink)
						checkpoints = append(checkpoints, "done")
					}
					for _, method := range methods {
						for _, checkpoint := range checkpoints {
							t.Run(string(method)+"/"+checkpoint, func(t *testing.T) {
								t.Parallel()
								dsn := ""
								if engine == "postgres" {
									dsn = storetest.PostgresDSN(t)
								}
								runEpisodeOrPackCheckpoint(t, dsn, checkpoint, method, kind == "pack", false)
							})
						}
					}
					if kind == "pack" {
						for _, interruption := range []string{"missing_job", "root_unavailable", "foreign_destination"} {
							t.Run(interruption, func(t *testing.T) {
								t.Parallel()
								dsn := ""
								if engine == "postgres" {
									dsn = storetest.PostgresDSN(t)
								}
								runEpisodeOrPackCheckpoint(t, dsn, "committed", placement.MethodCopy, true, false, interruption)
							})
						}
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

func TestPackUpgradeJournalProcessReplay(t *testing.T) {
	for _, checkpoint := range []string{"planned", "staged", "transformed", "retired", "committed", "recorded", "cleaned", "done"} {
		t.Run(checkpoint, func(t *testing.T) {
			for _, engine := range []string{"sqlite", "postgres"} {
				t.Run(engine, func(t *testing.T) {
					dsn := ""
					if engine == "postgres" {
						dsn = storetest.PostgresDSN(t)
					}
					runEpisodeOrPackCheckpoint(t, dsn, checkpoint, placement.MethodCopy, true, true)
				})
			}
		})
	}
}

// The OS can report a subprocess as exited before releasing its writer
// lock. Wait for that lock alone; any other startup failure is a test error.
func reopenCheckpointApp(t *testing.T, config Config) *App {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		app, err := Open(t.Context(), config)
		if err == nil {
			return app
		}
		if !errors.Is(err, storage.ErrWriterActive) || time.Now().After(deadline) {
			t.Fatalf("reopen checkpoint app: %v", err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func runEpisodeOrPackCheckpoint(t *testing.T, dsn, checkpoint string, method placement.Method, pack, replaces bool, interruptions ...string) {
	t.Helper()
	db, err := store.ParseDatabaseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	var f *tvWorkerFixture
	var jobID int64
	var dst, oldPath, bin string
	if pack {
		var ctx context.Context
		f, ctx = readyPackFixture(t, db, 4)
		for episode := 2; episode <= 4; episode++ {
			f.finish(fmt.Sprintf("Harbor.Signal.S01E%02d.mkv", episode))
		}
		incumbent := f.app.store.Catalog.CatalogFile.Query().OnlyX(t.Context())
		f.must(os.WriteFile(filepath.Join(f.library, filepath.FromSlash(incumbent.Path)), []byte("existing episode"), 0600))
		if replaces {
			bin = f.setRecycleBin()
			old := f.seedEpisodeFile(filepath.Join(f.place.Path, "Harbor.Signal.S01E02.720p.HDTV.mkv"), "HDTV-720p")
			oldPath = old.Path
		}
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
	reopened := reopenCheckpointApp(t, config.App)
	f.app, f.web.core = reopened, reopened
	f.holdQueue()
	query := f.app.store.Catalog.ImportOp.Query().Where(importop.OwnerEQ(f.marker()))
	if pack && checkpoint != "planned" {
		query.Where(importop.StateNEQ(importop.StatePlanned))
	}
	op := query.FirstX(t.Context())
	if string(op.State) != checkpoint {
		t.Fatalf("process stopped at %s, want %s", op.State, checkpoint)
	}

	if replaces && (checkpoint == "retired" || checkpoint == "committed") {
		effectID := f.marker()
		if pack {
			effectID += "-p0"
		} else {
			oldPath = f.app.store.Catalog.Download.GetX(t.Context(), f.marker()).LibraryPath
		}
		old := filepath.Join(f.library, placement.RetiredName(filepath.FromSlash(oldPath), effectID))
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
		ctx := t.Context()
		db := f.app.store.Catalog
		resume := func() error {
			job := startPackImport(t, f.app.store, jobID, f.pack.ID)
			return tv.NewPackImportWorker(f.app.tvPacks).Work(f.workCtx, job)
		}
		for _, interruption := range interruptions {
			switch interruption {
			case "missing_job", "root_unavailable":
				_, err := f.app.store.State.DB.ExecContext(ctx, store.Bind(f.app.store.IsPostgres(),
					"DELETE FROM river_job WHERE id = ?"), jobID)
				f.must(err)
				f.must(f.recoverImports())
				f.must(f.recoverImports()) // Only one live successor.
				jobs := f.packRecoveryJobs()
				if len(jobs) != 1 || jobs[0].ID == jobID {
					t.Fatalf("startup recovery jobs = %v", jobs)
				}
				jobID = jobs[0].ID
				if interruption == "root_unavailable" {
					now := time.Now()
					f.app.credentials.SetClockForTest(func() time.Time { return now })
					marker := filepath.Join(f.library, placement.RootMarker)
					f.must(os.Rename(marker, marker+".away"))
					if wait := requirePackSnooze(t, resume()).Duration; wait != time.Minute {
						t.Fatalf("first backoff = %s", wait)
					}
					f.stopQueue()
					f.must(f.app.Close())
					reopened := reopenCheckpointApp(t, config.App)
					f.app, f.web.core = reopened, reopened
					f.holdQueue()
					now = now.Add(30 * time.Second)
					f.app.credentials.SetClockForTest(func() time.Time { return now })
					f.app.files = methodRoots{mediaRoots: f.app.files, methods: []placement.Method{method}}
					db = f.app.store.Catalog
					_, err = f.app.store.State.DB.ExecContext(ctx, store.Bind(f.app.store.IsPostgres(),
						"DELETE FROM river_job WHERE id = ?"), jobID)
					f.must(err)
					f.must(f.recoverImports())
					recovered := f.packRecoveryJobs()[0]
					if recovered.ID == jobID || recovered.ScheduledAt.Sub(now).Round(time.Second) != 30*time.Second {
						t.Fatalf("replacement job schedule = %v, now %v", recovered.ScheduledAt, now)
					}
					jobID = recovered.ID
					if wait := requirePackSnooze(t, resume()).Duration; wait != 30*time.Second {
						t.Fatalf("restored backoff = %s", wait)
					}
					now = now.Add(30 * time.Second)
					if wait := requirePackSnooze(t, resume()).Duration; wait != 5*time.Minute {
						t.Fatalf("second backoff = %s", wait)
					}
					retries := db.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(f.pack.ID),
						downloadevent.TypeEQ("pack_import_retry")).Order(downloadevent.ByID()).AllX(ctx)
					if len(retries) != 2 {
						t.Fatalf("retry clock records = %d, want two", len(retries))
					}
					var policyClock struct {
						Started  time.Time
						Next     time.Time
						Attempts int
					}
					f.must(json.Unmarshal(retries[1].Data, &policyClock))
					if policyClock.Attempts != 2 || now.Sub(policyClock.Started) != time.Minute || policyClock.Next.Sub(now) != 5*time.Minute {
						t.Fatalf("restored retry clock = %+v", policyClock)
					}
					f.must(os.Rename(marker+".away", marker))
					now = now.Add(5 * time.Minute)
				}
			case "foreign_destination":
				// Different inode with identical content. Keep the foreign file
				// and undo the pack's unrecorded staging link.
				f.must(os.Remove(dst))
				f.must(os.WriteFile(dst, []byte(tvImportContent), 0600))
				foreign, err := os.Stat(dst)
				f.must(err)
				f.must(resume())
				row := f.currentPack()
				if row.Phase != download.PhaseImportBlocked || row.Detail != "DestinationOccupied" {
					t.Fatalf("foreign path yielded %s(%s)", row.Phase, row.Detail)
				}
				current, err := os.Stat(dst)
				f.must(err)
				if !os.SameFile(foreign, current) {
					t.Fatal("recovery replaced the foreign destination")
				}
				stages, err := filepath.Glob(filepath.Join(filepath.Dir(dst), ".bonnyread-import-*.part"))
				f.must(err)
				if len(stages) != 0 {
					t.Fatalf("refusal left stages: %v", stages)
				}
				f.must(os.Remove(dst))
				f.web.handler, err = httpapi.New(f.app, identityOrigin)
				f.must(err)
				web := f.http()
				web.expect(f.retryPack(web, row.Version, web.owner), http.StatusAccepted, "")
				submission := f.packRecoveryJobs()[0]
				job := f.startPack(submission.ID)
				f.must(json.Unmarshal(submission.EncodedArgs, &job.Args))
				f.must(tv.NewPackWorker(f.app.tvPacks).Work(f.workCtx, job))
				jobID = f.packRecoveryJobs()[0].ID
			}
		}
		f.must(resume())
		f.wantSlotCoverageAndPackFile(dst)
		if got := db.CatalogFile.Query().Where(catalogfile.DownloadIDEQ(f.pack.ID),
			catalogfile.TransferEQ(catalogfile.Transfer(method))).CountX(ctx); got != 3 {
			t.Fatalf("files placed by %s = %d, want three", method, got)
		}
		if got := db.CatalogFile.Query().CountX(ctx); got != 4 {
			t.Fatalf("recorded files = %d, want three pack files and the incumbent", got)
		}
		if replaces {
			owner := db.User.Query().OnlyX(ctx)
			principal, err := f.app.credentials.PrincipalFor(ctx, owner, "", "")
			f.must(err)
			view := gen.DownloadTargetsViewHistory
			history, err := f.app.ListDownloadTargets(httpapi.WithPrincipal(ctx, principal), gen.ListDownloadTargetsParams{View: &view})
			f.must(err)
			for _, target := range history.Items {
				wantsUpgrade := target.ItemId == strconv.FormatInt(f.slot.ItemID, 10)
				if (target.Detail == "library_file_upgraded") != wantsUpgrade {
					t.Fatalf("unexpected episode history: %+v", target)
				}
			}
			if len(history.Items) != 3 {
				t.Fatalf("expected history for all three gains, got %v", history.Items)
			}
			source := wantDownloadNotice(t, db, f.pack.ID, contract.FileImported, "Episode 2: Upgraded", "HDTV-720p", oldPath)
			envelope := contract.NewEnvelope(contract.FileImported, contract.Instance{}, source, time.Now())
			paths, err := notify.RefreshPaths(ctx, db, envelope)
			f.must(err)
			if len(paths) != 2 || !paths[0].Folder || !paths[1].Deleted || paths[1].Path != filepath.ToSlash(filepath.Join(f.library, oldPath)) {
				t.Fatalf("upgrade refresh paths = %+v", paths)
			}
			entry := db.RecycleEntry.Query().OnlyX(ctx)
			if !strings.HasPrefix(entry.BinPath, bin) {
				t.Fatalf("wrong recycle path %s", entry.BinPath)
			}
			content, err := os.ReadFile(entry.BinPath)
			f.must(err)
			if string(content) != upgradeOldContent {
				t.Fatalf("recycled file = %q", content)
			}
		} else {
			wantPackRefreshPath(t, db, f.pack.ID, filepath.Join(f.library, f.pack.Edges.TvPack.PlacementPath))
		}
		for episode := 2; episode <= 4; episode++ {
			source := filepath.Join(f.storage(), fmt.Sprintf("Harbor.Signal.S01E%02d.mkv", episode))
			if content, err := os.ReadFile(source); err != nil || string(content) != tvImportContent {
				t.Fatalf("retained pack payload = %q, %v", content, err)
			}
		}
		if got := db.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(f.pack.ID),
			downloadtarget.OutcomeEQ(downloadtarget.OutcomeImported)).CountX(ctx); got != 3 {
			t.Fatalf("imported targets = %d, want three", got)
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
	rows, err := tv.ReadPackJournal(f.Context(), f.app.store.Catalog, f.pack.ID)
	f.must(err)
	for i, row := range rows {
		name := filepath.Join(f.library, filepath.FromSlash(row.LibraryPath))
		if row.FileID == nil || !row.Cleaned || i == 0 && name != destination {
			f.Fatalf("pack checkpoint did not settle: %v", row)
		}
		if data, err := os.ReadFile(name); err != nil || string(data) != tvImportContent {
			f.Fatalf("pack destination %s: %q, %v", name, data, err)
		}
	}
	f.must(filepath.WalkDir(f.library, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(entry.Name(), ".bonnyread-import-") {
			f.Errorf("orphan pack stage: %s", path)
		}
		return err
	}))
	if got := pendingPackClaims(f.Context(), f.app.store.Catalog); got != 0 {
		f.Fatalf("pack kept %d claims after Record", got)
	}
}
