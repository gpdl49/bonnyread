package app

import (
	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/subtitle"
)

// importRoots counts placements and can stop one after it was published.
type importRoots struct {
	mediaRoots
	commits   int
	interrupt error
}

func (roots *importRoots) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	roots.commits++
	transfer, err := roots.mediaRoots.Commit(ctx, effect)
	if err != nil {
		return transfer, err
	}
	err = roots.interrupt
	roots.interrupt = nil
	return transfer, err
}

// journaledTVFixture returns a fixture whose download waits for its import job.
func journaledTVFixture(t *testing.T, database store.DatabaseConfig) (*tvWorkerFixture, *importRoots, *ent.Download) {
	t.Helper()
	f := newTVWorkerFixture(t, database)
	roots := &importRoots{mediaRoots: f.app.files}
	f.app.files = roots
	f.run(workflow.TVSubmitAction)
	f.finish(tvImportFile)
	f.run(workflow.TVObserveAction)
	return f, roots, f.want(download.PhaseImporting, "history_settled")
}

func (f *tvWorkerFixture) destination(row *ent.Download) string {
	return filepath.Join(f.library, filepath.FromSlash(row.LibraryPath))
}

func (f *tvWorkerFixture) wantSlot(coverage itemslot.Coverage, files int) {
	f.Helper()
	catalog := f.app.store.Catalog
	if slot := catalog.ItemSlot.GetX(f.Context(), f.slot.ID); slot.Coverage != coverage {
		f.Errorf("slot coverage = %s, want %s", slot.Coverage, coverage)
	}
	if count, links := catalog.CatalogFile.Query().CountX(f.Context()), catalog.CatalogFileLink.Query().CountX(f.Context()); count != files || links != files {
		f.Errorf("%d files and %d links, want %d of each", count, links, files)
	}
	if count := len(testMovieFiles(f.T, f.app.store, 0)); count != 0 {
		f.Errorf("a TV import wrote %d movie files", count)
	}
}

