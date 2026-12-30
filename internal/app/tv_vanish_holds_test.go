package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// TestTVVanishedGrabResolvesHolds covers DLD-039 with EVL-079: a TV torrent
// that vanishes from the client is abandoned, and the season's holds
// covering its episode are re-evaluated at once, so the Fallback hold is
// grabbed without a new search.
func TestTVVanishedGrabResolvesHolds(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		server := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(server.Close)
		f := newTVGrabFixture(t, database, server.URL)
		fake := qbtest.New(f.app.downloadDir, qbittorrent.Cookie)
		t.Cleanup(fake.Close)
		configureFakeTorrent(t, f.app, fake)
		now := time.Now().UTC().Truncate(time.Second)
		web := f.offer("Quiet.Harbor.S01E02.1080p.WEB-DL.H264-Test", model.ProtocolTorrent,
			"magnet:?xt=urn:btih:1111111111111111111111111111111111111111", now)
		bluray := f.offer("Quiet.Harbor.S01E02.1080p.BluRay.H264-Test", model.ProtocolTorrent,
			"magnet:?xt=urn:btih:2222222222222222222222222222222222222222", now)
		result := f.grab(t, 2, grabdecision.SourceAutomatic, now, web, bluray)
		if len(result.Grabbed) != 1 || result.Grabbed[0].ReleaseID != bluray.Key {
			t.Fatalf("first grab = %+v", result)
		}
		if holds := f.app.store.Catalog.PendingGrab.Query().AllX(f.ctx); len(holds) != 1 || holds[0].Reason != pendinggrab.ReasonFallback {
			t.Fatalf("holds = %+v", holds)
		}
		grabbed := result.Grabbed[0]
		// The client accepted it and it is downloading.
		row := f.app.store.Catalog.Download.UpdateOneID(grabbed.ID).SetPhase(download.PhaseDownloading).AddVersion(1).SaveX(f.ctx)

		before := len(tvResolveJobs(t, f.app, f.ctx))
		empty := dlclient.Snapshot{OK: true, Complete: true}
		base := time.Now()
		for i, at := range []time.Time{base, base.Add(2 * time.Minute), base.Add(4 * time.Minute)} {
			if err := f.app.downloadWorkers().RecordClientAbsences(f.ctx, row.TorrentTarget, empty, at); err != nil {
				t.Fatal(err)
			}
			if i < 2 && len(tvResolveJobs(t, f.app, f.ctx)) != before {
				t.Fatal("holds resolved before the download vanished")
			}
		}
		got := f.app.store.Catalog.Download.GetX(f.ctx, row.ID)
		if got.Phase != download.PhaseAbandoned || got.Retention != download.RetentionVanished {
			t.Fatalf("vanished download = %+v", got)
		}
		if jobs := tvResolveJobs(t, f.app, f.ctx); len(jobs) <= before {
			t.Fatalf("no resolve scheduled: %+v", jobs)
		}
		result = f.grab(t, 2, grabdecision.SourceResolve, now.Add(time.Minute))
		if len(result.Grabbed) != 1 || result.Grabbed[0].ReleaseID != web.Key {
			t.Fatalf("resolve = %+v; web decision %+v", result, f.decision(t, web))
		}
	})
}
