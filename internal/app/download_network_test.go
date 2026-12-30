package app

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/egressproxy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerstate"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestDownloadNetworkOutageWithTorrentClient(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		config := rootFolderTestConfig(t, false)
		config.Database = database
		app := openTestApp(t, config)
		const remoteDownloads = "/client/downloads"
		fake := qbtest.New(remoteDownloads, qbittorrent.Cookie)
		t.Cleanup(fake.Close)
		configureFakeTorrent(t, app, fake)
		if err := app.store.Catalog.DownloadPathMapping.Create().SetID("torrent-0").SetClient(torrenttransport.PathClientTorrent).
			SetPosition(0).SetRemotePrefix(remoteDownloads).SetLocalPrefix(app.downloadDir).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		connection, err := app.torrentClient(ctx)
		if err != nil || connection == nil {
			t.Fatalf("fake torrent connection: %v", err)
		}
		if _, ok := connection.Adapter.Transport.(dlclient.TorrentCapabilitySource); !ok {
			t.Fatal("torrent client path mapping was not applied")
		}
		for _, condition := range []policy.Condition{policy.NoProgress, policy.Metadata, policy.SlowSpeed,
			policy.SlowETA, policy.Unregistered, policy.NoSeeders} {
			t.Run(string(condition), func(t *testing.T) {
				row, err := app.store.Catalog.Download.Create().SetID("network-" + string(condition)).
					SetReleaseID("fixture:" + string(condition)).SetReleaseTitle("Network fixture").
					SetNzbURL("magnet:?xt=urn:btih:" + qbtest.Hash).SetPhase(download.PhaseDownloading).
					SetPrivate(false).SetClientID(qbtest.Hash).Save(ctx)
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now().UTC().Truncate(time.Second)
				row, err = row.Update().SetTorrentTarget(connection.Target).SetObservedAt(now).
					Save(ctx)
				if err != nil {
					t.Fatal(err)
				}
				p := stalledFast
				p.AfterSeconds, p.Condition = 6, condition
				p.Params = policy.Params{MinSpeed: 10, WindowSeconds: 2, MaxETA: 60}
				if err := app.store.Transact(ctx, func(tx *store.Tx) error {
					return downloads.ReplacePolicies(ctx, tx, []policy.Policy{p}, false)
				}); err != nil {
					t.Fatal(err)
				}
				f := &tvWorkerFixture{tvImportFixture: tvImportFixture{T: t, app: app}, row: row}
				work := f.startTorrent(workflow.TVObserveAction, connection.Target)
				subject := downloads.TorrentPolicySubject(connection.Adapter, "tv")
				obs := dlclient.Observation{State: dlclient.StateDownloading, ETA: time.Hour,
					Tracker: dlclient.TrackerUnregistered}
				switch condition {
				case policy.Metadata:
					obs.State = dlclient.StateMetadata
				case policy.NoProgress:
					// One unreachable tracker with an otherwise connected
					// client must leave the stall clock running.
					obs.Tracker = dlclient.TrackerDown
				}
				elapsed := func() int64 {
					switch condition {
					case policy.Metadata:
						return row.MetadataSeconds
					case policy.SlowSpeed:
						return row.SlowSeconds
					case policy.SlowETA:
						return row.SlowEtaSeconds
					case policy.Unregistered:
						return row.UnregisteredSeconds
					case policy.NoSeeders:
						return row.NoSeedersSeconds
					default:
						return row.NoProgressSeconds
					}
				}
				clock := func() time.Time { return now }
				reasons := func(context.Context, *ent.Client) (func(string) string, error) {
					return func(string) string { return "" }, nil
				}
				var probes int
				network := func(_ context.Context, _ *ent.Download, demand health.ProbeDemand) health.NetworkStatus {
					if demand != health.NetworkCached {
						probes++
					}
					return health.NetworkStatus{State: "unknown", Reason: "insufficient_independent_hosts"}
				}
				newWorker := func() *downloads.PolicyAttempt {
					return downloads.NewPolicyAttempt(app.store, app.downloadWorkers(), new(downloads.ClientSnapshots),
						work.fence, work.job.JobRow, "", workflow.ObservationDelay, clock, network, reasons)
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
				fake.SetConnectionStatus("connected")
				if got := step(workflow.ObservationDelay); got != nil || elapsed() != 2 {
					t.Fatalf("initial healthy sample: clock %d, failure %v", elapsed(), got)
				}
				probes = 0
				fake.SetConnectionStatus("disconnected")
				if got := step(time.Hour); got != nil || elapsed() != 2 {
					t.Fatalf("outage: clock %d, failure %v", elapsed(), got)
				}
				worker = newWorker()
				if got := step(time.Hour); got != nil || elapsed() != 2 || probes != 0 {
					t.Fatalf("restart during outage: clock %d, failure %v, probes %d", elapsed(), got, probes)
				}
				if row.Phase != download.PhaseDownloading || row.Removal != nil || app.store.Catalog.Blocklist.Query().ExistX(ctx) ||
					app.store.Catalog.SearchIntent.Query().ExistX(ctx) {
					t.Fatalf("outage had destructive effects: phase %s, removal %v", row.Phase, row.Removal)
				}
				fake.SetConnectionStatus("firewalled")
				if got := step(5 * time.Second); got != nil || elapsed() != 2 {
					t.Fatalf("recovery: clock %d, failure %v", elapsed(), got)
				}
				if got := step(workflow.ObservationDelay); got != nil || elapsed() != 4 {
					t.Fatalf("remaining time: clock %d, failure %v", elapsed(), got)
				}
				if got := step(workflow.ObservationDelay); got == nil || got.Detail() != string(condition) || elapsed() != 6 {
					t.Fatalf("threshold: clock %d, failure %v", elapsed(), got)
				}
			})
		}
	})
}

