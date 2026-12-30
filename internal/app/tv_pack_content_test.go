package app

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importreasonpolicy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

func TestTVPackContentChecks(t *testing.T) {
	const second = "Harbor.Signal.S01E02.mkv"
	const third = "Harbor.Signal.S01E03.mkv"
	for _, test := range []struct {
		name, extra, detail string
		phase               download.Phase
		probes              int
	}{
		{name: "dangerous at top level", extra: "notes.lnk", phase: download.PhaseFailed, detail: string(importpipeline.DangerousFile)},
		{name: "dangerous in sample folder", extra: "Samples/notes.hta", phase: download.PhaseFailed, detail: string(importpipeline.DangerousFile)},
		{name: "fake video extension", extra: third + ".exe", phase: download.PhaseFailed, detail: string(importpipeline.ExecutableFile)},
		{name: "separate sample", extra: "Samples/" + third, phase: download.PhaseImported, detail: "library_files_recorded", probes: 2},
		{name: "sample replaces wanted video", phase: download.PhaseFailed, detail: importing.SampleOnlyDetail, probes: 2},
		{name: "unreadable runtime accepted", phase: download.PhaseImported, detail: "library_files_recorded", probes: 2},
		{name: "unreadable runtime blocked", phase: download.PhaseImportBlocked, detail: string(importpipeline.SampleIndeterminate), probes: 2},
		{name: "missing ffprobe", phase: download.PhaseImporting, detail: importing.ProbeToolMissingDetail},
	} {
		t.Run(test.name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, ctx := readyPackFixture(t, database, 3)
				f.finish(second)
				f.finish(third)
				s, db := f.app.store, f.app.store.Catalog
				if test.extra != "" {
					extra := filepath.Join(f.storage(), test.extra)
					f.must(os.MkdirAll(filepath.Dir(extra), 0700))
					f.must(os.WriteFile(extra, []byte(tvImportContent), 0600))
				}
				var reason importpipeline.Code
				if test.phase == download.PhaseFailed {
					var ok bool
					reason, ok = importpipeline.DetailCode(test.detail)
					if !ok || importpipeline.DefaultClass(reason) != importpipeline.ClassContentBlocked {
						t.Fatalf("unexpected content reason %q", reason)
					}
				}
				if test.detail == importing.SampleOnlyDetail {
					// 6 minutes passes a half-hour episode but fails a
					// 42-minute episode, the fixture runtime for episode 3.
					db.Item.UpdateOneID(f.slot.ItemID).SetRuntimeMin(30).ExecX(ctx)
					// The automatic reservation has no interactive provenance.
					update := db.TVPackDownload.UpdateOneID(f.pack.Edges.TvPack.ID)
					update.Mutation().ClearRequesterID()
					update.Mutation().ClearSearchJobID()
					update.Mutation().ClearSearchCreatedAt()
					update.ExecX(ctx)
				}
				if test.phase == download.PhaseImportBlocked {
					db.ImportReasonPolicy.Create().SetID(test.detail).SetAction(importreasonpolicy.ActionBlock).ExecX(ctx)
				}
				var probed []string
				prober := catalogSubtitleProber(func(ctx context.Context, path string) (libraryscan.MediaInfo, error) {
					probed = append(probed, filepath.Base(path))
					switch {
					case test.name == "separate sample":
						// The catalog must remain writable during the probe.
						writeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
						defer cancel()
						f.must(s.Transact(writeCtx, func(tx *store.Tx) error {
							return tx.Catalog.DownloadEvent.Create().SetDownloadID(f.pack.ID).SetType("test_probe").Exec(writeCtx)
						}))
					case test.detail == importing.SampleOnlyDetail:
						return libraryscan.MediaInfo{RuntimeSeconds: 360}, nil
					case test.name == "unreadable runtime accepted" && filepath.Base(path) == third:
						return unreadableProber{}.Probe(ctx, path)
					case test.phase == download.PhaseImportBlocked && filepath.Base(path) == third:
						return libraryscan.MediaInfo{}, nil
					}
					return libraryscan.MediaInfo{RuntimeSeconds: 2520}, nil
				})
				f.app.scans.SetImportProber(prober)
				if test.phase == download.PhaseImporting {
					f.app.scans.SetImportProber(nil)
				}
				id := queueImportPack(t, f.app, ctx, f.pack.ID)
				worker := tv.NewPackImportWorker(f.app.tvPacks)
				run := func(id int64) error {
					return worker.Work(f.workCtx, startPackImport(t, s, id, f.pack.ID))
				}
				if err := run(id); test.phase == download.PhaseImporting {
					requirePackSnooze(t, err)
				} else {
					f.must(err)
				}
				row := f.currentPack()
				if row.Phase != test.phase || row.Detail != test.detail || len(probed) != test.probes {
					t.Fatalf("pack is %s(%s), probed %v", row.Phase, row.Detail, probed)
				}
				if test.phase == download.PhaseImported {
					if db.CatalogFile.Query().CountX(ctx) != 3 {
						t.Fatal("pack did not place exactly the two wanted videos")
					}
					if test.name == "unreadable runtime accepted" {
						wantPackSampleOverride(t, f)
					}
					return
				}

				f.wantLibraryUntouched()
				journal, err := tv.ReadPackJournal(ctx, db, row.ID)
				f.must(err)
				if len(journal) != 0 || db.CatalogFile.Query().CountX(ctx) != 1 {
					t.Fatal("refused pack recorded a library placement")
				}
				for _, target := range row.Edges.Targets {
					if test.phase == download.PhaseFailed {
						wantTarget(t, target, downloadtarget.OutcomeRejected, string(reason))
					} else {
						wantTarget(t, target, downloadtarget.OutcomePending, "")
					}
				}
				switch test.phase {
				case download.PhaseFailed:
					if !db.Blocklist.Query().ExistX(ctx) {
						t.Fatal("failed release was not blocklisted")
					}
					if count := db.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneRedownload)).CountX(ctx); count != 2 {
						t.Fatalf("redownload search intents = %d, want two released targets", count)
					}
				case download.PhaseImportBlocked:
					// Accept the cached no-duration result and retry through the
					// same endpoint the operator uses, on a node without ffprobe.
					db.ImportReasonPolicy.UpdateOneID(test.detail).SetAction(importreasonpolicy.ActionAccept).ExecX(ctx)
					f.app.scans.SetImportProber(nil)
					web := f.http()
					web.expect(f.retryPack(web, row.Version, web.owner), http.StatusAccepted, "")
					observation := f.startPack(f.packRecoveryJobs()[0].ID)
					f.must(json.Unmarshal(observation.EncodedArgs, &observation.Args))
					f.must(tv.NewPackWorker(f.app.tvPacks).Work(f.workCtx, observation))
					f.must(run(f.packRecoveryJobs()[0].ID))
					if f.currentPack().Phase != download.PhaseImported {
						t.Fatal("retry did not use the cached runtimes")
					}
					wantPackSampleOverride(t, f)
				case download.PhaseImporting:
					waiting, err := f.app.probeWaitingImports(ctx)
					f.must(err)
					if len(waiting) != 1 {
						t.Fatalf("ffprobe waiting queues = %v", waiting)
					}
				}
			})
		})
	}
}