// The worker stops after the file is published and before it is recorded.
func TestTVImportReplaysPublishedFile(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, roots, row := journaledTVFixture(t, database)
		// The fixture exercises local Clean independently of NZBFast removal.
		f.app.store.Catalog.Download.UpdateOneID(row.ID).SetAddIntent(false).ExecX(t.Context())
		f.app.scans.SetImportProber(unreadableProber{}) // the subtitle probe below must miss the cache
		interrupted := errors.New("synthetic interruption")
		roots.interrupt = interrupted
		work := f.start(workflow.TVImportAction)
		if err := f.work(work); !errors.Is(err, interrupted) {
			t.Fatalf("interrupted import: %v", err)
		}
		destination := f.destination(row)
		sidecar := strings.TrimSuffix(destination, filepath.Ext(destination)) + ".en.sdh.forced.srt"
		f.must(os.WriteFile(sidecar, []byte("synthetic subtitle"), 0600))
		f.app.scans.SetProber(catalogSubtitleProber(func(_ context.Context, name string) (libraryscan.MediaInfo, error) {
			if name != destination {
				t.Fatalf("probed %q, want %q", name, destination)
			}
			return libraryscan.MediaInfo{SubtitleStreams: []libraryscan.SubtitleStream{
				{Index: 3, Codec: "subrip", Language: "fra", Forced: true, Default: true},
			}}, nil
		}))
		catalog := f.app.store.Catalog
		published, err := os.Stat(f.destination(row))
		f.must(err)
		f.wantSlot(itemslot.CoverageNone, 0)
		wantTVNotifications(t, f.app, row.NzbURL)

		publish := f.app.store.OnPublish
		refused := errors.New("synthetic notification failure")
		f.app.store.OnPublish = func(ctx context.Context, tx *store.Tx, event *ent.Event) error {
			if err := publish(ctx, tx, event); err != nil {
				return err
			}
			if event.Type == contract.DownloadImported {
				return refused
			}
			return nil
		}
		err = f.work(work)
		f.app.store.OnPublish = publish
		if !errors.Is(err, refused) {
			t.Fatalf("import with a failed notification enqueue: %v", err)
		}
		f.wantSlot(itemslot.CoverageNone, 0)
		if catalog.Subtitle.Query().CountX(t.Context()) != 0 || catalog.CatalogExtraFile.Query().CountX(t.Context()) != 0 {
			t.Fatal("subtitle records survived the rolled-back import")
		}
		wantTVNotifications(t, f.app, row.NzbURL)

		f.must(f.work(work))
		imported := f.want(download.PhaseImported, "library_file_recorded")
		if !downloadrow.DownloadTerminal(imported.Phase) {
			t.Error("the import kept the slot busy")
		}
		replayed, err := os.Stat(f.destination(row))
		f.must(err)
		if content, err := os.ReadFile(f.destination(row)); err != nil || string(content) != tvImportContent || !os.SameFile(published, replayed) {
			t.Errorf("placed file = %q, %v", content, err)
		}
		f.wantSlot(itemslot.CoverageComplete, 1)

		// A finished Usenet download is moved: the library file shares the
		// source's inode until Clean releases the source (IMP-044, IMP-049).
		source := filepath.Join(f.app.downloadDir, filepath.FromSlash(imported.SourcePath))
		if info, err := os.Stat(source); err != nil || !os.SameFile(info, replayed) {
			t.Fatalf("the source before Clean: %v", err)
		}
		if file := catalog.CatalogFile.Query().OnlyX(t.Context()); file.Transfer == nil || *file.Transfer != catalogfile.TransferRename ||
			file.TransferSourceKey == nil || *file.TransferSourceKey == "" {
			t.Errorf("recorded transfer %v from %v, want rename", file.Transfer, file.TransferSourceKey)
		}
		f.wantNext(importing.RetireCleanAction)
		f.run(importing.RetireCleanAction)
		if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the source after Clean: %v", err)
		}
		f.run(importing.RetireCleanAction)
		if content, err := os.ReadFile(f.destination(row)); err != nil || string(content) != tvImportContent {
			t.Fatalf("library file after Clean = %q, %v", content, err)
		}

		// Stray jobs for a finished download have no effect.
		for _, action := range []string{workflow.TVImportAction, workflow.TVObserveAction, workflow.TVSubmitAction} {
			f.run(action)
		}
		if after := f.want(download.PhaseImported, "library_file_recorded"); after.Version != imported.Version || roots.commits != 3 || f.count("addfile") != 1 {
			t.Errorf("a finished import ran again: %d placements, requests %v", roots.commits, f.requests)
		}
		f.wantSlot(itemslot.CoverageComplete, 1)
		f.wantNext("")
		routes := wantTVNotifications(t, f.app, row.NzbURL, contract.FileImported, contract.DownloadImported)
		file := f.app.store.Catalog.CatalogFile.Query().OnlyX(t.Context())
		embedded := catalog.Subtitle.Query().Where(subtitle.OriginEQ(subtitle.OriginEmbedded)).OnlyX(t.Context())
		external := catalog.Subtitle.Query().Where(subtitle.OriginEQ(subtitle.OriginExternal)).OnlyX(t.Context())
		extra := catalog.CatalogExtraFile.Query().OnlyX(t.Context())
		sidecarPath, err := filepath.Rel(f.library, sidecar)
		f.must(err)
		if embedded.MediaFileID != file.ID || embedded.StreamIndex == nil || *embedded.StreamIndex != 3 || embedded.Format != "srt" ||
			embedded.Language != "fra" || !embedded.Forced || !embedded.IsDefault {
			t.Fatalf("embedded track: %+v", embedded)
		}
		if external.MediaFileID != file.ID || extra.SubtitleID != external.ID ||
			external.Language != "en" || !external.Hi || !external.Forced || external.Format != "srt" ||
			extra.Path != filepath.ToSlash(sidecarPath) || !extra.Managed {
			t.Fatalf("sidecar track: %+v, extra: %+v", external, extra)
		}
		data := routes[contract.FileImported].Data
		if data.File == nil || data.File.ID != strconv.FormatInt(file.ID, 10) || data.File.RootID != file.RootFolderID ||
			data.File.Path != file.Path || data.File.SizeBytes != file.SizeBytes || data.SourcePath != row.SourcePath ||
			data.Source != "download" || data.TransferMethod != "rename" || data.Inode != *file.TransferSourceKey ||
			routes[contract.DownloadImported].Data.File != nil {
			t.Fatalf("incorrect import notification: %+v", data)
		}
	})
}

