package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importreasonpolicy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

const (
	packFirst  = "Harbor.Signal.S01E01.mkv"
	packShared = "Harbor.Signal.S01E02E03.mkv"
	packLast   = "Harbor.Signal.S01E04.mkv"
)

func readyPackFixture(t *testing.T, database store.DatabaseConfig, count int, queues ...string) (*tvWorkerFixture, context.Context) {
	t.Helper()
	f, ctx := newTVPackFixtureEpisodes(t, database, count, queues...)
	// Seed the reached #127 state. Its submission tests drive real Observe
	// transitions against the same loopback NZBFast fixture.
	f.app.store.Catalog.Download.UpdateOneID(f.pack.ID).SetPhase(download.PhaseImporting).
		SetAddIntent(true).SetClientID("NZB-tv").SetDetail("history_settled").AddVersion(1).ExecX(ctx)
	f.finish(packFirst)
	return f, ctx
}

func queueImportPack(t *testing.T, app *App, ctx context.Context, id string) int64 {
	t.Helper()
	for range 2 {
		if err := app.enqueueTVPackImport(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Kinds((tv.PackImportArgs{}).Kind()))
	if err != nil || len(jobs.Jobs) != 1 || jobs.Jobs[0].Queue != workflow.IOQueue {
		t.Fatalf("expected one private import job: %v, %v", jobs, err)
	}
	return jobs.Jobs[0].ID
}

func startPackImport(t *testing.T, s *store.Store, jobID int64, grabID string) *river.Job[tv.PackImportArgs] {
	t.Helper()
	ctx := t.Context()
	_, err := s.State.DB.ExecContext(ctx, store.Bind(s.IsPostgres(),
		"UPDATE river_job SET state = 'running', attempt = attempt + 1, attempted_at = CURRENT_TIMESTAMP WHERE id = ?"), jobID)
	if err != nil {
		t.Fatal(err)
	}
	row, err := s.Queue.JobGet(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	return &river.Job[tv.PackImportArgs]{JobRow: row, Args: tv.PackImportArgs{GrabID: grabID}}
}

// pendingPackClaims counts the pending DownloadTargets: a pack's held claims,
// which are its gain episodes only (D30).
func pendingPackClaims(ctx context.Context, db *ent.Client) int {
	return db.DownloadTarget.Query().Where(downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).CountX(ctx)
}

func (f *tvWorkerFixture) planPackImport(jobID int64) (tv.PackImportAttempt, []*ent.TVPackPlacement) {
	f.Helper()
	s := f.app.store
	job := startPackImport(f.T, s, jobID, f.pack.ID)
	fence, err := s.Claim(f.Context(), "tv_pack_import:"+f.pack.ID, job.JobRow)
	f.must(err)
	row, err := downloadrow.ReadTVPack(f.Context(), s.Catalog, f.pack.ID)
	f.must(err)
	work := f.app.tvPacks().ImportAttempt(job, fence, row.Version)
	journal, err := work.Plan(f.workCtx, row)
	f.must(err)
	return work, journal
}

func TestTVPackImportPartialRestoreReplay(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := readyPackFixture(t, database, 4)
		s := f.app.store
		db := s.Catalog
		// Keep the reservation usable only if import restores the declared
		// language. The pack name itself carries no language tag.
		db.SeriesInfo.UpdateOneID(f.series).SetOriginalLanguage("eng").ExecX(ctx)
		format := db.CustomFormat.Create().SetName("Pack announcer").SaveX(ctx)
		db.CustomFormatCondition.Create().SetCustomFormatID(format.ID).SetName("Pack crew").
			SetType("uploader").SetRequired(true).SetPosition(0).SetPayload(model.ConditionPayload{Patterns: []string{"^PackCrew$"}}).ExecX(ctx)
		db.ProfileScore.Create().SetQualityProfileID(f.place.QualityProfileID).SetCustomFormatID(format.ID).SetDomain("tv").SetScore(10).ExecX(ctx)
		db.QualityProfile.UpdateOneID(f.place.QualityProfileID).SetLanguage("fr").SetMinCfScore(10).ExecX(ctx)
		incumbent := db.CatalogFile.Query().OnlyX(ctx)
		incumbentPath := filepath.Join(f.library, incumbent.Path)
		f.must(os.WriteFile(incumbentPath, []byte("original episode"), 0600))
		f.finish(packShared)
		f.finish(packLast)
		jobID := queueImportPack(t, f.app, ctx, f.pack.ID)
		// The job list exposes pack status to a system jobs reader.
		visible, err := f.app.getJob(ctx, httpapi.Call{JobID: strconv.FormatInt(jobID, 10)})
		f.must(err)
		var body gen.Job
		f.must(json.Unmarshal(visible.Body, &body))
		if body.Type != "tv_pack_import" || body.Target.Id != f.pack.ID {
			t.Fatalf("unexpected pack job: %+v", body)
		}
		work, journal := f.planPackImport(jobID)
		queueReads, historyReads := f.count("queue"), f.count("history")
		if len(journal) != 2 || len(journal[0].ItemSlotIds) != 2 || len(journal[1].ItemSlotIds) != 1 {
			t.Fatalf("unexpected journal: %v", journal)
		}
		// Commit one shared placement. Fail the second after publication and
		// after all its catalog writes, before the surrounding Tx commits.
		f.must(work.Apply(f.workCtx, journal[0].ID, false))
		f.must(work.Apply(f.workCtx, journal[0].ID, true))
		firstFile := db.CatalogFile.GetX(ctx, *db.TVPackPlacement.GetX(ctx, journal[0].ID).FileID)
		if err := f.app.DeleteLibraryFile(ctx, firstFile.ID, false); !errors.Is(err, importing.ErrFileImporting) {
			t.Fatalf("file in a partially recorded pack was deletable: %v", err)
		}
		if _, err := os.Stat(filepath.Join(f.library, firstFile.Path)); err != nil ||
			db.CatalogFile.GetX(ctx, firstFile.ID).QueryLinks().CountX(ctx) != 2 {
			t.Fatalf("refused deletion changed the pack file: %v", err)
		}
		last := journal[1]
		rolledBack := errors.New("synthetic rollback")
		attempt, err := work.PreparePlacement(ctx, last.ID)
		f.must(err)
		err = work.Transact(ctx, func(tx *store.Tx, row *ent.Download, snapshot *tv.PackImportSnapshot) error {
			if err := work.Record(ctx, tx, row, snapshot, attempt); err != nil {
				return err
			}
			return rolledBack
		})
		if !errors.Is(err, rolledBack) || db.CatalogFile.Query().CountX(ctx) != 2 ||
			db.TVPackPlacement.GetX(ctx, last.ID).FileID != nil ||
			db.ItemSlot.GetX(ctx, last.ItemSlotIds[0]).Coverage != itemslot.CoverageNone {
			t.Fatalf("second placement did not roll back: %v", err)
		}
		if err := work.Complete(f.workCtx); !errors.Is(err, tv.ErrPackOwnership) ||
			pendingPackClaims(ctx, db) != 3 {
			t.Fatalf("partially recorded pack released its claims: %v", err)
		}
		published := filepath.Join(f.library, filepath.FromSlash(last.LibraryPath))
		stages, err := filepath.Glob(filepath.Join(filepath.Dir(published), ".bonnyread-import-"+last.DownloadID+"-p*.part"))
		f.must(err)
		if len(stages) != 1 {
			t.Fatalf("expected one durable staged link, got %v", stages)
		}
		publishedInfo, err := os.Stat(published)
		f.must(err)
		stageInfo, err := os.Stat(stages[0])
		f.must(err)
		if !os.SameFile(publishedInfo, stageInfo) {
			t.Fatal("unrecorded placement lost its replay proof")
		}
		f.must(os.Remove(filepath.Join(f.storage(), packLast)))
		f.setPackClientState(tvAbsent)
		staleJob := startPackImport(t, s, jobID, f.pack.ID)
		_, err = s.Claim(ctx, work.Fence.Subject, staleJob.JobRow)
		f.must(err)
		if err := work.Apply(f.workCtx, last.ID, false); !errors.Is(err, store.ErrStaleClaim) {
			t.Fatalf("old attempt could replay: %v", err)
		}

		for _, sanitised := range []bool{true, false} {
			name := "full"
			if sanitised {
				name = "sanitised"
			}
			t.Run(name, func(t *testing.T) {
				target := restorePackCatalog(t, s, sanitised)
				// The restored queue registers only the TV pack workers, so the
				// replay keeps the completed NZBFast item instead of queuing cleanup.
				replay := &App{releaseParser: f.app.releaseParser, store: target, files: f.app.files, downloader: f.app.downloader,
					stateDir: t.TempDir(), downloadDir: f.app.downloadDir, keepCompleted: true}
				if sanitised {
					if err := replay.enqueueTVPackImport(ctx, f.pack.ID); !errors.Is(err, tv.ErrPackRestored) {
						t.Fatalf("sanitised restore resumed: %v", err)
					}
					return
				}
				workers := river.NewWorkers()
				gate := &tvGateWorker{running: make(chan context.Context, 1), release: make(chan struct{})}
				river.AddWorker(workers, gate)
				river.AddWorker(workers, tv.NewPackImportWorker(replay.tvPacks))
				f.must(target.ConfigureQueue(workers))
				_, err := target.Queue.Insert(ctx, tvGateArgs{}, nil)
				f.must(err)
				f.must(target.Queue.Start(ctx))
				defer func() {
					close(gate.release)
					f.must(target.Queue.Stop(ctx))
				}()
				var workerCtx context.Context
				gateCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				select {
				case workerCtx = <-gate.running:
				case <-gateCtx.Done():
					t.Fatal(gateCtx.Err())
				}
				id := queueImportPack(t, replay, ctx, f.pack.ID)
				worker := tv.NewPackImportWorker(replay.tvPacks)
				f.must(worker.Work(workerCtx, startPackImport(t, target, id, f.pack.ID)))
				// The handoff stops enqueuing after terminal completion.
				f.must(replay.enqueueTVPackImport(ctx, f.pack.ID))
				jobs, err := target.Queue.JobList(ctx, river.NewJobListParams().Kinds((tv.PackImportArgs{}).Kind()))
				f.must(err)
				if len(jobs.Jobs) != 1 {
					t.Fatal("completed import was enqueued again")
				}
				imports, err := tv.ReadPackJournal(ctx, target.Catalog, f.pack.ID)
				f.must(err)
				if len(imports) != 2 || target.Catalog.CatalogFile.Query().CountX(ctx) != 3 ||
					pendingPackClaims(ctx, target.Catalog) != 0 ||
					target.Catalog.Download.GetX(ctx, f.pack.ID).Phase != download.PhaseImported {
					t.Fatal("replay duplicated files or left the pack open")
				}
				for _, op := range imports {
					if op.FileID == nil || !op.Cleaned ||
						target.Catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(valueOf(op.FileID))).CountX(ctx) != len(op.ItemSlotIds) {
						t.Fatalf("invalid recorded placement: %v", op)
					}
					for _, slotID := range op.ItemSlotIds {
						if !target.Catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(*op.FileID),
							catalogfilelink.ItemSlotIDEQ(slotID)).ExistX(ctx) ||
							target.Catalog.ItemSlot.GetX(ctx, slotID).Coverage != itemslot.CoverageComplete {
							t.Fatalf("slot %d was not covered by file %d", slotID, *op.FileID)
						}
					}
					data, err := os.ReadFile(filepath.Join(f.library, filepath.FromSlash(op.LibraryPath)))
					if err != nil || string(data) != tvImportContent {
						t.Fatalf("imported contents: %q, %v", data, err)
					}
				}
				if _, err := os.Stat(stages[0]); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("replay left the staging link: %v", err)
				}
				nonGainSlot := f.pack.Edges.TvPack.OfferSnapshot.Targets[0].ItemSlotID
				if !target.Catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(incumbent.ID),
					catalogfilelink.ItemSlotIDEQ(nonGainSlot)).ExistX(ctx) {
					t.Fatal("replay changed the non-gaining episode link")
				}
				job, err := target.Queue.JobGet(ctx, id)
				f.must(err)
				if job.State != rivertype.JobStateCompleted || f.count("queue") != queueReads ||
					f.count("history") != historyReads || f.count("addfile") != 0 {
					t.Fatalf("replay contacted NZBFast or did not complete: %v, %v", job.State, f.requests)
				}
			})
		}
		data, err := os.ReadFile(incumbentPath)
		if err != nil || string(data) != "original episode" {
			t.Fatalf("non-gaining file changed: %q, %v", data, err)
		}
		for _, name := range []string{packFirst, packShared} {
			if _, err := os.Stat(filepath.Join(f.storage(), name)); err != nil {
				t.Fatalf("source was removed: %v", err)
			}
		}
	})
}