func TestTVPackRechecksContentBeforeResumingSavedPlan(t *testing.T) {
	const second = "Harbor.Signal.S01E02.mkv"
	const third = "Harbor.Signal.S01E03.mkv"
	for _, tc := range []struct {
		name   string
		detail string
	}{
		{name: "dangerous sidecar", detail: string(importpipeline.DangerousFile)},
		{name: "short replacement video", detail: importing.SampleOnlyDetail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, ctx := readyPackFixture(t, store.DatabaseConfig{}, 3)
			f.finish(second)
			f.finish(third)
			probeRuntime := float64(2520)
			f.app.scans.SetImportProber(catalogSubtitleProber(func(context.Context, string) (libraryscan.MediaInfo, error) {
				return libraryscan.MediaInfo{RuntimeSeconds: probeRuntime}, nil
			}))
			id := queueImportPack(t, f.app, ctx, f.pack.ID)
			_, saved := f.planPackImport(id)
			if len(saved) != 2 {
				t.Fatalf("saved placements = %d, want 2", len(saved))
			}
			if tc.detail == importing.SampleOnlyDetail {
				probeRuntime = 60
				f.must(os.WriteFile(filepath.Join(f.storage(), third), []byte("replacement source video"), 0600))
			} else {
				f.must(os.WriteFile(filepath.Join(f.storage(), "sidecar.lnk"), []byte("unexpected file"), 0600))
			}
			worker := tv.NewPackImportWorker(f.app.tvPacks)
			f.must(worker.Work(f.workCtx, startPackImport(t, f.app.store, id, f.pack.ID)))
			row := f.currentPack()
			if row.Phase != download.PhaseFailed || row.Detail != tc.detail {
				t.Fatalf("pack is %s(%s), want failed(%s)", row.Phase, row.Detail, tc.detail)
			}
			journal := f.app.store.Catalog.ImportOp.Query().Where(importop.OwnerEQ(row.ID)).AllX(ctx)
			if len(journal) != len(saved) {
				t.Fatalf("import operations = %d, want %d", len(journal), len(saved))
			}
			for _, op := range journal {
				if op.State != importop.StatePlanned || len(op.Evidence) != 0 {
					t.Fatalf("refused content advanced the filesystem journal: %s/%s", op.ID, op.State)
				}
			}
			f.wantLibraryUntouched()
		})
	}
}

func wantPackSampleOverride(t *testing.T, f *tvWorkerFixture) {
	t.Helper()
	events := f.app.store.Catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(f.pack.ID),
		downloadevent.TypeEQ("import_override_accepted"), downloadevent.ReasonEQ(string(importpipeline.SampleIndeterminate)))
	if count := events.CountX(f.Context()); count != 1 {
		t.Fatalf("recorded sample overrides = %d, want 1", count)
	}
}
