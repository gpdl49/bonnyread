package app

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertest"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// Raw args and expectations follow the first_live writer at c90ee78e.
// Include the optional fields, both client identities, and pre-G4 jobs.
var storedWorkflowJobs = []struct {
	name, encoded, handler, queue, subject string
	timeout                                time.Duration
	dedupesRunning                         bool
}{
	{"search", `{"action":"search","itemId":42,"target":"s","owner":"owner","automatic":true,"backlog":true}`, "search", "default", "movie:42", 0, true},
	{"tv_search", `{"action":"tv_search","itemId":0,"target":"s","owner":"owner","tvRequestScope":{"root":"r","seriesId":"1","seasonId":"2","season":3,"episode":4}}`, "searchTVEpisode", "tv", "tv_search:s", 0, true},
	{"tv_season_search", `{"action":"tv_season_search","itemId":0,"target":"s","owner":"owner","requester":"u","tvSeasonPlacement":"13","tvSeasonRoot":"r"}`, "searchTVSeason", "tv_season_search", "tv_season_search:u:13:s:r", 0, true},
	{"submit_legacy", `{"action":"submit","itemId":42,"target":"d","owner":"owner"}`, "download", "default", "movie:42", 0, false},
	{"submit_usenet", `{"action":"submit","itemId":42,"target":"d","owner":"owner","usenetTarget":"usenet-fixture"}`, "download", "default", "movie:42", 0, false},
	{"observe_torrent", `{"action":"observe","itemId":42,"target":"d","owner":"owner","torrentTarget":"torrent-fixture"}`, "download", "default", "movie:42", 0, false},
	{"import", `{"action":"import","itemId":42,"target":"d","owner":"owner"}`, "importFile", "io", "movie:42", 0, true},
	{"tv_submit_legacy", `{"action":"tv_submit","itemId":0,"target":"d","owner":"owner"}`, "downloadTV", "tv", "tv_download:d", 30 * time.Minute, false},
	{"tv_submit_torrent", `{"action":"tv_submit","itemId":0,"target":"d","owner":"owner","torrentTarget":"torrent-fixture"}`, "downloadTV", "tv", "tv_download:d", 30 * time.Minute, false},
	{"tv_observe_usenet", `{"action":"tv_observe","itemId":0,"target":"d","owner":"owner","usenetTarget":"usenet-fixture"}`, "downloadTV", "tv", "tv_download:d", 30 * time.Minute, false},
	{"tv_import", `{"action":"tv_import","itemId":0,"target":"d","owner":"owner","requester":"u"}`, "importTV", "io", "tv_download:d", 30 * time.Minute, true},
	{"seed", `{"action":"seed","itemId":42,"target":"d","owner":"owner","torrentTarget":"torrent-fixture"}`, "seed", "default", "movie:42", 0, false},
	{"reindex", `{"action":"reindex","itemId":42,"target":"42","owner":"owner"}`, "reindex", "io", "movie:42", 0, true},
	{"release_source", `{"action":"release_source","itemId":42,"target":"d","owner":"owner","rootId":"r"}`, "releaseMovieSource", "io", "movie:42", 0, false},
	{"tv_release_source", `{"action":"tv_release_source","itemId":0,"target":"d","owner":"owner","rootId":"r"}`, "releaseTVSource", "io", "tv_download:d", 0, false},
	{"client_cleanup_movie", `{"action":"client_cleanup","itemId":42,"target":"d","owner":"owner"}`, "cleanupClient", "default", "movie:42", 0, false},
	{"client_cleanup_tv", `{"action":"client_cleanup","itemId":0,"target":"d","owner":"owner"}`, "cleanupClient", "tv", "tv_download:d", 0, false},
	{"retire_clean_movie", `{"action":"retire_clean","itemId":42,"target":"d","owner":"owner"}`, "cleanRetired", "io", "movie:42", 0, false},
	{"retire_clean_tv", `{"action":"retire_clean","itemId":0,"target":"d","owner":"owner"}`, "cleanRetired", "io", "tv_download:d", 0, false},
	{"write_metadata", `{"action":"write_metadata","itemId":42,"target":"d","owner":"owner"}`, "writeMetadata", "io", "movie:42", 0, false},
	{"tv_write_metadata", `{"action":"tv_write_metadata","itemId":0,"target":"d","owner":"owner"}`, "writeMetadata", "io", "tv_download:d", 0, false},
	{"extract_movie", `{"action":"extract","itemId":42,"target":"d","owner":"owner"}`, "extractPayload", "io", "movie:42", 6 * time.Hour, false},
	{"extract_tv", `{"action":"extract","itemId":0,"target":"d","owner":"owner"}`, "extractPayload", "io", "tv_download:d", 6 * time.Hour, false},
	{"processing_resume", `{"action":"processing_resume","itemId":42,"target":"d","owner":"owner"}`, "processingStep", "io", "movie:42", 6 * time.Hour, false},
	{"processing_timeout", `{"action":"processing_timeout","itemId":0,"target":"d","owner":"owner"}`, "processingStep", "io", "tv_download:d", 6 * time.Hour, false},
}

type oldWorkflowArgs struct{ json.RawMessage }

func (oldWorkflowArgs) Kind() string { return "first_live" }

