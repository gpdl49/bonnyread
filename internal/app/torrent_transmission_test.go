package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/transmission"
	trtest "github.com/gpdl49/bonnyread/internal/domain/downloads/transmission/transmissiontest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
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
	// The retention checks need a library hardlink; seeding imports try reflink first (IMP-049).
	linkImports(h.app)
	fake := trtest.New(config.DownloadDir)
	t.Cleanup(fake.Close)
	fake.Set(otherHash, trtest.Torrent{"name": "other.mp4", "labels": []string{qbittorrent.Category}, "status": 6,
		"downloadDir": filepath.Join(config.DownloadDir, qbittorrent.Category, "other")})
	if prepare != nil {
		prepare(fake)
	}
	seeding := defaultSeedingSettings()
	seeding.Removal, seeding.SeedPollSeconds = gen.TorrentSeedingSettingsRemovalRemoveData, 1
	if _, err := h.app.ReplaceTorrentClient(t.Context(), transmissionInput(fake, &seeding)); err != nil {
		t.Fatal(err)
	}
	release := h.candidate(webAlpha, h.now)
	release.Release.Protocol = model.ProtocolTorrent
	release.Release.Download = "magnet:?xt=urn:btih:" + trtest.Hash
	release.Release.Attributes = map[string]string{"minimumratio": "1", "minimumseedtime": "3600"}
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
		if detail := h.waitRetention(download.RetentionRemoved); detail != downloads.RetentionKeptLinked {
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
		got := torrenttransport.TransmissionSnapshot(tc.torrent, qbittorrent.Category)
		if got.Status() != tc.status || got.Active() != tc.active {
			t.Errorf("%s: state %q = %s, active %t", name, got.State, got.Status(), got.Active())
		}
		if known := *tc.torrent.MetadataProgress == 1; (got.Private != nil) != known {
			t.Errorf("%s: private = %v", name, got.Private)
		}
	}
	infinite := with(item(transmission.Seeding, 1, 1, 0), func(torrent *transmission.Torrent) { torrent.Ratio = -2 })
	if got := torrenttransport.TransmissionSnapshot(infinite, qbittorrent.Category); got.Ratio != 0 {
		t.Errorf("infinite ratio = %v", got.Ratio)
	}
}

func transmissionInput(fake *trtest.Server, seeding *gen.TorrentSeedingSettings) gen.TorrentClientInput {
	user, secret := trtest.Username, trtest.Secret
	return gen.TorrentClientInput{Url: ptr(fake.URL), Mode: gen.TorrentClientMode(torrenttransport.TransmissionMode), Username: &user, Secret: &secret, Seeding: seeding}
}

func TestTransmissionSettingsRoundTrip(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		fake := trtest.New(config.DownloadDir)
		defer fake.Close()
		handler, err := httpapi.New(app, "http://127.0.0.1:7979")
		if err != nil {
			t.Fatal(err)
		}
		login, err := app.Login(t.Context(), "test-owner", "synthetic indexer test password")
		if err != nil {
			t.Fatal(err)
		}
		request := func(method, suffix string, settings map[string]any, want int) string {
			t.Helper()
			var data []byte
			if settings != nil {
				if data, err = json.Marshal(settings); err != nil {
					t.Fatal(err)
				}
			}
			req := httptest.NewRequest(method, "/api/v1/settings/download-client"+suffix, bytes.NewReader(data))
			req.Header.Set("Origin", "http://127.0.0.1:7979")
			if settings != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			req.AddCookie(&http.Cookie{Name: "bonnyread_session", Value: login.Token})
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			body := response.Body.String()
			if strings.Contains(body, trtest.Secret) || strings.Contains(body, trtest.Username) {
				t.Fatalf("%s %s echoed credentials", method, suffix)
			}
			if response.Code != want {
				t.Fatalf("%s %s = %d, want %d: %s", method, suffix, response.Code, want, body)
			}
			return body
		}

		settings := map[string]any{"mode": "transmission", "url": fake.URL + "/", "secret": trtest.Secret}
		request(http.MethodPut, "", settings, http.StatusUnprocessableEntity) // No username.
		settings["username"] = trtest.Username
		request(http.MethodPut, "", settings, http.StatusOK)
		var got gen.TorrentClient
		if err := json.Unmarshal([]byte(request(http.MethodGet, "", nil, http.StatusOK)), &got); err != nil {
			t.Fatal(err)
		}
		if !got.Configured || got.Mode == nil || string(*got.Mode) != "transmission" || got.Url == nil || *got.Url != fake.URL ||
			got.Seeding == nil || *got.Seeding != defaultSeedingSettings() {
			t.Fatalf("saved settings = %+v", got)
		}
		row, err := app.store.Catalog.TorrentClient.Get(t.Context(), torrenttransport.MovieClientID)
		if err != nil || row.Mode != torrentclient.ModeTransmission || row.Username != trtest.Username || row.Secret != trtest.Secret {
			t.Fatalf("stored settings do not match the input: %v", err)
		}
		// The ent validator accepts the value too.
		if err := row.Update().SetMode(torrentclient.ModeTransmission).Exec(t.Context()); err != nil {
			t.Fatal(err)
		}
		if body := request(http.MethodPost, "/test", nil, http.StatusOK); !strings.Contains(body, "4.0.6") {
			t.Fatalf("connection test = %s", body)
		}
		fake.SetRPCVersion(18)
		if body := request(http.MethodPost, "/test", nil, http.StatusUnprocessableEntity); !strings.Contains(body, "Transmission 4.0.x") {
			t.Fatalf("unsupported version = %s", body)
		}

		// Switching back selects the WebAPI transport again.
		qb := qbtest.New(app.downloadDir, qbittorrent.Cookie)
		defer qb.Close()
		configureFakeTorrent(t, app, qb)
		if body := request(http.MethodPost, "/test", nil, http.StatusOK); !strings.Contains(body, "2.14.1") {
			t.Fatalf("connection test = %s", body)
		}
	})
}

func TestTorrentTargetKeepsClientsApart(t *testing.T) {
	config := qbittorrent.Config{URL: "http://client.invalid", Mode: torrenttransport.TransmissionMode}
	webAPI := config
	webAPI.Mode = qbittorrent.Cookie
	if torrenttransport.Target(config) == torrenttransport.Target(webAPI) {
		t.Fatal("different clients share a target")
	}
}