func TestTVImportConflictKeepsExistingFile(t *testing.T) {
	const existing = "synthetic existing file"
	for name, prepare := range map[string]func(*tvWorkerFixture, *ent.Download){
		"file on disk": func(f *tvWorkerFixture, row *ent.Download) {
			f.must(os.MkdirAll(filepath.Dir(f.destination(row)), 0700))
			f.must(os.WriteFile(f.destination(row), []byte(existing), 0600))
		},
		"case alias on disk": func(f *tvWorkerFixture, row *ent.Download) {
			f.must(os.MkdirAll(filepath.Join(f.library, "Shows"), 0700))
		},
		"catalog file": func(f *tvWorkerFixture, row *ent.Download) {
			f.must(f.app.store.Catalog.CatalogFile.Create().SetRootFolderID(*row.RootFolderID).SetPath(row.LibraryPath).
				SetSizeBytes(1).Exec(f.Context()))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, row := journaledTVFixture(t, store.DatabaseConfig{})
			prepare(f, row)
			f.run(workflow.TVImportAction)
			if blocked := f.want(download.PhaseImportBlocked, "library_path_conflict"); downloadrow.DownloadTerminal(blocked.Phase) {
				t.Error("a blocked import released its slot")
			}
			content, err := os.ReadFile(f.destination(row))
			if name == "file on disk" && string(content) != existing || name != "file on disk" && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("destination holds %q, %v", content, err)
			}
			if links := f.app.store.Catalog.CatalogFileLink.Query().CountX(t.Context()); links != 0 {
				t.Errorf("a refused import wrote %d links", links)
			}
			f.wantNext("")
		})
	}
}

func TestTVImportWaitsForItsRoot(t *testing.T) {
	f, roots, _ := journaledTVFixture(t, store.DatabaseConfig{})
	marker := filepath.Join(f.library, placement.RootMarker)
	original, err := os.ReadFile(marker)
	f.must(err)
	work := f.start(workflow.TVImportAction)
	for name, prepare := range map[string]func(){
		"missing marker": func() { f.must(os.RemoveAll(marker)) },
		"other marker":   func() { f.must(os.WriteFile(marker, []byte(uuid.NewString()+"\n"), 0600)) },
	} {
		prepare()
		var snoozed *river.JobSnoozeError
		if err := f.work(work); !errors.As(err, &snoozed) {
			t.Fatalf("%s: %v, want a snooze", name, err)
		}
		f.want(download.PhaseImporting, "library_root_unavailable")
		if _, err := os.Stat(filepath.Join(f.library, "shows")); !errors.Is(err, os.ErrNotExist) || roots.commits != 0 {
			t.Fatalf("%s: the import wrote to the root: %v", name, err)
		}
	}
	f.must(os.WriteFile(marker, original, 0600))
	f.must(f.work(work))
	f.want(download.PhaseImported, "library_file_recorded")
	f.wantSlot(itemslot.CoverageComplete, 1)
}