func TestStoredWorkflowJobs(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		db := openPlatformStore(t, t.Context(), t.TempDir(), config)
		app := &App{store: db, nodeID: "stored-workflow"}
		for _, fixture := range storedWorkflowJobs {
			t.Run(fixture.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				var handler string
				var subject string
				action := func(name string) workflow.Action {
					return func(ctx context.Context, work workflow.Attempt) error {
						handler, subject = name, work.Fence.Subject
						return work.Complete(ctx, db, func(*store.Tx) error { return nil })
					}
				}
				worker := workflow.NewWorker(db, app.nodeID, reindexTitle, workflow.Actions{
					SearchMovie: action("search"), SearchEpisode: action("searchTVEpisode"), SearchSeason: action("searchTVSeason"),
					DownloadMovie: action("download"), DownloadEpisode: action("downloadTV"),
					ImportMovie: action("importFile"), ImportEpisode: action("importTV"),
					Seed: action("seed"), Reindex: action("reindex"),
					ReleaseMovieSource: action("releaseMovieSource"), ReleaseEpisodeSource: action("releaseTVSource"),
					CleanupClient: action("cleanupClient"), CleanRetired: action("cleanRetired"),
					WriteMetadata: action("writeMetadata"), Extract: action("extractPayload"), Process: action("processingStep"),
				})
				reg, err := registry.Collect(worker)
				if err != nil {
					t.Fatal(err)
				}
				workers, err := reg.Workers()
				if err != nil {
					t.Fatal(err)
				}
				if err := db.ConfigureQueue(workers, reg.Queues()...); err != nil {
					t.Fatal(err)
				}
				legacy, err := db.Queue.Insert(ctx, oldWorkflowArgs{json.RawMessage(fixture.encoded)}, &river.InsertOpts{
					Queue: fixture.queue, Priority: 1, MaxAttempts: 12,
					UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
						rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable,
						rivertype.JobStateScheduled, rivertype.JobStateRunning,
					}},
				})
				if err != nil || legacy.UniqueSkippedAsDuplicate {
					t.Fatalf("insert legacy job: %v, %v", legacy, err)
				}
				_, err = db.State.DB.ExecContext(ctx, store.Bind(config.IsPostgres(),
					"UPDATE river_job SET state = 'running', attempt = 1, attempted_at = CURRENT_TIMESTAMP WHERE id = ?"), legacy.Job.ID)
				if err != nil {
					t.Fatal(err)
				}
				job, err := db.Queue.JobGet(ctx, legacy.Job.ID)
				if err != nil {
					t.Fatal(err)
				}
				var args workArgs
				if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
					t.Fatal(err)
				}
				encoded, err := json.Marshal(args)
				if err != nil || string(encoded) != fixture.encoded {
					t.Fatalf("round-trip args = %s, %v, want %s", encoded, err, fixture.encoded)
				}
				attempt := &river.Job[workArgs]{JobRow: job, Args: args}
				if got := worker.Timeout(attempt); got != fixture.timeout {
					t.Errorf("worker timeout = %v, want %v", got, fixture.timeout)
				}
				if got := reg.JobTimeout(job.Kind, job.EncodedArgs); got != fixture.timeout {
					t.Errorf("health timeout = %v, want %v", got, fixture.timeout)
				}
				enqueue := func() *rivertype.JobRow {
					t.Helper()
					var queued *rivertype.JobRow
					if err := db.Transact(ctx, func(tx *store.Tx) error {
						var err error
						queued, err = app.enqueue(ctx, tx, args, 0)
						return err
					}); err != nil {
						t.Fatal(err)
					}
					return queued
				}
				queued := enqueue()
				if fixture.dedupesRunning {
					if queued.ID != job.ID {
						t.Fatalf("running job %d deduped to %d", job.ID, queued.ID)
					}
				} else {
					var successor struct {
						AfterJobID int64 `json:"afterJobId"`
					}
					if queued.ID == job.ID || bytes.Equal(queued.UniqueKey, job.UniqueKey) {
						t.Fatalf("running job %d did not get a distinct successor key", job.ID)
					}
					if err := json.Unmarshal(queued.EncodedArgs, &successor); err != nil || successor.AfterJobID != job.ID {
						t.Fatalf("successor afterJobId = %d, %v, want %d", successor.AfterJobID, err, job.ID)
					}
					if _, err := db.Queue.JobDelete(ctx, queued.ID); err != nil {
						t.Fatal(err)
					}
				}
				if err := worker.Work(rivertest.WorkContext(ctx, db.Queue), attempt); err != nil {
					t.Fatal(err)
				}
				if handler != fixture.handler || subject != fixture.subject {
					t.Fatalf("dispatched to %q on %q, want %q on %q", handler, subject, fixture.handler, fixture.subject)
				}
				completed, err := db.Queue.JobGet(ctx, job.ID)
				if err != nil || completed.State != rivertype.JobStateCompleted {
					t.Fatalf("stored job did not complete: %v, %v", completed, err)
				}
				queued = enqueue()
				if queued.ID == job.ID || queued.Kind != job.Kind || queued.Queue != job.Queue ||
					queued.Priority != job.Priority || queued.MaxAttempts != job.MaxAttempts ||
					!bytes.Equal(queued.EncodedArgs, job.EncodedArgs) || len(job.UniqueKey) == 0 ||
					!bytes.Equal(queued.UniqueKey, job.UniqueKey) || !slices.Equal(queued.UniqueStates, job.UniqueStates) {
					t.Fatalf("new job options differ from legacy options: new %+v, legacy %+v", queued, job)
				}
				if _, err := db.Queue.JobDelete(ctx, queued.ID); err != nil {
					t.Fatal(err)
				}
			})
		}
	})
}
