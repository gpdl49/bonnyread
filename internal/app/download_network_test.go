package app

import (
	"context"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

func TestDownloadNetworkOutageWithTorrentClient(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		config := rootFolderTestConfig(t, false)
		config.Database = database
		app := openTestApp(t, config)
		fake := qbtest.New(app.downloadDir, qbittorrent.Cookie)
		t.Cleanup(fake.Close)
		configureFakeTorrent(t, app, fake)
		connection, err := app.torrentClient(ctx)
		if err != nil || connection == nil {
			t.Fatalf("fake torrent connection: %v", err)
		}
		row := newStoppedDownload(t, app)
		now := time.Now().UTC().Truncate(time.Second)
		row, err = row.Update().SetTorrentTarget(connection.Target).SetObservedAt(now).
			SetNoProgressSeconds(2).SetStoppedByPolicy(false).SetPolicyEpisodes(nil).Save(ctx)
		if err != nil {
			t.Fatal(err)
		}
		p := stalledFast
		p.AfterSeconds = 6
		if err := app.store.Transact(ctx, func(tx *store.Tx) error {
			return downloads.ReplacePolicies(ctx, tx, []policy.Policy{p}, false)
		}); err != nil {
			t.Fatal(err)
		}
		f := &tvWorkerFixture{tvImportFixture: tvImportFixture{T: t, app: app}, row: row}
		work := f.startTorrent(tvObserveAction, connection.Target)
		subject := downloads.TorrentPolicySubject(connection.Adapter, "tv")
		obs := dlclient.Observation{State: dlclient.StateDownloading}
		clock := func() time.Time { return now }
		reasons := func(context.Context, *ent.Client) (func(string) string, error) {
			return func(string) string { return "" }, nil
		}
		var probes int
		network := func(_ context.Context, _ *ent.Download, probe bool) health.NetworkStatus {
			if probe {
				probes++
			}
			return health.NetworkStatus{State: "unknown"}
		}
		newWorker := func() *downloads.PolicyAttempt {
			return downloads.NewPolicyAttempt(app.store, app.downloadWorkers(), new(downloads.ClientSnapshots),
				work.fence, work.job.JobRow, "", observationDelay, clock, network, reasons)
		}
		worker := newWorker()
		step := func(elapsed time.Duration) *downloads.PolicyFailure {
			now = now.Add(elapsed)
			current, failure, err := worker.Apply(ctx, row, subject, &obs)
			if err != nil {
				t.Fatal(err)
			}
			row = current
			return failure
		}
		fake.SetConnectionStatus("disconnected")
		if got := step(time.Hour); got != nil || row.NoProgressSeconds != 2 {
			t.Fatalf("outage: clock %d, failure %v", row.NoProgressSeconds, got)
		}
		worker = newWorker()
		if got := step(time.Hour); got != nil || row.NoProgressSeconds != 2 || probes != 0 {
			t.Fatalf("restart during outage: clock %d, failure %v, probes %d", row.NoProgressSeconds, got, probes)
		}
		if row.Phase != download.PhaseDownloading || row.Removal != nil || app.store.Catalog.Blocklist.Query().ExistX(ctx) ||
			app.store.Catalog.SearchIntent.Query().ExistX(ctx) {
			t.Fatalf("outage had destructive effects: phase %s, removal %v", row.Phase, row.Removal)
		}
		fake.SetConnectionStatus("firewalled")
		if got := step(5 * time.Second); got != nil || row.NoProgressSeconds != 2 {
			t.Fatalf("recovery: clock %d, failure %v", row.NoProgressSeconds, got)
		}
		if got := step(observationDelay); got != nil || row.NoProgressSeconds != 4 {
			t.Fatalf("remaining time: clock %d, failure %v", row.NoProgressSeconds, got)
		}
		if got := step(observationDelay); got == nil || got.Detail() != string(policy.NoProgress) || row.NoProgressSeconds != 6 {
			t.Fatalf("threshold: clock %d, failure %v", row.NoProgressSeconds, got)
		}
	})
}
