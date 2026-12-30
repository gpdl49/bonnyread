package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

// wantFrozen checks that a transition kept the journal, slot and client IDs.
func wantFrozen(t *testing.T, before, after *ent.Download) {
	t.Helper()
	if downloadrow.DownloadTerminal(after.Phase) || after.RootFolderID == nil ||
		*after.RootFolderID != *before.RootFolderID || after.SourcePath != before.SourcePath || after.LibraryPath != before.LibraryPath ||
		after.Sha256 != before.Sha256 || after.SizeBytes != before.SizeBytes || after.ClientID != before.ClientID || !after.AddIntent {
		t.Errorf("the journal or slot changed:\n%s\nwant\n%s", after, before)
	}
}

func (f *tvWorkerFixture) wantUnchanged(row *ent.Download) {
	f.Helper()
	if after := f.app.store.Catalog.Download.GetX(f.Context(), row.ID); after.String() != row.String() {
		f.Errorf("the download changed:\n%s\nwant\n%s", after, row)
	}
}

func TestTVImportPayloadFailureBlocks(t *testing.T) {
	source := func(f *tvWorkerFixture, row *ent.Download) string {
		return filepath.Join(f.app.downloadDir, filepath.FromSlash(row.SourcePath))
	}
	for name, test := range map[string]struct {
		detail  string
		prepare func(*tvWorkerFixture, string)
	}{
		"file removed":   {tv.PayloadMissing, func(f *tvWorkerFixture, path string) { f.must(os.Remove(path)) }},
		"folder removed": {tv.PayloadMissing, func(f *tvWorkerFixture, path string) { f.must(os.RemoveAll(filepath.Dir(path))) }},
		"same size, other content": {tv.PayloadChanged, func(f *tvWorkerFixture, path string) {
			content := []byte(tvImportContent)
			content[0] ^= 1
			f.must(os.WriteFile(path, content, 0600))
		}},
		"other size": {tv.PayloadChanged, func(f *tvWorkerFixture, path string) { f.must(os.WriteFile(path, []byte("x"), 0600)) }},
		"not a regular file": {tv.PayloadChanged, func(f *tvWorkerFixture, path string) {
			f.must(os.Remove(path))
			f.must(os.Mkdir(path, 0700))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, _, row := journaledTVFixture(t, database)
				test.prepare(f, source(f, row))
				requests := len(f.requests)
				f.run(workflow.TVImportAction)
				blocked := f.want(download.PhaseImportBlocked, test.detail)
				wantFrozen(t, row, blocked)
				if blocked.Version != row.Version+1 || len(f.requests) != requests {
					t.Errorf("version %d after %d, requests %v", blocked.Version, row.Version, f.requests)
				}
				if _, err := os.Lstat(f.destination(row)); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("a refused payload was published: %v", err)
				}
				f.wantSlot(itemslot.CoverageNone, 0)
				f.wantNext("")
			})
		})
	}
}

// These failures may clear, so River retries them.
func TestTVImportKeepsRetryableFailures(t *testing.T) {
	synthetic := errors.New("synthetic failure")
	for name, prepare := range map[string]func(*tvWorkerFixture, *importRoots, *ent.Download){
		"download root unavailable": func(f *tvWorkerFixture, _ *importRoots, _ *ent.Download) {
			category := filepath.Join(f.app.downloadDir, nzbfast.TVCategory)
			f.must(os.Rename(category, category+"-offline"))
		},
		"published, payload already removed": func(f *tvWorkerFixture, roots *importRoots, row *ent.Download) {
			roots.interrupt = synthetic
			if err := f.work(f.start(workflow.TVImportAction)); !errors.Is(err, synthetic) {
				f.Fatal(err)
			}
			f.must(os.RemoveAll(f.storage()))
			roots.interrupt = synthetic
			// Leave the interrupted job as River would, ready for its retry.
			_, err := f.app.store.State.DB.ExecContext(f.Context(), "UPDATE river_job SET state = 'available' WHERE state = 'running' AND kind = 'first_live'")
			f.must(err)
		},
		"healthy payload": func(_ *tvWorkerFixture, roots *importRoots, _ *ent.Download) {
			roots.mediaRoots = failingCommit{roots.mediaRoots, synthetic}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, roots, row := journaledTVFixture(t, store.DatabaseConfig{})
			prepare(f, roots, row)
			var snoozed *river.JobSnoozeError
			var cancelled *river.JobCancelError
			if err := f.work(f.start(workflow.TVImportAction)); err == nil || errors.As(err, &snoozed) || errors.As(err, &cancelled) {
				t.Fatalf("import: %v, want a retryable error", err)
			}
			f.wantUnchanged(row)
		})
	}
}

type failingCommit struct {
	mediaRoots
	err error
}

func (roots failingCommit) Commit(context.Context, placement.Effect) (placement.Transfer, error) {
	return placement.Transfer{}, roots.err
}

