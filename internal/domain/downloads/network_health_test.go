package downloads

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type reannounceFixture struct{}

func (reannounceFixture) Reannounce(context.Context, dlclient.ClientRef) error { return nil }

func TestReannounceResumesWithRemainingDelay(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	at := now.Add(-3 * time.Second)
	observed, private := now, true
	row := &ent.Download{CreatedAt: &at, ObservedAt: &observed, ReannouncedAt: &at, ReannounceAttempts: 1,
		ClientID: "fixture", Private: &private}
	subject := PolicySubject{reannouncer: reannounceFixture{}}
	obs := &dlclient.Observation{Tracker: dlclient.TrackerUnregistered}
	poll := 2 * time.Second
	step := func(next time.Time, h policy.Health) reannounceStep {
		elapsed := h.ObservationElapsed(next, row.ObservedAt, poll)
		result := advanceReannounce(row, subject, obs, next, elapsed, h)
		row.ObservedAt, row.ReannouncedAt, row.ReannounceAttempts = &next, result.at, result.attempts
		return result
	}
	now = now.Add(time.Hour)
	if got := step(now, policy.Health{NetworkDegraded: true}); got.fire || got.attempts != 1 {
		t.Fatalf("announced during degraded hour: %+v", got)
	}
	now = now.Add(time.Hour)
	if got := step(now, policy.Health{ResumeAt: now}); got.fire || got.attempts != 1 {
		t.Fatalf("announced on first recovery observation: %+v", got)
	}
	now = now.Add(poll)
	if got := step(now, policy.Health{}); got.fire || got.attempts != 1 {
		t.Fatalf("announced before remaining delay elapsed: %+v", got)
	}
	now = now.Add(poll)
	if got := step(now, policy.Health{}); !got.fire || got.attempts != 2 {
		t.Fatalf("did not resume the existing reannounce episode: %+v", got)
	}
}

func TestSeedingUnregisteredClockResumesAfterOutage(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	row := &ent.Download{ObservedAt: &now, UnregisteredSeconds: 4}
	obs := dlclient.Observation{Tracker: dlclient.TrackerUnregistered}
	caps := dlclient.Caps{TrackerStatus: true}
	rule := seeding.Rule{UnregisteredAfter: 6, Action: seeding.ActionRemoveData}
	step := func(next time.Time, h policy.Health) bool {
		stored, eligible := seedingUnregisteredTime(row, obs, caps, next, 2*time.Second, h)
		row.ObservedAt, row.UnregisteredSeconds = &next, stored
		return seeding.Evaluate(rule, seeding.State{UnregisteredSeconds: eligible, InactiveSeconds: -1,
			Seeders: -1, Private: true, Obligation: model.SeedObligation{MinRatio: 2}}).Act
	}
	if removed := step(now.Add(time.Hour), policy.Health{NetworkDegraded: true}); removed || row.UnregisteredSeconds != 4 {
		t.Fatalf("outage advanced seeding clock: %d, removal: %t", row.UnregisteredSeconds, removed)
	}
	recovered := now.Add(2 * time.Hour)
	if removed := step(recovered, policy.Health{ResumeAt: recovered}); removed || row.UnregisteredSeconds != 4 {
		t.Fatalf("recovery advanced seeding clock: %d, removal: %t", row.UnregisteredSeconds, removed)
	}
	if removed := step(recovered.Add(2*time.Second), policy.Health{}); !removed || row.UnregisteredSeconds != 6 {
		t.Fatalf("rule did not resume: %d, removal: %t", row.UnregisteredSeconds, removed)
	}
}

func TestBlackholeMaximumAgeWaitsForRecovery(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	p := policy.Policy{ID: "fixture-max-age", Name: "Fixture max age", Condition: policy.MaxAge,
		Enabled: true, Scope: policy.Scope{Blackhole: true}, AfterSeconds: 10, Action: policy.Fail}
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		return ReplacePolicies(ctx, tx, []policy.Policy{p}, false)
	}); err != nil {
		t.Fatal(err)
	}
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	sec, nsec := id.Time().UnixTime()
	now := time.Unix(sec, nsec).Add(time.Hour)
	hole := &model.BlackholeClient{WatchDir: "/fixture/watch", CompletedDir: "/fixture/completed"}
	config := torrenttransport.BlackholeConfig(hole)
	if err := db.Catalog.TorrentClient.Create().SetID(torrenttransport.MovieClientID).
		SetMode(torrentclient.Mode(config.Mode)).SetURL(config.URL).SetBlackhole(hole).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	row := &ent.Download{ID: id.String(), Phase: download.PhaseDownloading, TorrentTarget: torrenttransport.Target(config)}
	degraded := true
	var probes int
	var blocked bool
	var got nzbfast.Observation
	var next string
	work := &Submission{store: db, poll: time.Second, clock: func() time.Time { return now },
		degraded: func(context.Context, *ent.Download) bool { probes++; return degraded },
		blockTarget: func(context.Context, *ent.Download) error {
			blocked = true
			return nil
		},
		record: func(_ context.Context, _ *ent.Download, observation nzbfast.Observation, action string, _ time.Duration) error {
			got, next = observation, action
			return nil
		}}
	if err := work.blackholeWaiting(ctx, row, id); err != nil {
		t.Fatal(err)
	}
	if got.Phase != "downloading" || next != "observe" {
		t.Fatalf("expired blackhole during outage: %+v, next %s", got, next)
	}
	degraded = false
	if err := work.blackholeWaiting(ctx, row, id); err != nil {
		t.Fatal(err)
	}
	if got.Phase != "failed" || got.Detail != "max_age" || next != "" {
		t.Fatalf("expired blackhole after recovery: %+v, next %s", got, next)
	}
	replacement := *hole
	replacement.WatchDir = "/fixture/replacement"
	if err := db.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetBlackhole(&replacement).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := work.blackholeWaiting(ctx, row, id); err != nil {
		t.Fatal(err)
	}
	if !blocked || probes != 2 {
		t.Fatalf("replacement blackhole was not blocked before network health: blocked=%t probes=%d", blocked, probes)
	}
}

