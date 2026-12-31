package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/deluge"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/deluge/delugetest"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent/rtorrenttest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// managedHash is the info hash of the release that each client harness grabs.
const managedHash = "0123456789abcdef0123456789abcdef01234567"

// clientFake drives one synthetic torrent client through the lifecycle.
type clientFake interface {
	input(*gen.TorrentSeedingSettings) gen.TorrentClientInput
	// own places a torrent that belongs to someone else.
	own(hash, dir string)
	// finish reports the managed torrent complete and seeding at ratio 0.5.
	finish()
	setRatio(float64)
	savePath() string
	present(hash string) bool
	writes() (adds, removes int)
	loseAdd()
	recover()
	close()
}

type delugeFake struct{ *delugetest.Server }

func (f delugeFake) input(seeding *gen.TorrentSeedingSettings) gen.TorrentClientInput {
	secret := delugetest.Secret
	return gen.TorrentClientInput{Url: ptr(f.URL), Mode: gen.TorrentClientMode(torrenttransport.DelugeMode), Secret: &secret, Seeding: seeding}
}
func (f delugeFake) own(hash, dir string) {
	f.Set(hash, delugetest.Torrent{"name": "theirs.mp4", "state": "Seeding", "download_location": dir, "progress": 100.0,
		"is_finished": true, "piece_length": 16384, "private": false, "total_done": 10, "total_wanted": 10})
}
func (f delugeFake) finish() {
	f.Set(managedHash, delugetest.Torrent{"state": "Seeding", "progress": 100.0, "is_finished": true, "piece_length": 16384,
		"total_done": 1 << 30, "ratio": 0.5, "seeding_time": 60, "num_seeds": 3, "num_peers": 1})
}
func (f delugeFake) setRatio(ratio float64) { f.Set(managedHash, delugetest.Torrent{"ratio": ratio}) }
func (f delugeFake) savePath() string {
	location, _ := f.Get(managedHash, "download_location").(string)
	return location
}
func (f delugeFake) present(hash string) bool { return f.Present(hash) }
func (f delugeFake) writes() (int, int) {
	counts := f.Counts()
	return counts.Adds, counts.Removes
}
func (f delugeFake) loseAdd() { f.LoseAddResponse() }
func (f delugeFake) recover() { f.RotateSession() }
func (f delugeFake) close()   { f.Close() }

type rtorrentFake struct{ *rtorrenttest.Server }

func (f rtorrentFake) input(seeding *gen.TorrentSeedingSettings) gen.TorrentClientInput {
	user, secret := rtorrenttest.Username, rtorrenttest.Secret
	return gen.TorrentClientInput{Url: ptr(f.Endpoint()), Mode: gen.TorrentClientMode(torrenttransport.RTorrentMode), Username: &user, Secret: &secret, Seeding: seeding}
}
func (f rtorrentFake) own(hash, dir string) {
	f.Set(hash, rtorrenttest.Torrent{"d.directory_base": dir, "d.name": "theirs.mp4", "d.complete": true,
		"d.completed_bytes": int64(10), "d.size_bytes": int64(10), "d.left_bytes": int64(0)})
}
func (f rtorrentFake) finish() {
	f.Set(managedHash, rtorrenttest.Torrent{"d.is_meta": false, "d.complete": true, "d.completed_bytes": int64(1 << 30),
		"d.left_bytes": int64(0), "d.ratio": int64(500), "d.timestamp.finished": time.Now().Add(-time.Minute).Unix(),
		"d.peers_complete": int64(3), "d.peers_accounted": int64(1)})
}
func (f rtorrentFake) setRatio(ratio float64) {
	f.Set(managedHash, rtorrenttest.Torrent{"d.ratio": int64(ratio * 1000)})
}
func (f rtorrentFake) savePath() string {
	dir, _ := f.Get(managedHash, "d.directory_base").(string)
	return dir
}
func (f rtorrentFake) present(hash string) bool { return f.Present(hash) }
func (f rtorrentFake) writes() (int, int) {
	counts := f.Counts()
	return counts.Loads, counts.Erases
}
func (f rtorrentFake) loseAdd() { f.LoseLoadResponse() }
func (f rtorrentFake) recover() { f.Recover() }
func (f rtorrentFake) close()   { f.Close() }

var clientFakes = map[string]func(root string) clientFake{
	"deluge":   func(root string) clientFake { return delugeFake{delugetest.New(root)} },
	"rtorrent": func(root string) clientFake { return rtorrentFake{rtorrenttest.New(root)} },
}