func restorePackCatalog(t *testing.T, source *store.Store, sanitised bool) *store.Store {
	t.Helper()
	ctx := t.Context()
	var database store.DatabaseConfig
	dialect := backup.DialectSQLite
	if source.IsPostgres() {
		database = store.PostgreSQL(storetest.PostgresDSN(t))
		dialect = backup.DialectPostgres
	}
	version, err := backup.CurrentSchemaVersion(ctx, source.State.DB)
	if err != nil {
		t.Fatal(err)
	}
	options := backup.LogicalOptions{Dialect: dialect, Meta: backup.Meta{SchemaVersion: version, AppVersion: "fixture", Node: "fixture"},
		Sanitised: sanitised, ConfirmSanitised: sanitised}
	path := filepath.Join(t.TempDir(), "pack.tar.zst")
	counts, err := backup.ExportLogical(ctx, source.State.DB, path, options)
	if err != nil || counts["tv_pack_placements"] != 2 {
		t.Fatalf("journal export: %v, %v", counts, err)
	}
	input, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	target, err := store.OpenConfigured(ctx, t.TempDir(), database, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { target.Close() })
	if _, _, err := backup.ImportLogical(ctx, target.State.DB, input, options); err != nil {
		t.Fatal(err)
	}
	return target
}

type editPackBeforeRecord struct{ mediaRoots }

