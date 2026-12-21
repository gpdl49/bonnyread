package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/downloads/transmission"
	trtest "github.com/gpdl49/bonnyread/internal/downloads/transmission/transmissiontest"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

const otherHash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// transmissionHarness runs the managed lifecycle against the synthetic
// daemon. The daemon also holds a torrent that belongs to someone else.
type transmissionHarness struct {
	t      *testing.T
	ctx    context.Context
	config Config
	app    *App
	fake   *trtest.Server
	id     string
}

func newTransmissionHarness(t *testing.T, db store.DatabaseConfig, prepare func(*trtest.Server)) *transmissionHarness {
	t.Helper()
	config := indexerTestConfig(t)
	config.Database = db
	h := newAutograbHarnessFor(t, openTestApp(t, config))
	fake := trtest.New(config.DownloadDir)
	t.Cleanup(fake.Close)
	fake.Set(otherHash, trtest.Torrent{"name": "other.mp4", "labels": []string{qbittorrent.Category}, "status": 6,
		"downloadDir": filepath.Join(config.DownloadDir, qbittorrent.Category, "other")})
	if prepare != nil {
		prepare(fake)
	}
	// The settings API does not offer this mode yet, so store the row itself.
	if err := h.app.store.Transact(t.Context(), func(tx *store.Tx) error {
		_, err := tx.SQL.ExecContext(t.Context(), `INSERT INTO torrent_clients (id, url, mode, username, secret, removal, seed_poll_seconds)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, movieTorrentClientID, fake.URL, string(transmissionMode), trtest.Username, trtest.Secret, "remove_data", 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	release := h.candidate(webAlpha, h.now)
	release.release.Protocol = model.ProtocolTorrent
	release.release.Download = "magnet:?xt=urn:btih:" + trtest.Hash
	release.release.Attributes = map[string]string{"minimumratio": "1", "minimumseedtime": "3600"}
	result := h.run(grabdecision.SourceRss, h.now, release)
	if result.Grabbed == nil {
		t.Fatal("torrent release was not grabbed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	return &transmissionHarness{t: t, ctx: ctx, config: config, app: h.app, fake: fake, id: result.Grabbed.ID}
}

func (h *transmissionHarness) start() {
	h.t.Helper()
	if err := h.app.Start(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	app := h.app
	h.t.Cleanup(func() { stopTestApp(h.t, app) })
}

func stopTestApp(t *testing.T, app *App) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := app.Stop(ctx); err != nil {
		t.Error(err)
	}
}

func (h *transmissionHarness) waitPhase(phase download.Phase, detail string) {
	h.t.Helper()
	waitUntil(h.t, h.ctx, func() bool {
		row, err := h.app.store.Catalog.Download.Get(h.ctx, h.id)
		return err == nil && row.Phase == phase && (detail == "" || row.Detail == detail)
	})
}

func (h *transmissionHarness) waitRetention(retention download.Retention) string {
	h.t.Helper()
	var detail string
	waitUntil(h.t, h.ctx, func() bool {
		row, err := h.app.store.Catalog.Download.Get(h.ctx, h.id)
		if err != nil || row.Retention != retention {
			return false
		}
		detail = row.RetentionDetail
		return true
	})
	return detail
}

// finish writes the payload and reports a complete, seeding torrent.
func (h *transmissionHarness) finish() string {
	h.t.Helper()
	payload := filepath.Join(h.app.downloadDir, qbittorrent.Category, h.id, "movie.mp4")
	if err := os.MkdirAll(filepath.Dir(payload), 0700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(payload, []byte("movie payload"), 0600); err != nil {
		h.t.Fatal(err)
	}
	h.fake.Set(trtest.Hash, trtest.Torrent{"status": 6, "percentDone": 1, "metadataPercentComplete": 1, "leftUntilDone": 0, "uploadRatio": 0.5})
	return payload
}

func TestTransmissionLifecycle(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		h := newTransmissionHarness(t, db, nil)
		h.start()
		h.waitPhase(download.PhaseDownloading, "torrent_pending")
		row, err := h.app.store.Catalog.Download.Get(h.ctx, h.id)
		if err != nil || row.ClientID != trtest.Hash || row.Private != nil {
			t.Fatalf("observed magnet = %+v, %v", row, err)
		}
		savePath := filepath.Join(h.app.downloadDir, qbittorrent.Category, h.id)
		if got := h.fake.Get(trtest.Hash, "downloadDir"); got != savePath {
			t.Fatalf("save path = %v, want %s", got, savePath)
		}
		h.fake.RotateSession()
		payload := h.finish()
		h.waitPhase(download.PhaseImported, "")
		h.waitRetention(download.RetentionSeeding)
		if counts := h.fake.Counts(); counts.Adds != 1 || counts.Removes != 0 || counts.Challenges < 2 || counts.Unscoped != 0 {
			t.Fatalf("before the seed goal: %+v", counts)
		}
		// The policy asks to remove data, but the library shares it.
		h.fake.Set(trtest.Hash, trtest.Torrent{"uploadRatio": 1.5})
		if detail := h.waitRetention(download.RetentionRemoved); detail != retentionKeptLinked {
			t.Fatalf("retention detail = %q", detail)
		}
		assertFile(t, payload, true)
		if counts := h.fake.Counts(); counts.Adds != 1 || counts.Removes != 1 || counts.DataRemoves != 0 || !h.fake.Present(otherHash) {
			t.Fatalf("after the seed goal: %+v", counts)
		}
	})
}

func TestTransmissionRestartAfterLostAddResponse(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		h := newTransmissionHarness(t, db, (*trtest.Server).LoseAddResponse)
		if err := h.app.Start(h.ctx); err != nil {
			t.Fatal(err)
		}
		h.waitPhase(download.PhaseSubmissionUnknown, "client_observation_unavailable")
		if row, err := h.app.store.Catalog.Download.Get(h.ctx, h.id); err != nil || !row.AddIntent || row.ClientID != "" {
			t.Fatalf("lost add = %+v, %v", row, err)
		}
		stopTestApp(t, h.app)
		if err := h.app.Close(); err != nil {
			t.Fatal(err)
		}

		h.fake.RotateSession()
		h.app = openTestApp(t, h.config)
		h.start()
		h.waitPhase(download.PhaseDownloading, "torrent_pending")
		h.finish()
		h.waitPhase(download.PhaseImported, "")
		row, err := h.app.store.Catalog.Download.Get(h.ctx, h.id)
		if err != nil || row.ClientID != trtest.Hash {
			t.Fatalf("recovered download = %+v, %v", row, err)
		}
		if counts := h.fake.Counts(); counts.Adds != 1 || counts.Removes != 0 {
			t.Fatalf("restart repeated a write: %+v", counts)
		}
	})
}

func TestTransmissionNeverAdoptsDuplicate(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		h := newTransmissionHarness(t, db, func(fake *trtest.Server) {
			fake.Set(trtest.Hash, trtest.Torrent{"name": "theirs.mp4", "labels": []string{}, "status": 6, "downloadDir": "/elsewhere"})
		})
		h.start()
		h.waitPhase(download.PhaseFailed, "add_rejected")
		row, err := h.app.store.Catalog.Download.Get(h.ctx, h.id)
		if err != nil || row.ClientID != "" || row.Retention == download.RetentionSeeding {
			t.Fatalf("rejected download = %+v, %v", row, err)
		}
		if counts := h.fake.Counts(); counts.Adds != 1 || counts.Removes != 0 || !h.fake.Present(trtest.Hash) {
			t.Fatalf("existing torrent changed: %+v", counts)
		}
	})
}

func TestTransmissionObservation(t *testing.T) {
	item := func(activity transmission.Activity, progress, metadata float64, remaining int64) transmission.Torrent {
		return transmission.Torrent{Hash: trtest.Hash, Name: "movie", SavePath: "/save", Activity: &activity,
			Progress: &progress, MetadataProgress: &metadata, Remaining: &remaining, Private: boolPointer(false)}
	}
	with := func(torrent transmission.Torrent, change func(*transmission.Torrent)) transmission.Torrent {
		change(&torrent)
		return torrent
	}
	for name, tc := range map[string]struct {
		torrent transmission.Torrent
		status  qbittorrent.Status
		active  bool
	}{
		"stopped partial":    {item(transmission.Stopped, 0.5, 1, 5), qbittorrent.Pending, false},
		"stopped complete":   {item(transmission.Stopped, 1, 1, 0), qbittorrent.Complete, false},
		"stopped magnet":     {item(transmission.Stopped, 1, 0, 0), qbittorrent.Pending, false},
		"check queued":       {item(transmission.CheckQueued, 1, 1, 0), qbittorrent.Checking, false},
		"checking":           {item(transmission.Checking, 0.5, 1, 5), qbittorrent.Checking, false},
		"queued":             {item(transmission.DownloadQueued, 0, 1, 5), qbittorrent.Pending, false},
		"metadata":           {item(transmission.Downloading, 0, 0.5, 0), qbittorrent.Pending, true},
		"downloading":        {item(transmission.Downloading, 0.5, 1, 5), qbittorrent.Pending, true},
		"seed queued":        {item(transmission.SeedQueued, 1, 1, 0), qbittorrent.Complete, false},
		"seeding":            {item(transmission.Seeding, 1, 1, 0), qbittorrent.Complete, false},
		"seeding incomplete": {item(transmission.Seeding, 1, 1, 5), qbittorrent.Pending, false},
		"unsafe name": {with(item(transmission.Seeding, 1, 1, 0), func(torrent *transmission.Torrent) {
			torrent.Name = "../other"
		}), qbittorrent.Pending, false},
		"local error": {with(item(transmission.Stopped, 1, 1, 0), func(torrent *transmission.Torrent) {
			torrent.Error = transmission.LocalError
		}), qbittorrent.Failed, false},
		"tracker error": {with(item(transmission.Downloading, 0.5, 1, 5), func(torrent *transmission.Torrent) {
			torrent.Error = transmission.TrackerError
		}), qbittorrent.Pending, true},
	} {
		got := transmissionTorrent(tc.torrent, qbittorrent.Category)
		if got.Status() != tc.status || got.Active() != tc.active {
			t.Errorf("%s: state %q = %s, active %t", name, got.State, got.Status(), got.Active())
		}
		if known := *tc.torrent.MetadataProgress == 1; (got.Private != nil) != known {
			t.Errorf("%s: private = %v", name, got.Private)
		}
	}
	infinite := with(item(transmission.Seeding, 1, 1, 0), func(torrent *transmission.Torrent) { torrent.Ratio = -2 })
	if got := transmissionTorrent(infinite, qbittorrent.Category); got.Ratio != 0 {
		t.Errorf("infinite ratio = %v", got.Ratio)
	}
}

func TestTransmissionSettingsNeedAPISupport(t *testing.T) {
	app := openIndexerTestApp(t)
	fake := trtest.New(app.downloadDir)
	defer fake.Close()
	secret, user := trtest.Secret, trtest.Username
	mode := gen.TorrentClientMode(transmissionMode)
	if mode.Valid() {
		t.Skip("the public API offers Transmission")
	}
	if _, err := app.ReplaceTorrentClient(t.Context(), gen.TorrentClientInput{Url: fake.URL, Mode: mode, Username: &user, Secret: &secret}); err == nil {
		t.Fatal("saved a mode that the public API does not declare")
	}
	config := qbittorrent.Config{URL: fake.URL, Mode: transmissionMode, User: user, Secret: secret}
	same := config
	same.Mode = qbittorrent.Cookie
	if torrentTarget(config) == torrentTarget(same) {
		t.Fatal("different clients share a target")
	}
	config.User, config.Secret = "", ""
	if _, err := newTorrentDownloader(config); err == nil {
		t.Fatal("managed client accepted an unauthenticated daemon")
	}
}
