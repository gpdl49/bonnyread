//go:build darwin || linux

package app

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

const blackholeInfo = "d6:lengthi13e4:name9:movie.mp412:piece lengthi16384e6:pieces20:01234567890123456789e"

var blackholeMetainfo = []byte("d8:announce27:https://tracker.invalid/ann4:info" + blackholeInfo + "e")

func canonicalDir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func blackholeInput(watch, completed string, settle int64) gen.TorrentClientInput {
	return gen.TorrentClientInput{Mode: gen.TorrentClientMode(blackholeMode),
		Blackhole: &gen.TorrentBlackholeSettings{WatchDir: watch, CompletedDir: completed, SettleSeconds: &settle}}
}

func TestBlackholeLifecycle(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		const indexerKey = "synthetic-blackhole-key"
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("t") {
			case "caps":
				fmt.Fprint(w, `<caps><searching><movie-search available="yes" supportedParams="q,year"/></searching><categories><category id="2000" name="Movies"/></categories></caps>`)
			case "get":
				_, _ = w.Write(blackholeMetainfo)
			default:
				fmt.Fprint(w, `<rss><channel></channel></rss>`)
			}
		}))
		defer provider.Close()

		config := indexerTestConfig(t)
		config.Database = db
		config.BlackholeOwner = store.BlackholeOwner{Node: uuid.New(), Namespace: uuid.New()}
		h := newAutograbHarnessFor(t, openTestApp(t, config))
		watch := canonicalDir(t, filepath.Join(t.TempDir(), "watch"))
		completed := canonicalDir(t, filepath.Join(h.app.downloadDir, "completed"))
		if _, err := h.app.ReplaceTorrentClient(t.Context(), blackholeInput(watch, completed, 1)); err != nil {
			t.Fatal(err)
		}
		source, _, err := h.app.CreateIndexer(t.Context(), gen.IndexerCreate{Name: "Synthetic Torznab", Driver: "torznab",
			BaseUrl: provider.URL, ApiKey: nullable.NewNullableWithValue(indexerKey)})
		if err != nil {
			t.Fatal(err)
		}
		h.indexer = source.Id.String()
		release := h.candidate(webAlpha, h.now)
		release.release.Protocol = model.ProtocolTorrent
		release.release.Download = provider.URL + "/api?t=get&id=synthetic"
		result := h.run(grabdecision.SourceRss, h.now, release)
		if result.Grabbed == nil {
			t.Fatal("torrent release was not grabbed")
		}
		id := result.Grabbed.ID
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		wait := func(app *App, phase download.Phase, detail string) {
			t.Helper()
			waitUntil(t, ctx, func() bool {
				row, err := app.store.Catalog.Download.Get(ctx, id)
				return err == nil && row.Phase == phase && (detail == "" || row.Detail == detail)
			})
		}

		app := h.app
		if err := app.Start(ctx); err != nil {
			t.Fatal(err)
		}
		wait(app, download.PhaseDownloading, "blackhole_published")
		published := filepath.Join(watch, id+".torrent")
		if data, err := os.ReadFile(published); err != nil || !bytes.Equal(data, blackholeMetainfo) {
			t.Fatalf("published torrent = %q, %v", data, err)
		}
		wait(app, download.PhaseDownloading, "blackhole_waiting")

		// A restart observes again and never publishes a second time.
		stopTestApp(t, app)
		if err := app.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(published); err != nil {
			t.Fatal(err)
		}
		app = openTestApp(t, config)
		if err := app.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopTestApp(t, app) })
		payload := filepath.Join(completed, id, "movie.mp4")
		if err := os.MkdirAll(filepath.Dir(payload), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(payload, []byte("movie payload"), 0600); err != nil {
			t.Fatal(err)
		}
		wait(app, download.PhaseImported, "")
		row, err := app.store.Catalog.Download.Get(ctx, id)
		if err != nil || row.Retention != download.RetentionNone || row.ClientID != "" || row.Removal != nil {
			t.Fatalf("imported blackhole download = %+v, %v", row, err)
		}
		// Nothing is removed from either folder, and nothing is published again.
		assertFile(t, payload, true)
		assertFile(t, published, false)
	})
}

func TestBlackholeSettings(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		watch := canonicalDir(t, filepath.Join(t.TempDir(), "watch"))
		completed := canonicalDir(t, filepath.Join(app.downloadDir, "completed"))
		if _, err := app.ReplaceTorrentClient(t.Context(), blackholeInput(watch, completed, 60)); err == nil {
			t.Fatal("a node without a blackhole identity saved one")
		}

		app.blackholeOwner = store.BlackholeOwner{Node: uuid.New(), Namespace: uuid.New()}
		outside := canonicalDir(t, filepath.Join(t.TempDir(), "outside"))
		for name, input := range map[string]gen.TorrentClientInput{
			"completed outside downloads": blackholeInput(watch, outside, 60),
			"download root":               blackholeInput(watch, app.downloadDir, 60),
			"nested":                      blackholeInput(filepath.Join(completed), completed, 60),
			"relative":                    blackholeInput("watch", completed, 60),
			"missing":                     blackholeInput(filepath.Join(watch, "missing"), completed, 60),
			"settle":                      blackholeInput(watch, completed, 0),
			"with url": func() gen.TorrentClientInput {
				i := blackholeInput(watch, completed, 60)
				i.Url = ptr("http://x.invalid")
				return i
			}(),
			"without folders": {Mode: gen.TorrentClientMode(blackholeMode)},
		} {
			if _, err := app.ReplaceTorrentClient(t.Context(), input); err == nil {
				t.Errorf("%s: saved", name)
			}
		}
		saved, err := app.ReplaceTorrentClient(t.Context(), blackholeInput(watch, completed, 30))
		if err != nil {
			t.Fatal(err)
		}
		got, err := app.GetTorrentClient(t.Context())
		if err != nil || !got.Configured || got.Blackhole == nil || got.Blackhole.WatchDir != watch || got.Blackhole.CompletedDir != completed ||
			*got.Blackhole.SettleSeconds != 30 || saved.Blackhole.WatchDir != watch || *saved.Blackhole.SettleSeconds != 30 {
			t.Fatalf("saved blackhole = %+v, %v", got, err)
		}
		if result, err := app.TestTorrentClient(t.Context()); err != nil || result.WebApiVersion != "blackhole" {
			t.Fatalf("connection test = %+v, %v", result, err)
		}
		row, err := app.store.Catalog.TorrentClient.Get(t.Context(), movieTorrentClientID)
		if err != nil || row.Secret != "" || row.Username != "" {
			t.Fatalf("blackhole stored credentials: %v", err)
		}

		// A replaced folder has a new identity.
		if err := os.Remove(watch); err != nil {
			t.Fatal(err)
		}
		canonicalDir(t, watch)
		if _, err := app.TestTorrentClient(t.Context()); err == nil {
			t.Fatal("replaced watch folder passed the connection test")
		}
		// Another node cannot use it.
		app.blackholeOwner = store.BlackholeOwner{Node: uuid.New(), Namespace: uuid.New()}
		if _, err := app.TestTorrentClient(t.Context()); err == nil {
			t.Fatal("foreign node passed the connection test")
		}
	})
}