func (roots editPackBeforeRecord) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	effect.Methods = []placement.Method{placement.MethodCopy}
	transfer, err := roots.mediaRoots.Commit(ctx, effect)
	if err != nil {
		return transfer, err
	}
	path := filepath.Join(effect.RootPath, effect.Destination)
	if err := os.WriteFile(path, []byte(strings.Repeat("x", len(tvImportContent))), 0600); err != nil {
		return transfer, err
	}
	stamp := time.Unix(2, 0)
	return transfer, os.Chtimes(path, stamp, stamp)
}

// TestTVPackImportRefusals checks that a pack import refusal writes no
// library file and keeps the claims. An error that stands for an import code
// goes through the reason policy (DLD-086): a user-class code blocks the
// pack with the code as detail, and a transient one snoozes the job. Any
// other error is returned for River's retry and the reservation's recovery.
func TestTVPackImportRefusals(t *testing.T) {
	for _, test := range []struct {
		name string
		want error
		// blocked or snoozed is the detail the reason policy records.
		blocked, snoozed importpipeline.Code
	}{
		{"wrong client marker", tv.ErrPackPayload, "", ""},
		{"wrong history storage", nil, "", ""},
		{"symlink source", nil, importpipeline.SourceNotAccessible, ""},
		{"partial payload", nil, importpipeline.PartialSeason, ""},
		{"mixed gain", nil, importpipeline.AmbiguousMatch, ""},
		{"invalid library marker", nil, "", importpipeline.RootFolderMissing},
		{"disabled requester after planning", tv.ErrPackUnavailable, "", ""},
		{"relocated placement after planning", tv.ErrPackStale, "", ""},
		{"foreign file with matching bytes after planning", nil, importpipeline.DestinationOccupied, ""},
		{"destination edited before record", nil, importpipeline.DestinationOccupied, ""},
		{"source edited after planning", nil, importpipeline.SourceNotAccessible, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := readyPackFixture(t, database, 2)
				s := f.app.store
				id := queueImportPack(t, f.app, ctx, f.pack.ID)
				video := "Harbor.Signal.S01E02.mkv"
				switch test.name {
				case "symlink source":
					path := filepath.Join(t.TempDir(), video)
					f.must(os.WriteFile(path, []byte(tvImportContent), 0600))
					f.must(os.Symlink(path, filepath.Join(f.storage(), video)))
				case "partial payload":
				case "mixed gain":
					f.must(os.Remove(filepath.Join(f.storage(), packFirst)))
					f.finish("Harbor.Signal.S01E01E02.mkv")
				default:
					f.finish(video)
				}
				var planned bool
				var existing string
				existingContent := tvImportContent
				switch test.name {
				case "wrong client marker":
					f.mu.Lock()
					f.historyMarker = uuid.NewString()
					f.mu.Unlock()
				case "wrong history storage":
					f.mu.Lock()
					f.historyStorage = t.TempDir()
					f.mu.Unlock()
				case "invalid library marker":
					f.must(os.WriteFile(filepath.Join(f.library, placement.RootMarker), []byte(uuid.NewString()+"\n"), 0600))
				case "disabled requester after planning", "relocated placement after planning", "foreign file with matching bytes after planning",
					"destination edited before record", "source edited after planning":
					_, ops := f.planPackImport(id)
					planned = true
					switch test.name {
					case "disabled requester after planning":
						s.Catalog.User.UpdateOneID(*f.pack.Edges.TvPack.RequesterID).SetDisabled(true).ExecX(ctx)
					case "relocated placement after planning":
						s.Catalog.TitleSlot.UpdateOneID(f.place.ID).SetPath("relocated").ExecX(ctx)
					case "source edited after planning":
						f.must(os.WriteFile(filepath.Join(f.storage(), video), []byte("different source"), 0600))
					case "destination edited before record":
						f.app.files = editPackBeforeRecord{f.app.files}
						existing = filepath.Join(f.library, filepath.FromSlash(ops[0].LibraryPath))
						existingContent = strings.Repeat("x", len(tvImportContent))
					case "foreign file with matching bytes after planning":
						existing = filepath.Join(f.library, filepath.FromSlash(ops[0].LibraryPath))
						f.must(os.MkdirAll(filepath.Dir(existing), 0700))
						f.must(os.WriteFile(existing, []byte(tvImportContent), 0600))
					}
				}
				err := (tv.NewPackImportWorker(f.app.tvPacks)).Work(f.workCtx, startPackImport(t, s, id, f.pack.ID))
				after, readErr := downloadrow.ReadTVPack(ctx, s.Catalog, f.pack.ID)
				f.must(readErr)
				switch {
				case test.blocked != "":
					if err != nil || after.Phase != download.PhaseImportBlocked || after.Detail != string(test.blocked) {
						t.Fatalf("expected import_blocked(%s), got %s(%s), %v", test.blocked, after.Phase, after.Detail, err)
					}
				case test.snoozed != "":
					requirePackSnooze(t, err)
					if after.Phase != download.PhaseImporting || after.Detail != string(test.snoozed) {
						t.Fatalf("expected a snoozed importing(%s), got %s(%s)", test.snoozed, after.Phase, after.Detail)
					}
				case err == nil || test.want != nil && !errors.Is(err, test.want):
					t.Fatalf("expected refusal %v, got %v", test.want, err)
				}
				journal, err := tv.ReadPackJournal(ctx, s.Catalog, f.pack.ID)
				f.must(err)
				if len(journal) != 0 && (!planned || len(journal) != 1 || journal[0].FileID != nil) ||
					s.Catalog.CatalogFile.Query().CountX(ctx) != 1 || pendingPackClaims(ctx, s.Catalog) != 1 {
					t.Fatalf("refusal wrote catalog files or released claims: %v", journal)
				}
				f.must(filepath.WalkDir(f.library, func(path string, entry fs.DirEntry, err error) error {
					if err == nil && !entry.IsDir() && entry.Name() != placement.RootMarker && path != existing {
						t.Errorf("refusal wrote %s", path)
					}
					return err
				}))
				if existing != "" {
					data, err := os.ReadFile(existing)
					if err != nil || string(data) != existingContent {
						t.Fatalf("existing file changed: %q, %v", data, err)
					}
				}
			})
		})
	}
}