func TestSeedingBlocksStaleConnectionBeforeNetworkHealth(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	target := torrenttransport.Target(qbittorrent.Config{URL: "http://original.invalid", Mode: qbittorrent.Cookie})
	if err := db.Catalog.TorrentClient.Create().SetID(torrenttransport.MovieClientID).
		SetMode(torrentclient.Mode(qbittorrent.Cookie)).SetURL("http://replacement.invalid").SetSecret("fixture").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	row, err := db.Catalog.Download.Create().SetID("seed-target-guard").SetReleaseID("fixture:seeding").
		SetReleaseTitle("Seeding fixture").SetNzbURL("magnet:?xt=urn:btih:fixture").SetPhase(download.PhaseImported).
		SetTorrentTarget(target).SetClientID("fixture").SetRetention(download.RetentionSeeding).
		SetRetentionDetail(retentionUnregistered).SetRemoval(download.RemovalRemove).Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	work := NewSeedingAttempt(db, t.TempDir(), row.ID, target, func(ctx context.Context, operation func(*store.Tx) error) error {
		return db.Transact(ctx, operation)
	}, func(context.Context) (*torrenttransport.Connection, error) {
		return &torrenttransport.Connection{Target: target}, nil
	}, time.Now, new(ClientSnapshots), func(context.Context, *ent.Download, health.ProbeDemand) health.NetworkStatus {
		t.Fatal("stale seeding target reached network health")
		return health.NetworkStatus{}
	}, nil, nil, nil, func(context.Context, *store.Tx, string, int64) error { return nil })
	if err := work.Run(ctx); err != nil {
		t.Fatal(err)
	}
	updated, err := db.Catalog.Download.Get(ctx, row.ID)
	if err != nil || updated.RetentionDetail != DetailClientTargetChanged || updated.Removal == nil {
		t.Fatalf("blocked seeding row = %+v, %v", updated, err)
	}
	events, err := db.Catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(row.ID),
		downloadevent.TypeEQ("client_action_blocked")).Count(ctx)
	if err != nil || events != 1 {
		t.Fatalf("blocked seeding events = %d, %v", events, err)
	}
}

func TestNetworkDemandSkipsProgressingDownloadAndChecksAStall(t *testing.T) {
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	row := &ent.Download{ObservedAt: &now, Phase: download.PhaseDownloading,
		TorrentObservation: &model.TorrentObservation{}}
	worker := &PolicyAttempt{pollDelay: 2 * time.Second}
	subject := PolicySubject{Caps: dlclient.Caps{Progress: true}}
	selected := policy.Selection{policy.NoProgress: policy.Policy{Condition: policy.NoProgress,
		AfterSeconds: 3600, Action: policy.Fail, Params: policy.Params{MinProgressBytes: 50 << 20}}}
	obs := &dlclient.Observation{State: dlclient.StateDownloading}
	reasonClass := func(string) string { return "" }
	plan := func() policyPlan {
		return worker.plan(row, selected, subject, obs, now, policy.Health{}, reasonClass, false)
	}
	for range 180 {
		now = now.Add(10 * time.Second)
		obs.Downloaded += 1 << 20
		projected := plan()
		if demand := policyNetworkDemand(row, selected, obs, projected); demand != health.NetworkCached {
			t.Fatalf("progressing download requested a probe: %v", demand)
		}
		observedAt := now
		row.ObservedAt = &observedAt
		row.NoProgressSeconds, row.ProgressMarkBytes = projected.clocks.NoProgress, projected.clocks.ProgressMark
		row.TorrentObservation.Downloaded = obs.Downloaded
	}
	now = now.Add(10 * time.Second)
	if demand := policyNetworkDemand(row, selected, obs, plan()); demand != health.NetworkClock {
		t.Fatalf("stall demand = %v, want clock probe", demand)
	}
	row.NoProgressSeconds = 3599
	if demand := policyNetworkDemand(row, selected, obs, plan()); demand != health.NetworkAction {
		t.Fatalf("due stall failure demand = %v, want fresh action probe", demand)
	}
}

func TestClientSnapshotRecoveryUsesObservationClock(t *testing.T) {
	var snapshots ClientSnapshots
	now := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	snapshots.markUnusable("fixture", true, now)
	recovered := now.Add(2 * time.Second)
	snapshots.markUnusable("fixture", false, recovered)
	if got := snapshots.clientResumeAt("fixture"); !got.Equal(recovered) {
		t.Fatalf("recovery timestamp = %s, want %s", got, recovered)
	}
}