// recoverImports runs the recovery job once, as River does.
func (f *tvWorkerFixture) recoverImports() error {
	f.Helper()
	// A later schedule keeps a running queue from taking the job first.
	inserted, err := f.app.store.Queue.Insert(f.Context(), tv.ImportRecoveryArgs{}, &river.InsertOpts{ScheduledAt: time.Now().Add(time.Hour)})
	f.must(err)
	_, err = f.app.store.State.DB.ExecContext(f.Context(), fmt.Sprintf(
		"UPDATE river_job SET state = 'running', attempt = attempt + 1, attempted_at = CURRENT_TIMESTAMP WHERE id = %d", inserted.Job.ID))
	f.must(err)
	running, err := f.app.store.Queue.JobGet(f.Context(), inserted.Job.ID)
	f.must(err)
	err = (tv.NewImportRecoveryWorker(f.app.store)).Work(f.Context(), &river.Job[tv.ImportRecoveryArgs]{JobRow: running})
	_, updateErr := f.app.store.State.DB.ExecContext(f.Context(), fmt.Sprintf(
		"UPDATE river_job SET state = 'completed', finalized_at = CURRENT_TIMESTAMP WHERE id = %d", inserted.Job.ID))
	f.must(updateErr)
	return err
}

func (f *tvWorkerFixture) setJob(id int64, state rivertype.JobState) {
	f.Helper()
	finalized := "NULL"
	if state == rivertype.JobStateDiscarded || state == rivertype.JobStateCancelled {
		finalized = "CURRENT_TIMESTAMP"
	}
	_, err := f.app.store.State.DB.ExecContext(f.Context(), fmt.Sprintf(
		"UPDATE river_job SET state = '%s', finalized_at = %s WHERE id = %d", state, finalized, id))
	f.must(err)
}

// River discards a job whose process died on the last attempt without running
// the worker again, so only the recovery job can release the row.
func TestTVImportRecoveryBlocksDiscardedImport(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, roots, row := journaledTVFixture(t, database)
		late := f.start(workflow.TVImportAction)
		// The notification belongs to whoever requested the discarded job.
		requester := f.http().ownerID()
		_, err := f.app.store.State.DB.ExecContext(t.Context(), fmt.Sprintf(
			store.Bind(f.app.store.IsPostgres(), "UPDATE river_job SET args = ? WHERE id = %d"), late.job.ID),
			strings.Replace(string(late.job.EncodedArgs), "{", fmt.Sprintf(`{"requester":%q,`, requester), 1))
		f.must(err)
		f.must(f.recoverImports()) // a running import is not stranded
		f.wantUnchanged(row)
		if err := f.app.store.Transact(t.Context(), func(tx *store.Tx) error {
			return f.app.store.CheckFence(t.Context(), tx, late.fence, late.job.JobRow)
		}); err != nil {
			t.Fatalf("recovery fenced off a running import: %v", err)
		}

		f.setJob(late.job.ID, rivertype.JobStateDiscarded)
		requests := len(f.requests)
		wantTVNotifications(t, f.app, row.NzbURL)
		publish, refused := f.app.store.OnPublish, errors.New("synthetic notification failure")
		f.app.store.OnPublish = func(ctx context.Context, tx *store.Tx, published *ent.Event) error {
			if err := publish(ctx, tx, published); err != nil {
				return err
			}
			if published.Type == contract.ManualInteraction {
				return refused
			}
			return nil
		}
		err = f.recoverImports()
		f.app.store.OnPublish = publish
		if !errors.Is(err, refused) {
			t.Errorf("recovery with a failed notification: %v", err)
		}
		f.wantUnchanged(row)
		wantTVNotifications(t, f.app, row.NzbURL)
		f.must(f.recoverImports())
		blocked := f.want(download.PhaseImportBlocked, tv.ImportRetriesExhausted)
		wantFrozen(t, row, blocked)
		if blocked.Version != row.Version+1 || len(f.requests) != requests || roots.commits != 0 {
			t.Errorf("version %d after %d, %d placements, requests %v", blocked.Version, row.Version, roots.commits, f.requests)
		}
		events := f.app.store.Catalog.Event.Query().Where(event.TopicEQ("activity")).CountX(t.Context())
		if int64(events) != blocked.Version-1 {
			t.Errorf("published %d events for %d changes", events, blocked.Version-1)
		}

		// Neither a second run nor the late worker changes the row again.
		f.must(f.recoverImports())
		if err := late.tvAttempt().BlockImport(f.workCtx, row, "late"); !errors.Is(err, store.ErrStaleClaim) {
			t.Errorf("late import worker: %v, want a stale claim", err)
		}
		f.wantUnchanged(blocked)
		notified := wantTVNotifications(t, f.app, row.NzbURL, contract.ManualInteraction)[contract.ManualInteraction]
		if notified.Data.Reason != tv.ImportRetriesExhausted || notified.Source.Severity != "warning" || notified.Source.OwnerID != requester {
			t.Errorf("recovery notification = %+v from %+v", notified.Data, notified.Source)
		}
		f.wantLibraryUntouched()
		f.wantSlot(itemslot.CoverageNone, 0)
	})
}

