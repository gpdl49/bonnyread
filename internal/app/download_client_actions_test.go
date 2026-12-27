package app

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	dlclient "github.com/gpdl49/bonnyread/internal/downloads/client"
	"github.com/gpdl49/bonnyread/internal/store/ent/downloadevent"
)

// NZBFast has its own poll row, dlclient.poll:nzbfast (DLD-119). Each run
// checks that NZBFast answers and marks it degraded while it does not
// (DLD-053), on the slow band while nothing is in flight.
func TestNZBFastPollSchedule(t *testing.T) {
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
	config.NZBFastOrigin = server.URL
	app := openTestApp(t, config)
	ctx := t.Context()
	if _, err := app.store.Catalog.Schedule.Get(ctx, downloadClientPollKey(nzbfastClientID)); err != nil {
		t.Fatalf("NZBFast poll schedule: %v", err)
	}
	if got := app.pollDownloadClient(ctx, nzbfastClientID); got != dlclient.DefaultPollBands.Slow {
		t.Fatalf("idle poll interval = %v", got)
	}
	if app.clientSnapshots.degraded(nzbfastClientID) {
		t.Fatal("reachable NZBFast marked degraded")
	}
	if subject := nzbfastPolicySubject("movie"); subject.pollID != nzbfastClientID {
		t.Fatalf("NZBFast policy subject reads degradation from %q", subject.pollID)
	}
	down.Store(true)
	app.pollDownloadClient(ctx, nzbfastClientID)
	if !app.clientSnapshots.degraded(nzbfastClientID) {
		t.Fatal("unreachable NZBFast not marked degraded")
	}
	down.Store(false)
	app.pollDownloadClient(ctx, nzbfastClientID)
	if app.clientSnapshots.degraded(nzbfastClientID) {
		t.Fatal("NZBFast stayed degraded after it answered again")
	}
}

// A policy stop that the client keeps rejecting is recorded as failed on the
// job's last attempt; the episode ends so the next observation may fire the
// policy again, and the download no longer counts as stopped (DLD-119).
func TestClientActionFinalFailure(t *testing.T) {
	s := newSeedingHarness(t, nil, boolPointer(false), nil)
	ctx := s.ctx
	if err := s.app.store.Catalog.Download.UpdateOneID(s.id).SetPolicyEpisodes([]string{"no_seeders", "no_progress"}).
		SetStoppedByPolicy(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	args := clientActionArgs{Client: movieTorrentClientID, Download: s.id, Action: clientStop, Ref: "ref",
		Condition: "no_seeders", PolicyID: "seedless", Policy: "No seeders"}
	if err := s.app.recordClientActionFailed(ctx, args, errors.New("synthetic rejection")); err != nil {
		t.Fatal(err)
	}
	row := s.row()
	if row.StoppedByPolicy || len(row.PolicyEpisodes) != 1 || row.PolicyEpisodes[0] != "no_progress" {
		t.Fatalf("row after failed stop: stopped %v, episodes %v", row.StoppedByPolicy, row.PolicyEpisodes)
	}
	events, err := s.app.store.Catalog.DownloadEvent.Query().
		Where(downloadevent.DownloadIDEQ(s.id), downloadevent.TypeEQ("policy_stop_failed")).All(ctx)
	if err != nil || len(events) != 1 || events[0].Reason == nil || *events[0].Reason != "no_seeders" {
		t.Fatalf("failure events = %+v, %v", events, err)
	}

	// An action for a client that is gone is cancelled, not retried.
	worker := &clientActionWorker{app: s.app}
	gone := args
	gone.Client = "removed"
	err = worker.Work(ctx, &river.Job[clientActionArgs]{JobRow: &rivertype.JobRow{Attempt: 1, MaxAttempts: clientActionAttempts}, Args: gone})
	var cancel *river.JobCancelError
	if !errors.As(err, &cancel) {
		t.Fatalf("action on a removed client = %v, want a cancel", err)
	}
}