func TestNativeFailureUsesPersistedNetworkOutage(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		config := rootFolderTestConfig(t, false)
		config.Database = database
		app := openTestApp(t, config)
		row := newStoppedDownload(t, app)
		check := func(detail string, want bool) {
			t.Helper()
			if err := app.store.Transact(ctx, func(tx *store.Tx) error {
				block, err := downloads.BlocklistNativeFailure(ctx, tx, row.ID, detail)
				if err == nil && block != want {
					t.Errorf("blocklist %q = %v, want %v", detail, block, want)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		check("native_failed", true)
		for range 2 {
			if err := app.store.Transact(ctx, func(tx *store.Tx) error {
				return downloads.RememberNetworkOutage(ctx, tx, row.ID, "dns")
			}); err != nil {
				t.Fatal(err)
			}
		}
		app.networkHealth = health.NewNetworkCheck(app.clock)
		check("native_failed", false)
		check("encrypted", true)
	})
}

func TestNetworkProbeTargetsKeepsCoolingDownIndexers(t *testing.T) {
	ctx := t.Context()
	app := openTestApp(t, rootFolderTestConfig(t, false))
	var connects atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodConnect || (req.Host != "first-indexer.example:443" && req.Host != "second-indexer.example:443") {
			t.Errorf("unexpected connection to %s %s", req.Method, req.Host)
		}
		connects.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	catalog := app.store.Catalog
	if err := catalog.EgressProxy.Create().SetID("test-proxy").SetName("Test proxy").
		SetKind(egressproxy.KindHTTP).SetURL(proxy.URL).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	now := app.clock()
	for _, name := range []string{"first-indexer", "second-indexer"} {
		if err := catalog.Indexer.Create().SetID(name).SetName(name).SetDriver(indexer.DriverNewznab).
			SetBaseURL("https://" + name + ".example").SetProxyID("test-proxy").
			SetMovieCategories([]int{2000}).SetTags([]string{}).SetSearchParameters(map[string][]string{}).
			SetLimits(model.Limits{}).SetEnableInteractiveSearch(true).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if err := catalog.IndexerState.Create().SetIndexerID(name).SetCooldownMs(now.Add(time.Hour).UnixMilli()).
			SetFacets(map[string]model.FacetState{"search": {State: "backoff", Until: now.Add(time.Hour)}}).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	proxyID := "test-proxy"
	_, route, err := settings.Proxy(ctx, catalog, settings.Trackers(), &proxyID)
	if err != nil {
		t.Fatal(err)
	}
	check := health.NewNetworkCheck(func() time.Time { return now })
	for round := 1; round <= 3; round++ {
		verdict := check.Observe(ctx, route, health.NetworkAction, app.networkProbeTargets)
		if !verdict.Degraded() || verdict.Reason != "connect" || connects.Load() != int64(2*round) {
			t.Fatalf("round %d: health %+v, proxy connections %d", round, verdict, connects.Load())
		}
		now = now.Add(health.NetworkRefresh)
	}
	if err := catalog.IndexerState.Update().Where(indexerstate.IndexerIDEQ("second-indexer")).
		SetCooldownMs(0).SetFacets(map[string]model.FacetState{}).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for _, target := range app.networkProbeTargets(ctx) {
		if target.Route() == route {
			hosts = append(hosts, target.Host())
		}
	}
	if !slices.Equal(hosts, []string{"second-indexer.example", "first-indexer.example"}) {
		t.Fatalf("probe order = %v", hosts)
	}
}