func TestTVImportChecksTargetBeforePlacement(t *testing.T) {
	notWanted := gen.ImportReasonAction("not_wanted")
	for name, c := range map[string]struct {
		prepare func(*tvWorkerFixture)
		rows    []gen.ImportReasonPolicy
		phase   download.Phase
		detail  string
		outcome downloadtarget.Outcome
		reason  string
	}{
		"episode_unavailable": {
			prepare: func(f *tvWorkerFixture) {
				f.must(f.app.store.Catalog.Item.UpdateOneID(f.slot.ItemID).SetCatalogState(item.CatalogStateTombstoned).Exec(f.Context()))
			},
			phase: download.PhaseImportBlocked, detail: "episode_unavailable", outcome: downloadtarget.OutcomePending,
		},
		// A covered slot makes the target not wanted, and the download
		// imported without a file (DLD-086 step 4).
		"episode_already_imported": {
			prepare: func(f *tvWorkerFixture) {
				f.must(f.app.store.Catalog.ItemSlot.UpdateOneID(f.slot.ID).SetCoverage(itemslot.CoverageComplete).Exec(f.Context()))
			},
			phase: download.PhaseImported, detail: importing.ImportNotAnUpgrade, outcome: downloadtarget.OutcomeNotWanted,
		},
		// A reason policy row overrides the default block. (A policy
		// failure is covered by TestMovieImportNamingAndConflicts; this
		// fixture runs no search dispatcher.)
		"policy drops UnknownItem": {
			prepare: func(f *tvWorkerFixture) {
				f.must(f.app.store.Catalog.Item.UpdateOneID(f.slot.ItemID).SetCatalogState(item.CatalogStateTombstoned).Exec(f.Context()))
			},
			rows:  []gen.ImportReasonPolicy{{Code: "UnknownItem", Action: &notWanted}},
			phase: download.PhaseImported, detail: importing.ImportNotAnUpgrade, outcome: downloadtarget.OutcomeNotWanted,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, roots, _ := journaledTVFixture(t, store.DatabaseConfig{})
			c.prepare(f)
			if c.rows != nil {
				_, err := f.app.ReplaceImportReasonPolicies(f.Context(), gen.ImportReasonPoliciesInput{Items: c.rows})
				f.must(err)
			}
			f.run(workflow.TVImportAction)
			row := f.want(c.phase, c.detail)
			f.wantLibraryUntouched()
			if roots.commits != 0 {
				t.Error("a refused import reached placement")
			}
			target := f.app.store.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID)).OnlyX(f.Context())
			if target.Outcome != c.outcome || (c.reason == "") != (target.Reason == nil) || c.reason != "" && *target.Reason != c.reason {
				t.Errorf("target = %s %v, want %s %q", target.Outcome, target.Reason, c.outcome, c.reason)
			}
		})
	}
}

func TestRestoredTVJournalIsNotPlaced(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, roots, row := journaledTVFixture(t, database)
		_, err := f.app.store.State.DB.ExecContext(t.Context(), "UPDATE downloads SET nzb_url = ''")
		f.must(err)
		before := len(f.requests)
		var cancelled *river.JobCancelError
		if err := f.work(f.start(workflow.TVImportAction)); !errors.Is(err, store.ErrTVDownloadRestored) || !errors.As(err, &cancelled) {
			t.Fatalf("import of a restored journal: %v", err)
		}
		if after := f.want(row.Phase, row.Detail); after.Version != row.Version || roots.commits != 0 || len(f.requests) != before {
			t.Errorf("a restored journal had effects: %d placements, requests %v", roots.commits, f.requests)
		}
		f.wantLibraryUntouched()
		f.wantSlot(itemslot.CoverageNone, 0)
		wantTVNotifications(t, f.app, row.NzbURL)
	})
}

func TestTVImportKeepCompletedPreservesSource(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		t.Parallel()
		f, _, row := journaledTVFixture(t, database)
		f.app.keepCompleted = true
		f.run(workflow.TVImportAction)
		f.run(importing.RetireCleanAction)
		source := filepath.Join(f.app.downloadDir, filepath.FromSlash(row.SourcePath))
		for _, name := range []string{source, f.destination(row)} {
			content, err := os.ReadFile(name)
			if err != nil || string(content) != tvImportContent {
				t.Fatalf("%s: expected intact payload, got %q, %v", name, content, err)
			}
		}
		f.wantSlot(itemslot.CoverageComplete, 1)
	})
}