func TestTVPackCompletionFencesAndRollback(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := readyPackFixture(t, database, 2)
		f.finish("Harbor.Signal.S01E02.mkv")
		s, db := f.app.store, f.app.store.Catalog
		jobID := queueImportPack(t, f.app, ctx, f.pack.ID)
		work, journal := f.planPackImport(jobID)
		op := journal[0]
		checkHeld := func(want error) {
			t.Helper()
			if err := work.Complete(f.workCtx); !errors.Is(err, want) {
				t.Fatalf("completion returned %v, want %v", err, want)
			}
			job, err := s.Queue.JobGet(ctx, jobID)
			f.must(err)
			if job.State != rivertype.JobStateRunning || pendingPackClaims(ctx, db) != 1 ||
				db.Download.GetX(ctx, f.pack.ID).Phase != download.PhaseImporting {
				t.Fatal("refused completion changed the job or released claims")
			}
		}
		checkHeld(tv.ErrPackOwnership) // An unrecorded placement proves nothing.
		f.must(work.Apply(f.workCtx, op.ID, false))
		checkHeld(tv.ErrPackOwnership) // The journal still requires cleanup.
		f.must(work.Apply(f.workCtx, op.ID, true))
		fileID := *db.TVPackPlacement.GetX(ctx, op.ID).FileID
		db.CatalogFile.UpdateOneID(fileID).SetSizeBytes(op.SizeBytes + 1).ExecX(ctx)
		checkHeld(tv.ErrPackOwnership)
		db.CatalogFile.UpdateOneID(fileID).SetSizeBytes(op.SizeBytes).ExecX(ctx)
		gain := op.ItemSlotIds[0]
		_, err := db.CatalogFileLink.Delete().Where(catalogfilelink.FileIDEQ(fileID)).Exec(ctx)
		f.must(err)
		checkHeld(tv.ErrPackOwnership) // Coverage alone cannot prove ownership.
		db.CatalogFileLink.Create().SetFileID(fileID).SetItemSlotID(gain).ExecX(ctx)
		db.ItemSlot.UpdateOneID(gain).SetCoverage(itemslot.CoverageNone).ExecX(ctx)
		checkHeld(tv.ErrPackOwnership)
		db.ItemSlot.UpdateOneID(gain).SetCoverage(itemslot.CoverageComplete).ExecX(ctx)

		newFence, err := s.Claim(ctx, work.Fence.Subject, work.Job.JobRow)
		f.must(err)
		checkHeld(store.ErrStaleClaim)
		work.Fence = newFence
		db.Download.UpdateOneID(f.pack.ID).AddVersion(1).ExecX(ctx)
		checkHeld(store.ErrStaleClaim)
		work.Version++

		// Only the gain episodes are targets, so only their slots are released
		// and invalidated (D30).
		versions := make(map[int64]int)
		for _, target := range f.pack.Edges.Targets {
			versions[target.ItemSlotID] = db.ItemSlot.GetX(ctx, target.ItemSlotID).Version
		}
		crash := errors.New("synthetic interruption before completion commit")
		err = store.Complete(f.workCtx, s, work.Fence, work.Job, func(tx *store.Tx) error {
			if err := work.Finish(ctx, tx); err != nil {
				return err
			}
			return crash
		})
		if !errors.Is(err, crash) || db.Download.GetX(ctx, f.pack.ID).Version != work.Version ||
			pendingPackClaims(ctx, db) != 1 {
			t.Fatalf("completion rollback lost claims or pack version: %v", err)
		}
		for id, version := range versions {
			if db.ItemSlot.GetX(ctx, id).Version != version {
				t.Fatal("completion rollback changed a slot version")
			}
		}
		// All placements are cleaned. The existing handoff can now complete a
		// rescued attempt or a legacy job that ended before finalization.
		f.must(f.app.enqueueTVPackImport(ctx, f.pack.ID))
		f.setPackClientState(tvAbsent)
		queueReads, historyReads := f.count("queue"), f.count("history")
		worker := tv.NewPackImportWorker(f.app.tvPacks)
		f.must(worker.Work(f.workCtx, startPackImport(t, s, jobID, f.pack.ID)))
		done, err := downloadrow.ReadTVPack(ctx, db, f.pack.ID)
		f.must(err)
		job, err := s.Queue.JobGet(ctx, jobID)
		f.must(err)
		// Completion imports each target with its file instead of deleting
		// the claims (D30, DLD-047).
		if done.Phase != download.PhaseImported || done.Detail != "library_files_recorded" ||
			done.Version != work.Version+1 || len(done.Edges.Targets) != 1 || len(done.Edges.TvPack.OfferSnapshot.Targets) != 2 ||
			done.Edges.Targets[0].Outcome != downloadtarget.OutcomeImported || valueOf(done.Edges.Targets[0].MediaFileID) != fileID ||
			job.State != rivertype.JobStateCompleted {
			t.Fatal("import completion did not commit with the job and release")
		}
		// NZBFast removes the imported pack with its data (DLD-104).
		if done.Removal == nil || *done.Removal != download.RemovalRemoveData {
			t.Fatalf("imported pack removal = %v", done.Removal)
		}
		for id, version := range versions {
			if db.ItemSlot.GetX(ctx, id).Version != version+1 {
				t.Fatal("completion did not invalidate the released slot version")
			}
		}
		// Terminal replay must leave a new pack's claim alone. A later
		// episode is missing while the original two retain their files.
		missingItem := db.Item.Create().SetKind(item.KindEpisode).SetTitle("Third").SetCleanTitle("third").
			SetSortKey(3).SetContainerID(f.info.SeasonID).SetCatalogState(item.CatalogStateComplete).SaveX(ctx)
		db.EpisodeInfo.Create().SetItemID(missingItem.ID).SetSeasonID(f.info.SeasonID).SetSeasonNumber(1).SetEpisodeNumber(3).ExecX(ctx)
		missing := db.ItemSlot.Create().SetItemID(missingItem.ID).SetTitleSlotID(f.slot.TitleSlotID).
			SetSlotDefinitionID(f.slot.SlotDefinitionID).SetMonitored(true).SaveX(ctx)
		offer := *done.Edges.TvPack.OfferSnapshot
		offer.Targets = slices.Clone(offer.Targets)
		for i := range offer.Targets {
			offer.Targets[i].Gain = false
		}
		offer.Targets = append(offer.Targets, model.TVPackTarget{ItemSlotID: missing.ID, Episode: 3, Gain: true})
		f.must(s.Transact(ctx, func(tx *store.Tx) error {
			_, err := tvcatalog.ClaimTVPackGrab(ctx, tx, 43, time.Now(), *done.Edges.TvPack.RequesterID, model.Release{
				ID: managed.ManagedResultID(f.indexerID, strings.Repeat("b", 64)), Title: done.ReleaseTitle,
				Protocol: model.ProtocolUsenet, NZBURL: done.NzbURL, TVPack: &offer,
			})
			return err
		}))
		replay, err := s.Queue.Insert(ctx, tv.PackImportArgs{GrabID: f.pack.ID}, nil)
		f.must(err)
		f.must(worker.Work(f.workCtx, startPackImport(t, s, replay.Job.ID, f.pack.ID)))
		f.must(f.app.enqueueTVPackImport(ctx, f.pack.ID))
		f.must(f.app.enqueueTVPackSubmission(ctx, f.pack.ID))
		jobs, err := s.Queue.JobList(ctx, river.NewJobListParams().Kinds((tv.PackImportArgs{}).Kind(), (tv.PackArgs{}).Kind()))
		f.must(err)
		// Only the new pack's gain claim is pending.
		if len(jobs.Jobs) != 2 || pendingPackClaims(ctx, db) != 1 ||
			db.Download.GetX(ctx, f.pack.ID).Version != done.Version ||
			f.count("queue") != queueReads || f.count("history") != historyReads || f.count("addfile") != 0 {
			t.Fatal("terminal replay changed state, enqueued work, or contacted NZBFast")
		}
	})
}