func TestTVImportRecoveryLeavesOtherImports(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _, row := journaledTVFixture(t, database)
		first := f.start(workflow.TVImportAction)
		for _, state := range []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStateScheduled,
			rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateCancelled} {
			f.setJob(first.job.ID, state)
			f.must(f.recoverImports())
			f.wantUnchanged(row)
		}

		// A restored row is another installation's history.
		f.setJob(first.job.ID, rivertype.JobStateDiscarded)
		_, err := f.app.store.State.DB.ExecContext(t.Context(), "UPDATE downloads SET nzb_url = ''")
		f.must(err)
		restored := f.app.store.Catalog.Download.GetX(t.Context(), row.ID)
		f.must(f.recoverImports())
		f.wantUnchanged(restored)
		wantTVNotifications(t, f.app, row.NzbURL)
		_, err = f.app.store.State.DB.ExecContext(t.Context(),
			store.Bind(f.app.store.IsPostgres(), "UPDATE downloads SET nzb_url = ?"), row.NzbURL)
		f.must(err)

		// A newer live job owns the import again.
		second := f.start(workflow.TVImportAction)
		if second.job.ID == first.job.ID {
			t.Fatal("the discarded job was reused")
		}
		f.must(f.recoverImports())
		f.wantUnchanged(row)
	})
}

// River runs these jobs: a real last attempt fails, is discarded and is then
// recovered; and an interrupted last attempt waits for the next process.
func TestTVImportLastAttemptInRiver(t *testing.T) {
	last := func(t *testing.T, f *tvWorkerFixture) int64 {
		t.Helper()
		job := f.wantNext(workflow.TVImportAction)
		_, err := f.app.store.State.DB.ExecContext(t.Context(), fmt.Sprintf(
			"UPDATE river_job SET attempt = max_attempts - 1 WHERE id = %d", job.ID))
		f.must(err)
		return job.ID
	}
	state := func(ctx context.Context, f *tvWorkerFixture, id int64) *rivertype.JobRow {
		job, err := f.app.store.Queue.JobGet(ctx, id)
		f.must(err)
		return job
	}
	t.Run("failure", func(t *testing.T) {
		checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
			f, roots, row := journaledTVFixture(t, database)
			roots.mediaRoots = failingCommit{roots.mediaRoots, errors.New("synthetic failure")}
			id := last(t, f)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			f.must(f.app.store.Queue.Queues().Add(workflow.IOQueue, river.QueueConfig{MaxWorkers: 1}))
			waitUntil(t, ctx, func() bool { return state(ctx, f, id).State == rivertype.JobStateDiscarded })
			f.wantUnchanged(row)
			_, err := f.app.store.Queue.Insert(ctx, tv.ImportRecoveryArgs{}, nil)
			f.must(err)
			f.must(f.app.store.Queue.Queues().Add(workflow.TVQueue, river.QueueConfig{MaxWorkers: 1})) // recovery
			waitUntil(t, ctx, func() bool {
				return f.app.store.Catalog.Download.GetX(ctx, row.ID).Phase == download.PhaseImportBlocked
			})
			wantFrozen(t, row, f.want(download.PhaseImportBlocked, tv.ImportRetriesExhausted))
		})
	})
	for name, test := range map[string]struct {
		want rivertype.JobState
		stop func(*tvWorkerFixture, int64)
	}{
		"shutdown": {rivertype.JobStateAvailable, func(f *tvWorkerFixture, _ int64) {
			// The fixture's gate job outlives this stop, so it times out after
			// it has cancelled the import.
			ctx, cancel := context.WithTimeout(f.Context(), time.Second)
			defer cancel()
			if err := f.app.store.Queue.StopAndCancel(ctx); !errors.Is(err, context.DeadlineExceeded) {
				f.Errorf("stop: %v", err)
			}
		}},
		"cancelled": {rivertype.JobStateCancelled, func(f *tvWorkerFixture, id int64) {
			_, err := f.app.store.Queue.JobCancel(f.Context(), id)
			f.must(err)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				f, _, row := journaledTVFixture(t, database)
				roots := &pausedCopy{mediaRoots: f.app.files, paused: make(chan struct{}), release: make(chan struct{})}
				f.app.files = roots
				id := last(t, f)
				ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancel()
				f.must(f.app.store.Queue.Queues().Add(workflow.IOQueue, river.QueueConfig{MaxWorkers: 1}))
				select {
				case <-roots.paused:
				case <-ctx.Done():
					t.Fatal("the import did not reach its copy")
				}
				test.stop(f, id)
				var job *rivertype.JobRow
				waitUntil(t, ctx, func() bool {
					job = state(ctx, f, id)
					return job.State != rivertype.JobStateRunning
				})
				if job.State != test.want || test.want == rivertype.JobStateAvailable && job.Attempt != job.MaxAttempts-1 {
					t.Errorf("job is %s after attempt %d of %d, want %s", job.State, job.Attempt, job.MaxAttempts, test.want)
				}
				f.must(f.recoverImports())
				f.wantUnchanged(row)
			})
		})
	}
}