func forEachClient(t *testing.T, check func(*testing.T, store.DatabaseConfig, func(string) clientFake)) {
	for name, fake := range clientFakes {
		t.Run(name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) { check(t, db, fake) })
		})
	}
}

// clientHarness runs the managed movie lifecycle against one synthetic
// client. The client also holds a torrent that belongs to someone else.
type clientHarness struct {
	t      *testing.T
	ctx    context.Context
	config Config
	app    *App
	fake   clientFake
	id     string
}

func newClientHarness(t *testing.T, db store.DatabaseConfig, open func(string) clientFake, prepare func(clientFake)) *clientHarness {
	t.Helper()
	config := indexerTestConfig(t)
	config.Database = db
	h := newAutograbHarnessFor(t, openTestApp(t, config))
	linkImports(h.app)
	fake := open(config.DownloadDir)
	t.Cleanup(fake.close)
	fake.own(otherHash, filepath.Join(config.DownloadDir, qbittorrent.Category, "other"))
	if prepare != nil {
		prepare(fake)
	}
	seeding := defaultSeedingSettings()
	seeding.Removal, seeding.SeedPollSeconds = gen.TorrentSeedingSettingsRemovalRemoveData, 1
	if _, err := h.app.ReplaceTorrentClient(t.Context(), fake.input(&seeding)); err != nil {
		t.Fatal(err)
	}
	release := h.candidate(webAlpha, h.now)
	release.Release.Protocol = model.ProtocolTorrent
	release.Release.Download = "magnet:?xt=urn:btih:" + managedHash + "&tr=https%3A%2F%2Ftracker.invalid%2Fannounce"
	release.Release.Attributes = map[string]string{"minimumratio": "1", "minimumseedtime": "3600"}
	result := h.run(grabdecision.SourceRss, h.now, release)
	if result.Grabbed == nil {
		t.Fatal("torrent release was not grabbed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	return &clientHarness{t: t, ctx: ctx, config: config, app: h.app, fake: fake, id: result.Grabbed.ID}
}

func (h *clientHarness) start() {
	h.t.Helper()
	if err := h.app.Start(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	app := h.app
	h.t.Cleanup(func() { stopTestApp(h.t, app) })
}

func (h *clientHarness) row() *ent.Download {
	h.t.Helper()
	row, err := h.app.store.Catalog.Download.Get(h.ctx, h.id)
	if err != nil {
		h.t.Fatal(err)
	}
	return row
}

func (h *clientHarness) waitPhase(phase download.Phase, detail string) {
	h.t.Helper()
	waitUntil(h.t, h.ctx, func() bool {
		row, err := h.app.store.Catalog.Download.Get(h.ctx, h.id)
		return err == nil && row.Phase == phase && (detail == "" || row.Detail == detail)
	})
}

func (h *clientHarness) waitRetention(retention download.Retention) string {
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
func (h *clientHarness) finish() string {
	h.t.Helper()
	payload := filepath.Join(h.app.downloadDir, qbittorrent.Category, h.id, "movie.mp4")
	if err := os.MkdirAll(filepath.Dir(payload), 0700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(payload, []byte("movie payload"), 0600); err != nil {
		h.t.Fatal(err)
	}
	h.fake.finish()
	return payload
}

func TestTorrentClientLifecycle(t *testing.T) {
	forEachClient(t, func(t *testing.T, db store.DatabaseConfig, open func(string) clientFake) {
		h := newClientHarness(t, db, open, nil)
		h.start()
		h.waitPhase(download.PhaseDownloading, "torrent_pending")
		if row := h.row(); row.ClientID != managedHash || row.Private != nil {
			t.Fatalf("observed magnet = %+v", row)
		}
		if got, want := h.fake.savePath(), filepath.Join(h.app.downloadDir, qbittorrent.Category, h.id); got != want {
			t.Fatalf("save path = %q, want %q", got, want)
		}
		payload := h.finish()
		h.waitPhase(download.PhaseImported, "")
		h.waitRetention(download.RetentionSeeding)
		if adds, removes := h.fake.writes(); adds != 1 || removes != 0 {
			t.Fatalf("before the seed goal: adds=%d removes=%d", adds, removes)
		}
		// The policy asks to remove data, but the library shares it.
		h.fake.setRatio(1.5)
		if detail := h.waitRetention(download.RetentionRemoved); detail != downloads.RetentionKeptLinked {
			t.Fatalf("retention detail = %q", detail)
		}
		assertFile(t, payload, true)
		if adds, removes := h.fake.writes(); adds != 1 || removes != 1 || !h.fake.present(otherHash) || h.fake.present(managedHash) {
			t.Fatalf("after the seed goal: adds=%d removes=%d", adds, removes)
		}
	})
}

func TestTorrentClientRestartAfterLostAddResponse(t *testing.T) {
	forEachClient(t, func(t *testing.T, db store.DatabaseConfig, open func(string) clientFake) {
		h := newClientHarness(t, db, open, clientFake.loseAdd)
		if err := h.app.Start(h.ctx); err != nil {
			t.Fatal(err)
		}
		h.waitPhase(download.PhaseSubmissionUnknown, "client_observation_unavailable")
		if row := h.row(); !row.AddIntent || row.ClientID != "" {
			t.Fatalf("lost add = %+v", row)
		}
		stopTestApp(t, h.app)
		if err := h.app.Close(); err != nil {
			t.Fatal(err)
		}

		h.fake.recover()
		h.app = openTestApp(t, h.config)
		h.start()
		h.waitPhase(download.PhaseDownloading, "torrent_pending")
		h.finish()
		h.waitPhase(download.PhaseImported, "")
		if row := h.row(); row.ClientID != managedHash {
			t.Fatalf("recovered download = %+v", row)
		}
		if adds, _ := h.fake.writes(); adds != 1 {
			t.Fatalf("restart repeated the add: %d adds", adds)
		}
	})
}

func TestTorrentClientNeverAdoptsDuplicate(t *testing.T) {
	forEachClient(t, func(t *testing.T, db store.DatabaseConfig, open func(string) clientFake) {
		h := newClientHarness(t, db, open, func(fake clientFake) { fake.own(managedHash, "/elsewhere") })
		h.start()
		h.waitPhase(download.PhaseFailed, "add_rejected")
		if row := h.row(); row.ClientID != "" || row.Retention == download.RetentionSeeding {
			t.Fatalf("rejected download = %+v", row)
		}
		if adds, removes := h.fake.writes(); adds != 0 || removes != 0 || !h.fake.present(managedHash) {
			t.Fatalf("existing torrent changed: adds=%d removes=%d", adds, removes)
		}
	})
}

func TestTorrentClientFileAdd(t *testing.T) {
	const info = "d6:lengthi1e4:name9:movie.mp412:piece lengthi16384e6:pieces20:01234567890123456789e"
	metainfo := []byte("d8:announce27:https://tracker.invalid/ann4:info" + info + "e")
	root := t.TempDir()
	savePath := filepath.Join(root, qbittorrent.Category, "01890a5d-ac96-774b-bcce-b302099a8057")
	for name, open := range clientFakes {
		t.Run(name, func(t *testing.T) {
			fake := open(root)
			defer fake.close()
			input := fake.input(nil)
			config := qbittorrent.Config{URL: *input.Url, Mode: qbittorrent.AuthMode(input.Mode), Secret: *input.Secret}
			if input.Username != nil {
				config.User = *input.Username
			}
			client, err := torrenttransport.NewTransports().Open(config, root)
			if err != nil {
				t.Fatal(err)
			}
			defer client.CloseIdleConnections()
			if err := client.EnsureCategory(t.Context(), qbittorrent.Category); err != nil {
				t.Fatal(err)
			}
			hash, err := client.Add(t.Context(), qbittorrent.AddRequest{File: metainfo, Category: qbittorrent.Category, SavePath: savePath})
			if err != nil || len(hash) != 40 {
				t.Fatalf("add = %q, %v", hash, err)
			}
			found, err := client.List(t.Context(), qbittorrent.Category, hash)
			if err != nil || len(found) != 1 || found[0].SavePath != savePath || found[0].ContentPath != filepath.Join(savePath, "movie.mp4") {
				t.Fatalf("list = %+v, %v", found, err)
			}
			if _, err := client.Add(t.Context(), qbittorrent.AddRequest{File: metainfo, Category: qbittorrent.Category, SavePath: savePath}); err != qbittorrent.ErrRejected {
				t.Fatalf("second add = %v", err)
			}
			if _, err := client.Add(t.Context(), qbittorrent.AddRequest{File: []byte("not a torrent"), SavePath: savePath}); err != qbittorrent.ErrRejected {
				t.Fatalf("invalid add = %v", err)
			}
			all, err := client.List(t.Context(), qbittorrent.Category, "")
			if err != nil || len(all) != 1 {
				t.Fatalf("unscoped list = %+v, %v", all, err)
			}
			if err := client.Remove(t.Context(), hash, false); err != nil {
				t.Fatal(err)
			}
			if err := client.Remove(t.Context(), hash, false); err != nil {
				t.Fatalf("removing an absent torrent = %v", err)
			}
		})
	}
}

func TestRTorrentRemoveDeletesOnlyManagedData(t *testing.T) {
	root := t.TempDir()
	fake := rtorrenttest.New(root)
	defer fake.Close()
	managed := filepath.Join(root, qbittorrent.Category, "01890a5d-ac96-774b-bcce-b302099a8057")
	outside := filepath.Join(root, "elsewhere")
	for _, dir := range []string{managed, outside} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "movie.mp4"), []byte("payload"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	fake.Set(managedHash, rtorrenttest.Torrent{"d.directory_base": managed})
	fake.Set(otherHash, rtorrenttest.Torrent{"d.directory_base": outside})
	client, err := torrenttransport.NewTransports().Open(qbittorrent.Config{URL: fake.Endpoint(), Mode: torrenttransport.RTorrentMode, User: rtorrenttest.Username, Secret: rtorrenttest.Secret}, root)
	if err != nil {
		t.Fatal(err)
	}
	for _, hash := range []string{managedHash, otherHash} {
		if err := client.Remove(t.Context(), hash, true); err != nil {
			t.Fatal(err)
		}
	}
	assertFile(t, filepath.Join(managed, "movie.mp4"), false)
	assertFile(t, managed, false)
	assertFile(t, filepath.Join(outside, "movie.mp4"), true)
	if counts := fake.Counts(); counts.Erases != 2 {
		t.Fatalf("erases = %d", counts.Erases)
	}
}

func TestDelugeObservation(t *testing.T) {
	progress := func(v float64) *float64 { return &v }
	for name, tc := range map[string]struct {
		status deluge.Status
		want   qbittorrent.Status
		active bool
	}{
		"magnet":      {deluge.Status{State: "Downloading", Progress: progress(0), Finished: boolPointer(false)}, qbittorrent.Pending, true},
		"downloading": {deluge.Status{State: "Downloading", Progress: progress(0.5), Finished: boolPointer(false), Private: boolPointer(true), Wanted: 10, Done: 5}, qbittorrent.Pending, true},
		"paused":      {deluge.Status{State: "Paused", Progress: progress(0.5), Finished: boolPointer(false), Private: boolPointer(true), Wanted: 10, Done: 5}, qbittorrent.Pending, false},
		"checking":    {deluge.Status{State: "Checking", Progress: progress(1), Finished: boolPointer(true), Private: boolPointer(true), Wanted: 10, Done: 10}, qbittorrent.Checking, false},
		"seeding":     {deluge.Status{State: "Seeding", Progress: progress(1), Finished: boolPointer(true), Private: boolPointer(false), Wanted: 10, Done: 10}, qbittorrent.Complete, false},
		"queued seed": {deluge.Status{State: "Queued", Progress: progress(1), Finished: boolPointer(true), Private: boolPointer(false), Wanted: 10, Done: 10}, qbittorrent.Complete, false},
		"error":       {deluge.Status{State: "Error", Progress: progress(0.5), Finished: boolPointer(false), Private: boolPointer(false)}, qbittorrent.Failed, false},
		"unsafe name": {deluge.Status{Name: "../x", State: "Seeding", Progress: progress(1), Finished: boolPointer(true), Private: boolPointer(false), Wanted: 10, Done: 10}, qbittorrent.Pending, false},
	} {
		if tc.status.Name == "" {
			tc.status.Name = "movie.mkv"
		}
		tc.status.SavePath = "/save"
		got := torrenttransport.DelugeSnapshot(tc.status, qbittorrent.Category)
		if got.Status() != tc.want || got.Active() != tc.active || (got.Private != nil) != (tc.status.Private != nil) {
			t.Errorf("%s: state %q = %s, active %t, private %v", name, got.State, got.Status(), got.Active(), got.Private)
		}
	}
}

func TestRTorrentObservation(t *testing.T) {
	base := rtorrent.Status{Hash: managedHash, SavePath: "/save", Name: "movie.mkv", Started: true, Active: true, SizeBytes: 10, LeftBytes: 5, CompletedBytes: 5}
	with := func(change func(*rtorrent.Status)) rtorrent.Status {
		s := base
		change(&s)
		return s
	}
	complete := func(s *rtorrent.Status) { s.Complete, s.CompletedBytes, s.LeftBytes = true, 10, 0 }
	now := time.Now()
	for name, tc := range map[string]struct {
		status rtorrent.Status
		want   qbittorrent.Status
		active bool
	}{
		"downloading": {base, qbittorrent.Pending, true},
		"meta":        {with(func(s *rtorrent.Status) { s.Meta, s.Name = true, "" }), qbittorrent.Pending, true},
		"stopped":     {with(func(s *rtorrent.Status) { s.Started = false }), qbittorrent.Pending, false},
		"checking":    {with(func(s *rtorrent.Status) { complete(s); s.Checking, s.Complete = true, false }), qbittorrent.Checking, false},
		"seeding":     {with(complete), qbittorrent.Complete, false},
		"closed seed": {with(func(s *rtorrent.Status) { complete(s); s.Active = false }), qbittorrent.Complete, false},
		"hash failed": {with(func(s *rtorrent.Status) { s.HashFailed = true }), qbittorrent.Failed, false},
		"tracker msg": {with(func(s *rtorrent.Status) { s.Message = "Tracker: timeout" }), qbittorrent.Pending, true},
	} {
		got := torrenttransport.RTorrentSnapshot(tc.status, qbittorrent.Category, now)
		if got.Status() != tc.want || got.Active() != tc.active || (got.Private == nil) != tc.status.Meta {
			t.Errorf("%s: state %q = %s, active %t", name, got.State, got.Status(), got.Active())
		}
	}
	seeding := with(func(s *rtorrent.Status) { complete(s); s.Ratio, s.FinishedAt = 1.25, now.Add(-time.Hour) })
	if got := torrenttransport.RTorrentSnapshot(seeding, qbittorrent.Category, now); got.Ratio != 1.25 || got.SeedingTime != 3600 {
		t.Errorf("seeding = %+v", got)
	}
}

func TestTorrentClientSettingsRoundTrip(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		handler, err := httpapi.New(app, "http://127.0.0.1:7979")
		if err != nil {
			t.Fatal(err)
		}
		login, err := app.Login(t.Context(), "test-owner", "synthetic indexer test password")
		if err != nil {
			t.Fatal(err)
		}
		secrets := []string{delugetest.Secret, rtorrenttest.Secret, rtorrenttest.Username}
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
			req.AddCookie(&http.Cookie{Name: "__Host-br_session", Value: login.Token})
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			body := response.Body.String()
			for _, secret := range secrets {
				if strings.Contains(body, secret) {
					t.Fatalf("%s %s echoed credentials", method, suffix)
				}
			}
			if response.Code != want {
				t.Fatalf("%s %s = %d, want %d: %s", method, suffix, response.Code, want, body)
			}
			return body
		}
		current := func() gen.TorrentClient {
			t.Helper()
			var got gen.TorrentClient
			if err := json.Unmarshal([]byte(request(http.MethodGet, "", nil, http.StatusOK)), &got); err != nil {
				t.Fatal(err)
			}
			return got
		}

		// Deluge signs in with the Web UI password only.
		dl := delugetest.New(config.DownloadDir)
		defer dl.Close()
		request(http.MethodPut, "", map[string]any{"mode": "deluge", "url": dl.URL}, http.StatusUnprocessableEntity)
		request(http.MethodPut, "", map[string]any{"mode": "deluge", "url": dl.URL, "secret": delugetest.Secret, "username": "x"}, http.StatusUnprocessableEntity)
		request(http.MethodPut, "", map[string]any{"mode": "deluge", "url": dl.URL + "/", "secret": delugetest.Secret}, http.StatusOK)
		if got := current(); !got.Configured || got.Mode == nil || *got.Mode != "deluge" || got.Url == nil || *got.Url != dl.URL {
			t.Fatalf("saved Deluge settings = %+v", got)
		}
		if body := request(http.MethodPost, "/test", nil, http.StatusOK); !strings.Contains(body, delugetest.Version) {
			t.Fatalf("Deluge connection test = %s", body)
		}
		dl.SetConnected(false)
		if body := request(http.MethodPost, "/test", nil, http.StatusUnprocessableEntity); !strings.Contains(body, "not connected to a daemon") {
			t.Fatalf("disconnected Deluge = %s", body)
		}

		// rTorrent accepts an unauthenticated loopback gateway.
		rt := rtorrenttest.New(config.DownloadDir)
		defer rt.Close()
		request(http.MethodPut, "", map[string]any{"mode": "rtorrent", "url": rt.Endpoint(), "username": rtorrenttest.Username}, http.StatusUnprocessableEntity)
		request(http.MethodPut, "", map[string]any{"mode": "rtorrent", "url": rt.Endpoint()}, http.StatusOK)
		if got := current(); !got.Configured || got.Mode == nil || *got.Mode != "rtorrent" {
			t.Fatalf("saved rTorrent settings = %+v", got)
		}
		// The fake requires credentials.
		request(http.MethodPost, "/test", nil, http.StatusUnprocessableEntity)
		request(http.MethodPut, "", map[string]any{"mode": "rtorrent", "url": rt.Endpoint(), "username": rtorrenttest.Username, "secret": rtorrenttest.Secret}, http.StatusOK)
		if body := request(http.MethodPost, "/test", nil, http.StatusOK); !strings.Contains(body, rtorrent.Version) {
			t.Fatalf("rTorrent connection test = %s", body)
		}
		rt.SetVersion("0.9.9")
		if body := request(http.MethodPost, "/test", nil, http.StatusUnprocessableEntity); !strings.Contains(body, "Use rTorrent 0.9.8") {
			t.Fatalf("unsupported rTorrent = %s", body)
		}
		// Other modes still require a secret.
		request(http.MethodPut, "", map[string]any{"mode": "bearer", "url": rt.URL}, http.StatusUnprocessableEntity)
	})
}

func TestTorrentTargetsSeparateNewModes(t *testing.T) {
	seen := map[string]qbittorrent.AuthMode{}
	for _, mode := range []qbittorrent.AuthMode{qbittorrent.Cookie, torrenttransport.TransmissionMode, torrenttransport.DelugeMode, torrenttransport.RTorrentMode} {
		target := torrenttransport.Target(qbittorrent.Config{URL: "http://client.invalid", Mode: mode})
		if other, ok := seen[target]; ok {
			t.Fatalf("%s and %s share a target", mode, other)
		}
		seen[target] = mode
	}
}

func TestRTorrentFreeSpace(t *testing.T) {
	fake := rtorrenttest.New(t.TempDir())
	defer fake.Close()
	root := t.TempDir()
	client, err := torrenttransport.NewRTorrentDownloader(qbittorrent.Config{URL: fake.Endpoint(), User: rtorrenttest.Username, Secret: rtorrenttest.Secret}, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.FreeSpace(t.Context()); !errors.Is(err, torrenttransport.ErrRTorrentFreeSpace) {
		t.Fatalf("no managed torrent: %v", err)
	}
	dir := filepath.Join(root, "bonnyread", "attempt")
	fake.Set(managedHash, rtorrenttest.Torrent{"d.directory_base": dir})
	space, err := client.FreeSpace(t.Context())
	if err != nil || space.DefaultSavePath != dir || space.Available == nil || *space.Available != rtorrenttest.FreeBytes {
		t.Fatalf("space = %+v, %v", space, err)
	}
}

// TestTorrentClientPollAndUnmanaged covers the client poll schedule
// (DLD-035, DLD-119) and the unmanaged listing (DLD-037) on every client.
func TestTorrentClientPollAndUnmanaged(t *testing.T) {
	forEachClient(t, func(t *testing.T, db store.DatabaseConfig, open func(string) clientFake) {
		h := newClientHarness(t, db, open, nil)
		if _, err := h.app.store.Catalog.Schedule.Get(h.ctx, downloads.ClientPollKey(torrenttransport.MovieClientID)); err != nil {
			t.Fatalf("poll schedule: %v", err)
		}
		// A submitting Download keeps the client on the fast band.
		if got := h.app.downloadWorkers().Poll(h.ctx, torrenttransport.MovieClientID); got != dlclient.DefaultPollBands.Fast {
			t.Fatalf("poll interval = %v", got)
		}
		items, err := h.app.ListUnmanagedDownloadItems(h.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(items.Items) != 1 || items.Items[0].Ref != otherHash || items.Items[0].ClientId != torrenttransport.MovieClientID {
			t.Fatalf("unmanaged = %+v", items.Items)
		}
		if err := h.app.DeleteTorrentClient(h.ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := h.app.store.Catalog.Schedule.Get(h.ctx, downloads.ClientPollKey(torrenttransport.MovieClientID)); !ent.IsNotFound(err) {
			t.Fatalf("poll schedule after delete: %v", err)
		}
	})
}

func defaultSeedingSettings() gen.TorrentSeedingSettings {
	return seedSettingsResponse(torrenttransport.DefaultSeedSettings())
}