// A refusal whose reason policy action is fail fails the pack, rejects its
// targets with the code, blocklists the release and frees its gain slots
// (DLD-086, EVL-058).
func TestTVPackImportRefusalFails(t *testing.T) {
	for _, partial := range []bool{false, true} {
		t.Run(strconv.FormatBool(partial), func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				episodes, code := 2, importpipeline.PartialSeason
				if partial {
					episodes, code = 4, importpipeline.DestinationOccupied
				}
				f, ctx := readyPackFixture(t, database, episodes)
				s := f.app.store
				s.Catalog.ImportReasonPolicy.Create().SetID(string(code)).
					SetAction(importreasonpolicy.ActionFail).ExecX(ctx)
				id := queueImportPack(t, f.app, ctx, f.pack.ID)
				var recorded []int64
				if partial {
					f.finish(packShared)
					f.finish(packLast)
					work, plan := f.planPackImport(id)
					f.must(work.Apply(f.workCtx, plan[0].ID, false))
					f.must(work.Apply(f.workCtx, plan[0].ID, true))
					recorded = plan[0].ItemSlotIds
					destination := filepath.Join(f.library, filepath.FromSlash(plan[1].LibraryPath))
					f.must(os.MkdirAll(filepath.Dir(destination), 0700))
					f.must(os.WriteFile(destination, []byte("foreign destination"), 0600))
				}
				f.must((tv.NewPackImportWorker(f.app.tvPacks)).Work(f.workCtx, startPackImport(t, s, id, f.pack.ID)))
				row, err := downloadrow.ReadTVPack(ctx, s.Catalog, f.pack.ID)
				f.must(err)
				if row.Phase != download.PhaseFailed || row.Detail != string(code) {
					t.Fatalf("pack is %s(%s)", row.Phase, row.Detail)
				}
				if partial {
					wantDownloadNotice(t, s.Catalog, row.ID, contract.DownloadFailed, "Episode 2: Imported",
						"Episode 3: Imported", "Episode 4: Not imported. The destination is already occupied.")
					notices := downloadNotices(t, s.Catalog, row.ID, contract.FileImported)
					if len(notices) != 1 || !notices[0].RefreshOnly {
						t.Fatal("a failure with recorded files must queue one refresh without a second message")
					}
				} else {
					wantDownloadNotice(t, s.Catalog, row.ID, contract.DownloadFailed, "Episode 2: Not imported")
				}
				for _, target := range row.Edges.Targets {
					search := s.Catalog.SearchIntent.Query().Where(searchintent.ItemIDEQ(target.ItemID),
						searchintent.LaneEQ(searchintent.LaneRedownload)).ExistX(ctx)
					if slices.Contains(recorded, target.ItemSlotID) {
						if target.Outcome != downloadtarget.OutcomeImported || target.MediaFileID == nil || search {
							t.Fatalf("recorded target %d: outcome=%s, redownload=%t", target.ID, target.Outcome, search)
						}
					} else if target.Outcome != downloadtarget.OutcomeRejected || valueOf(target.Reason) != string(code) || !search {
						t.Fatalf("refused target %d: outcome=%s(%v), redownload=%t", target.ID, target.Outcome, target.Reason, search)
					}
				}
				if pendingPackClaims(ctx, s.Catalog) != 0 || !s.Catalog.Blocklist.Query().ExistX(ctx) {
					t.Fatal("the failed pack kept its claims or was not blocklisted")
				}
				if row.Removal == nil || *row.Removal != download.RemovalRemove {
					t.Fatal("the failed pack did not keep its settled payload while removing NZBFast history")
				}
			})
		})
	}
}

