package app

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"testing"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importreasonpolicy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

// A TV episode whose probed runtime is under the tier minimum is a sample,
// so the import has no media files (IMP-031). The default fail action is
// covered by the movie test, whose fixture runs the follow-up search; here
// a block row keeps the download for inspection.
func TestTVImportRejectsSample(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _, row := journaledTVFixture(t, database)
		f.app.scans.SetImportProber(runtimeProber{seconds: 90})
		f.app.store.Catalog.ImportReasonPolicy.Create().SetID(string(importpipeline.NoMediaFiles)).
			SetAction(importreasonpolicy.ActionBlock).ExecX(f.Context())
		f.must(f.work(f.start(workflow.TVImportAction)))
		f.want(download.PhaseImportBlocked, importing.SampleOnlyDetail)
		wantTarget(t, f.target(row, f.slot.ID), downloadtarget.OutcomePending, "")
		f.wantSlot(itemslot.CoverageNone, 0)
		rejected := notificationsOf(t, f.app.store.Catalog, contract.ImportRejected)
		if len(rejected) != 1 {
			t.Fatalf("import.rejected = %v", rejected)
		}
	})
}

// A runtime the probe cannot read is SampleIndeterminate. Its default
// action, accept, imports the file and records the override in
// import.completed (DLD-085); a block row stops the import instead.
func TestTVImportSampleIndeterminate(t *testing.T) {
	t.Run("accepted by default", func(t *testing.T) {
		checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
			f, _, row := journaledTVFixture(t, database)
			f.app.scans.SetImportProber(runtimeProber{})
			f.must(f.work(f.start(workflow.TVImportAction)))
			f.want(download.PhaseImported, "library_file_recorded")
			wantTarget(t, f.target(row, f.slot.ID), downloadtarget.OutcomeImported, "")
			completed := notificationsOf(t, f.app.store.Catalog, contract.ImportCompleted)
			if len(completed) != 1 {
				t.Fatalf("import.completed = %v", completed)
			}
			overrides, _ := completed[0]["overrides"].([]any)
			if len(overrides) != 1 || overrides[0] != string(importpipeline.SampleIndeterminate) {
				t.Errorf("overrides = %v", completed[0]["overrides"])
			}
		})
	})
	t.Run("blocked by policy", func(t *testing.T) {
		checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
			f, _, row := journaledTVFixture(t, database)
			f.app.scans.SetImportProber(runtimeProber{})
			f.app.store.Catalog.ImportReasonPolicy.Create().SetID(string(importpipeline.SampleIndeterminate)).
				SetAction(importreasonpolicy.ActionBlock).ExecX(f.Context())
			f.must(f.work(f.start(workflow.TVImportAction)))
			f.want(download.PhaseImportBlocked, string(importpipeline.SampleIndeterminate))
			wantTarget(t, f.target(row, f.slot.ID), downloadtarget.OutcomePending, "")
		})
	})
}

// Without ffprobe on the node or a cached probe, the import waits with a
// transient ProbeFailed and the tool_missing check names ffprobe (IMP-015,
// D31). A cached probe of the same file lets the import go on.
func TestTVImportWaitsForProbeTool(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _, row := journaledTVFixture(t, database)
		f.app.scans.SetImportProber(nil)
		work := f.start(workflow.TVImportAction)
		if err := f.work(work); !isSnooze(err) {
			t.Fatalf("import without ffprobe = %v, want a snooze", err)
		}
		f.want(download.PhaseImporting, importing.ProbeToolMissingDetail)

		check := node.ToolMissingCheck{
			Waiting: func(context.Context) ([]node.WaitingQueue, error) { return nil, nil },
			DB:      f.app.store.State.DB,
			Extra: func(ctx context.Context) ([]node.WaitingQueue, error) {
				waiting, err := f.app.probeWaitingImports(ctx)
				for i := range waiting {
					waiting[i].Age += node.ToolWait // as if it had waited
				}
				return waiting, err
			},
		}
		issues, err := check.Run(f.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !hasToolIssue(issues, "ffprobe") {
			t.Fatalf("health issues = %+v, want platform.tool_missing for ffprobe", issues)
		}

		// Another node probed the source meanwhile.
		prober := runtimeProber{seconds: 3600}
		f.app.scans.SetImportProber(prober)
		if _, err := f.app.probeSource(f.Context(), row.SourcePath); err != nil {
			t.Fatal(err)
		}
		f.app.scans.SetImportProber(nil)
		f.must(f.work(work))
		f.want(download.PhaseImported, "library_file_recorded")
		if waiting, err := f.app.probeWaitingImports(f.Context()); err != nil || len(waiting) != 0 {
			t.Errorf("waiting imports after import = %+v, %v", waiting, err)
		}
	})
}

func hasToolIssue(issues []health.Issue, tool string) bool {
	for _, issue := range issues {
		if issue.Code == "platform.tool_missing" && issue.Subject == tool {
			return true
		}
	}
	return false
}

// A movie whose file is a sample fails with sample_only (IMP-031).
func TestMovieImportRejectsSample(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		s := newStagingHarness(t, db, func(app *App) {
			if app.scans != nil {
				app.scans.SetImportProber(runtimeProber{seconds: 30})
			}
		})
		s.complete(t, map[string][]byte{"movie.mp4": []byte("a short sample payload")})
		s.wait(t, download.PhaseFailed, importing.SampleOnlyDetail)
	})
}
