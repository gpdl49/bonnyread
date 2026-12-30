package app

import (
	"context"
	"encoding/json"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestTorrentAutograbDelayThenSeededImport(t *testing.T) {
	h := newAutograbHarness(t)
	linkImports(h.app)
	h.useDelay(20 * time.Minute)
	fake := qbtest.New(h.app.downloadDir, qbittorrent.Cookie)
	defer fake.Close()
	configureFakeTorrent(t, h.app, fake)
	release := h.candidate(webAlpha, h.now)
	release.Release.Protocol = model.ProtocolTorrent
	release.Release.Download = "magnet:?xt=urn:btih:" + qbtest.Hash

	result := h.run(grabdecision.SourceRss, h.now, release)
	if result.Grabbed != nil || result.Held != release.Key() || !result.DueAt.Equal(h.now.Add(20*time.Minute)) {
		t.Fatalf("automatic grab did not use the torrent delay: %+v", result)
	}
	result = h.run(grabdecision.SourceResolve, result.DueAt.Add(time.Second))
	if result.Grabbed == nil {
		t.Fatal("due torrent hold was not grabbed")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := h.app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.app.Stop(stop); err != nil {
			t.Error(err)
		}
	}()
	waitUntil(t, ctx, func() bool {
		_, adds, _ := fake.Counts()
		return adds == 1
	})
	path := filepath.Join(fake.LastAdd().SavePath, "movie.mp4")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("movie payload"), 0600); err != nil {
		t.Fatal(err)
	}
	fake.SetState("checkingUP", 1, 0)
	waitUntil(t, ctx, func() bool {
		row, err := h.app.store.Catalog.Download.Get(ctx, result.Grabbed.ID)
		return err == nil && row.Phase == download.PhaseDownloading && row.Detail == "torrent_checking"
	})
	fake.SetState("uploading", 1, 0)
	var libraryPath string
	waitUntil(t, ctx, func() bool {
		row, err := h.app.store.Catalog.Download.Get(ctx, result.Grabbed.ID)
		if err != nil || row.Phase != download.PhaseImported {
			return false
		}
		if row.ClientID != qbtest.Hash {
			t.Fatalf("client ID = %q", row.ClientID)
		}
		libraryPath = row.LibraryPath
		return true
	})
	root, err := libraryroots.DefaultMovieRoot(ctx, h.app.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	source, sourceErr := os.Stat(path)
	library, libraryErr := os.Stat(filepath.Join(root.Path, libraryPath))
	if sourceErr != nil || libraryErr != nil || !os.SameFile(source, library) {
		t.Fatalf("source and library should share an inode: %v, %v", sourceErr, libraryErr)
	}
	if _, adds, deletes := fake.Counts(); adds != 1 || deletes != 0 {
		t.Fatalf("seeding torrent mutated after add: adds=%d deletes=%d", adds, deletes)
	}
}

func configureFakeTorrent(t *testing.T, app *App, fake *qbtest.Server) {
	t.Helper()
	config := fake.Config()
	input := gen.TorrentClientInput{Url: ptr(config.URL), Mode: gen.TorrentClientMode(config.Mode), Secret: &config.Secret}
	if config.User != "" {
		input.Username = &config.User
	}
	if _, err := app.ReplaceTorrentClient(t.Context(), input); err != nil {
		t.Fatal(err)
	}
}

func TestTorrentClientSettingsAreWriteOnly(t *testing.T) {
	app := openIndexerTestApp(t)
	fake := qbtest.New(app.downloadDir, qbittorrent.Qui)
	defer fake.Close()
	handler, err := httpapi.New(app, "http://127.0.0.1:7979")
	if err != nil {
		t.Fatal(err)
	}
	login, err := app.Login(t.Context(), "test-owner", "synthetic indexer test password")
	if err != nil {
		t.Fatal(err)
	}

	request := func(method, suffix, settings string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/settings/download-client"+suffix, strings.NewReader(settings))
		req.Header.Set("Origin", "http://127.0.0.1:7979")
		if settings != "" {
			req.Header.Set("Content-Type", mime.TypeByExtension(".json"))
		}
		req.AddCookie(&http.Cookie{Name: "bonnyread_session", Value: login.Token})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		body := response.Body.String()
		if strings.Contains(body, fake.Secret) || strings.Contains(body, fake.Username) {
			t.Fatal("configuration response echoed credentials")
		}
		if response.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, suffix, response.Code, want, body)
		}
		return body
	}
	config := func(url string) string {
		data, err := json.Marshal(map[string]string{"mode": "qui", "url": url, "secret": fake.Secret})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	request(http.MethodPut, "", config(fake.URL+"/proxy/"+fake.Secret), http.StatusUnprocessableEntity)
	request(http.MethodPut, "", config(fake.URL), http.StatusOK)
	request(http.MethodGet, "", "", http.StatusOK)
	if got := request(http.MethodPost, "/test", "", http.StatusOK); !strings.Contains(got, "2.14.1") {
		t.Fatalf("connection test = %s", got)
	}
	// A separate application instance shares the catalog, and caches a
	// connection before the first instance changes or deletes the settings.
	replica := &App{store: app.store, downloadDir: app.downloadDir}
	defer replica.closeTorrentClient()
	if result, err := replica.TestTorrentClient(t.Context()); err != nil || result.WebApiVersion != "2.14.1" {
		t.Fatalf("second instance could not use the catalog settings: %v", err)
	}
	cached, err := replica.torrentClient(t.Context())
	if err != nil || cached == nil {
		t.Fatalf("could not load connection: %v", err)
	}

	replacement := qbtest.New(app.downloadDir, qbittorrent.Cookie)
	defer replacement.Close()
	configureFakeTorrent(t, app, replacement)
	if result, err := replica.TestTorrentClient(t.Context()); err != nil || result.WebApiVersion != "2.14.1" {
		t.Fatalf("second instance did not pick up the replacement: %v", err)
	}
	current, err := replica.torrentClient(t.Context())
	if err != nil || current == nil || current.Target == cached.Target || current.URL() != replacement.URL {
		t.Fatalf("second instance reused an outdated transport: %v", err)
	}

	// A sanitised restore preserves the URL and mode and blanks credentials.
	if err := app.store.Catalog.TorrentClient.UpdateOneID(torrenttransport.MovieClientID).SetSecret("").SetUsername("").Exec(t.Context()); err != nil {
		t.Fatal(err)
	}
	settings, err := replica.GetTorrentClient(t.Context())
	if err != nil || settings.Configured || settings.Url == nil || *settings.Url != replacement.URL {
		t.Fatalf("sanitised settings did not require credentials: %v", err)
	}
	if client, err := replica.torrentClient(t.Context()); err != nil || client != nil {
		t.Fatalf("sanitised settings produced a connection: %v", err)
	}
	configureFakeTorrent(t, app, replacement)
	if _, err := replica.TestTorrentClient(t.Context()); err != nil {
		t.Fatal(err)
	}
	request(http.MethodDelete, "", "", http.StatusNoContent)
	request(http.MethodPost, "/test", "", http.StatusConflict)
	if client, err := replica.torrentClient(t.Context()); err != nil || client != nil {
		t.Fatalf("second instance still has a connection after deletion: %v", err)
	}
}