func TestTVPackImportAdoptsLegacyPublishedStage(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		t.Parallel()
		f, ctx := readyPackFixture(t, database, 4)
		f.finish(packShared)
		f.finish(packLast)
		jobID := queueImportPack(t, f.app, ctx, f.pack.ID)
		work, plan := f.planPackImport(jobID)
		f.must(work.Apply(f.workCtx, plan[0].ID, false))
		f.must(work.Apply(f.workCtx, plan[0].ID, true))
		// A release predating ImportOp has only the compatibility rows and
		// legacy file names. Seed the old journal layout with SQL.
		_, err := f.app.store.State.DB.ExecContext(ctx, store.Bind(f.app.store.IsPostgres(),
			"DELETE FROM import_ops WHERE owner = ?"), f.pack.ID)
		f.must(err)
		op := plan[1]
		final := filepath.Join(f.library, filepath.FromSlash(op.LibraryPath))
		stage := filepath.Join(filepath.Dir(final), ".bonnyread-import-"+op.ID.String()+".pack.part")
		f.must(os.MkdirAll(filepath.Dir(final), 0755))
		f.must(os.WriteFile(stage, []byte(tvImportContent), 0600))
		f.must(os.Link(stage, final))
		published, err := os.Stat(final)
		f.must(err)

		f.app.keepCompleted = true
		f.must(tv.NewPackImportWorker(f.app.tvPacks).Work(f.workCtx, startPackImport(t, f.app.store, jobID, f.pack.ID)))
		stored := f.app.store.Catalog.TVPackPlacement.GetX(ctx, op.ID)
		if stored.FileID == nil || !stored.Cleaned {
			t.Fatalf("legacy pack placement remains unfinished: %v", stored)
		}
		replayed, err := os.Stat(final)
		if err != nil || !os.SameFile(published, replayed) {
			t.Fatalf("legacy published file changed: %v", err)
		}
		if _, err := os.Stat(stage); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("legacy witness remains after Record: %v", err)
		}
	})
}
