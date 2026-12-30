package app

import (
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
)

// NZBFast has its own poll row, dlclient.poll:nzbfast (DLD-119). Each run
// checks that NZBFast answers and marks it degraded while it does not
// (DLD-053), on the slow band while nothing is in flight.
func TestNZBFastPollSchedule(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		var down atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if down.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"nzbfast":"1.11.0"}`))
		}))
		t.Cleanup(server.Close)
		config := rootFolderTestConfig(t, false)
		config.Database = db
		config.NZBFastOrigin = server.URL
		app := openTestApp(t, config)
		ctx := t.Context()
		if _, err := app.store.Catalog.Schedule.Get(ctx, downloads.ClientPollKey(torrenttransport.NZBFastClientID)); err != nil {
			t.Fatalf("NZBFast poll schedule: %v", err)
		}
		if got := app.downloadWorkers().Poll(ctx, torrenttransport.NZBFastClientID); got != dlclient.DefaultPollBands.Slow {
			t.Fatalf("idle poll interval = %v", got)
		}
		if app.clientSnapshots.Degraded(torrenttransport.NZBFastClientID) {
			t.Fatal("reachable NZBFast marked degraded")
		}
		if subject := downloads.NZBFastPolicySubject("movie"); subject.PollID != torrenttransport.NZBFastClientID {
			t.Fatalf("NZBFast policy subject reads degradation from %q", subject.PollID)
		}
		down.Store(true)
		app.downloadWorkers().Poll(ctx, torrenttransport.NZBFastClientID)
		if !app.clientSnapshots.Degraded(torrenttransport.NZBFastClientID) {
			t.Fatal("unreachable NZBFast not marked degraded")
		}
		down.Store(false)
		app.downloadWorkers().Poll(ctx, torrenttransport.NZBFastClientID)
		if app.clientSnapshots.Degraded(torrenttransport.NZBFastClientID) {
			t.Fatal("NZBFast stayed degraded after it answered again")
		}
	})
}

// A policy stop that the client keeps rejecting is recorded as failed on the
// job's last attempt; the episode ends so the next observation may fire the
// policy again, and the download no longer counts as stopped (DLD-119).
func TestClientActionFinalFailure(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		ctx := t.Context()
		config := rootFolderTestConfig(t, false)
		config.Database = db
		app := openTestApp(t, config)
		id := newStoppedDownload(t, app).ID
		args := downloads.ClientActionArgs{Client: torrenttransport.MovieClientID, Download: id, Action: downloads.ClientStop, Ref: "ref",
			Condition: "no_seeders", PolicyID: "seedless", Policy: "No seeders"}
		if err := app.downloadWorkers().RecordClientActionFailed(ctx, args, errors.New("synthetic rejection")); err != nil {
			t.Fatal(err)
		}
		row, err := app.store.Catalog.Download.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.StoppedByPolicy || len(row.PolicyEpisodes) != 1 || row.PolicyEpisodes[0] != "no_progress" {
			t.Fatalf("row after failed stop: stopped %v, episodes %v", row.StoppedByPolicy, row.PolicyEpisodes)
		}
		events, err := app.store.Catalog.DownloadEvent.Query().
			Where(downloadevent.DownloadIDEQ(id), downloadevent.TypeEQ("policy_stop_failed")).All(ctx)
		if err != nil || len(events) != 1 || events[0].Reason == nil || *events[0].Reason != "no_seeders" {
			t.Fatalf("failure events = %+v, %v", events, err)
		}

		// An action for a client that is gone is cancelled, not retried.
		worker := app.downloadWorkers().ClientActionWorker()
		gone := args
		gone.Client = "removed"
		err = worker.Work(ctx, &river.Job[downloads.ClientActionArgs]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: downloads.ClientActionAttempts}, Args: gone})
		var cancel *river.JobCancelError
		if !errors.As(err, &cancel) {
			t.Fatalf("action on a removed client = %v, want a cancel", err)
		}
	})
}

// A poll can read the Download before the final failure transaction commits.
// Its observation must preserve the failure's changes to policy state.
func TestClientActionFinalFailureDuringObservation(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		config := rootFolderTestConfig(t, false)
		config.Database = database
		app := openTestApp(t, config)
		row := newStoppedDownload(t, app)

		f := &tvWorkerFixture{tvImportFixture: tvImportFixture{T: t, app: app}, row: row}
		work := f.startTorrent(workflow.TVObserveAction, torrenttransport.MovieClientID)
		args := downloads.ClientActionArgs{Client: torrenttransport.MovieClientID, Download: row.ID, Action: downloads.ClientStop, Condition: "no_seeders"}
		f.must(app.downloadWorkers().RecordClientActionFailed(ctx, args, errors.New("synthetic rejection")))

		// A paused observation freezes the clocks, so neither episode ends
		// due to client progress. Only the failed stop ends its own episode.
		obs := &dlclient.Observation{State: dlclient.StatePaused}
		subject := downloads.PolicySubject{Caps: dlclient.Caps{Protocol: dlclient.Torrent}, ClientID: downloads.PolicyClientTorrent, MediaKind: "tv"}
		updated, _, err := work.applyDownloadPolicy(ctx, row, subject, obs)
		f.must(err)
		if updated.StoppedByPolicy || !slices.Equal(updated.PolicyEpisodes, []string{"no_progress"}) {
			t.Fatalf("row after overlapping observation: stopped %v, episodes %v", updated.StoppedByPolicy, updated.PolicyEpisodes)
		}
	})
}

func newStoppedDownload(t *testing.T, app *App) *ent.Download {
	t.Helper()
	row, err := app.store.Catalog.Download.Create().SetID("policy-stop").SetReleaseID("fixture:policy-stop").
		SetReleaseTitle("Policy fixture").SetNzbURL("magnet:?xt=urn:btih:fixture").SetPhase(download.PhaseDownloading).
		SetClientID("ref").SetPolicyEpisodes([]string{"no_progress", "no_seeders"}).SetStoppedByPolicy(true).
		SetNoProgressSeconds(10).SetNoSeedersSeconds(10).Save(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return row
}
