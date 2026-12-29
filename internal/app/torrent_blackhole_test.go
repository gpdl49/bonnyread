//go:build darwin || linux

package app

import (
	"bytes"
	"context"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpolicy"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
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
		// Without an override the node registry provides the identity.
		if !app.blackholeOwner.Valid() {
			t.Fatal("no registry-derived blackhole identity")
		}
		outside := canonicalDir(t, filepath.Join(t.TempDir(), "outside"))
		for name, input := range map[string]gen.TorrentClientInput{
			"completed outside downloads": blackholeInput(watch, outside, 60),
			"download root":               blackholeInput(watch, app.downloadDir, 60),
			"nested":                      blackholeInput(filepath.Join(completed), completed, 60),
			"relative":                    blackholeInput("watch", completed, 60),
			"missing":                     blackholeInput(filepath.Join(watch, "missing"), completed, 60),
			"settle":                      blackholeInput(watch, completed, 0),
			"negative max age": func() gen.TorrentClientInput {
				i := blackholeInput(watch, completed, 60)
				i.Blackhole.MaxAgeSeconds = ptr(int64(-1))
				return i
			}(),
			"max age over a year": func() gen.TorrentClientInput {
				i := blackholeInput(watch, completed, 60)
				i.Blackhole.MaxAgeSeconds = ptr(int64(maxBlackholeMaxAge + 1))
				return i
			}(),
			"unknown max age action": func() gen.TorrentClientInput {
				i := blackholeInput(watch, completed, 60)
				i.Blackhole.MaxAgeAction = ptr(gen.TorrentBlackholeSettingsMaxAgeAction("stop"))
				return i
			}(),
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
		// The max_age policy defaults to notify after 7 days; magnets stay off.
		if *got.Blackhole.MaxAgeSeconds != defaultBlackholeMaxAge || *got.Blackhole.MaxAgeAction != "notify" || *got.Blackhole.SaveMagnetFiles {
			t.Fatalf("blackhole defaults = %+v", got.Blackhole)
		}
		custom := blackholeInput(watch, completed, 30)
		custom.Blackhole.MaxAgeSeconds, custom.Blackhole.MaxAgeAction = ptr(int64(0)), ptr(gen.TorrentBlackholeSettingsMaxAgeActionFail)
		custom.Blackhole.SaveMagnetFiles = ptr(true)
		if _, err := app.ReplaceTorrentClient(t.Context(), custom); err != nil {
			t.Fatal(err)
		}
		if got, err := app.GetTorrentClient(t.Context()); err != nil || *got.Blackhole.MaxAgeSeconds != 0 ||
			*got.Blackhole.MaxAgeAction != "fail" || !*got.Blackhole.SaveMagnetFiles {
			t.Fatalf("custom blackhole = %+v, %v", got.Blackhole, err)
		}
		// The setting is the default max_age download policy (DLD-059).
		if p, err := app.store.Catalog.DownloadPolicy.Get(t.Context(), policy.DefaultBlackholeAgeID); err != nil || p.Enabled ||
			p.Action != downloadpolicy.ActionFail {
			t.Fatalf("blackhole max_age policy = %+v, %v", p, err)
		}
		custom.Blackhole.MaxAgeSeconds = ptr(int64(3600))
		if _, err := app.ReplaceTorrentClient(t.Context(), custom); err != nil {
			t.Fatal(err)
		}
		if p, err := app.store.Catalog.DownloadPolicy.Get(t.Context(), policy.DefaultBlackholeAgeID); err != nil || !p.Enabled ||
			p.AfterSeconds != 3600 || p.Action != downloadpolicy.ActionFail {
			t.Fatalf("blackhole max_age policy = %+v, %v", p, err)
		}
		if result, err := app.TestTorrentClient(t.Context()); err != nil || result.WebApiVersion != "blackhole" {
			t.Fatalf("connection test = %+v, %v", result, err)
		}
		row, err := app.store.Catalog.TorrentClient.Get(t.Context(), movieTorrentClientID)
		if err != nil || row.Secret != "" || row.Username != "" {
			t.Fatalf("blackhole stored credentials: %v", err)
		}

		// A replaced folder has a new identity. The replacement exists before
		// the original goes, so the filesystem cannot reuse its inode number.
		replacement := watch + ".new"
		if err := os.Mkdir(replacement, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(watch); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, watch); err != nil {
			t.Fatal(err)
		}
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

func TestRegistryBlackholeOwner(t *testing.T) {
	state := t.TempDir()
	first, err := registryBlackholeOwner(state, "node-a")
	if err != nil || !first.Valid() {
		t.Fatalf("owner = %+v, %v", first, err)
	}
	if again, err := registryBlackholeOwner(state, "node-a"); err != nil || again != first {
		t.Fatalf("not stable across restarts: %+v, %v", again, err)
	}
	if other, err := registryBlackholeOwner(state, "node-b"); err != nil || other.Node == first.Node || other.Namespace != first.Namespace {
		t.Fatalf("another node ID = %+v, %v", other, err)
	}
	if fresh, err := registryBlackholeOwner(t.TempDir(), "node-a"); err != nil || fresh.Node != first.Node || fresh.Namespace == first.Namespace {
		t.Fatalf("a new state directory = %+v, %v", fresh, err)
	}
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, blackholeNamespaceFile), []byte("not a uuid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := registryBlackholeOwner(broken, "node-a"); err == nil {
		t.Fatal("accepted a corrupt namespace file")
	}
	// The variables still override the registry.
	config := indexerTestConfig(t)
	override := store.BlackholeOwner{Node: uuid.New(), Namespace: uuid.New()}
	config.BlackholeOwner = override
	if app := openTestApp(t, config); app.blackholeOwner != override {
		t.Fatalf("override ignored: %+v", app.blackholeOwner)
	}
}

// blackholeHarness grabs one release into a saved blackhole.
func blackholeHarness(t *testing.T, db store.DatabaseConfig, download string, configure func(*gen.TorrentBlackholeSettings)) (*App, string, string, string) {
	t.Helper()
	config := indexerTestConfig(t)
	config.Database = db
	h := newAutograbHarnessFor(t, openTestApp(t, config))
	watch := canonicalDir(t, filepath.Join(t.TempDir(), "watch"))
	completed := canonicalDir(t, filepath.Join(h.app.downloadDir, "completed"))
	input := blackholeInput(watch, completed, 1)
	configure(input.Blackhole)
	if _, err := h.app.ReplaceTorrentClient(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	release := h.candidate(webAlpha, h.now)
	release.release.Protocol = model.ProtocolTorrent
	release.release.Download = download
	result := h.run(grabdecision.SourceRss, h.now, release)
	if result.Grabbed == nil {
		t.Fatal("torrent release was not grabbed")
	}
	return h.app, result.Grabbed.ID, watch, completed
}

func TestBlackholeMagnetFileAndMaxAgeNotify(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		magnet := "magnet:?xt=urn:btih:" + managedHash + "&tr=https%3A%2F%2Ftracker.invalid%2Fannounce"
		app, id, watch, completed := blackholeHarness(t, db, magnet, func(s *gen.TorrentBlackholeSettings) {
			s.SaveMagnetFiles, s.MaxAgeSeconds = ptr(true), ptr(int64(1))
		})
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		if err := app.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopTestApp(t, app) })
		waitUntil(t, ctx, func() bool {
			row, err := app.store.Catalog.Download.Get(ctx, id)
			return err == nil && row.Phase == download.PhaseDownloading && row.Detail == "max_age"
		})
		if data, err := os.ReadFile(filepath.Join(watch, id+".magnet")); err != nil || string(data) != magnet {
			t.Fatalf("magnet file = %q, %v", data, err)
		}
		assertFile(t, filepath.Join(watch, id+".torrent"), false)
		// Later observations keep the condition without notifying again.
		time.Sleep(2 * observationDelay)
		notified := app.store.Catalog.Event.Query().Where(event.TopicEQ("notifications"), event.TypeEQ(contract.ManualInteraction)).CountX(ctx)
		if notified != 1 {
			t.Fatalf("max_age notifications = %d, want 1", notified)
		}
		// The download still completes.
		payload := filepath.Join(completed, id+".mp4")
		if err := os.WriteFile(payload, []byte("movie payload"), 0600); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, ctx, func() bool {
			row, err := app.store.Catalog.Download.Get(ctx, id)
			return err == nil && row.Phase == download.PhaseImported
		})
	})
}

func TestBlackholeRejectsMagnetsAndFailsAtMaxAge(t *testing.T) {
	magnet := "magnet:?xt=urn:btih:" + managedHash
	for name, tc := range map[string]struct {
		configure func(*gen.TorrentBlackholeSettings)
		detail    string
	}{
		"magnet files off": {func(*gen.TorrentBlackholeSettings) {}, "add_rejected"},
		"max age fail": {func(s *gen.TorrentBlackholeSettings) {
			s.SaveMagnetFiles, s.MaxAgeSeconds = ptr(true), ptr(int64(1))
			s.MaxAgeAction = ptr(gen.TorrentBlackholeSettingsMaxAgeActionFail)
		}, "max_age"},
	} {
		t.Run(name, func(t *testing.T) {
			app, id, watch, _ := blackholeHarness(t, store.DatabaseConfig{}, magnet, tc.configure)
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			if err := app.Start(ctx); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stopTestApp(t, app) })
			waitUntil(t, ctx, func() bool {
				row, err := app.store.Catalog.Download.Get(ctx, id)
				return err == nil && row.Phase == download.PhaseFailed && row.Detail == tc.detail
			})
			if tc.detail == "add_rejected" {
				assertFile(t, filepath.Join(watch, id+".magnet"), false)
			} else {
				// A failure removes nothing from the watch folder.
				assertFile(t, filepath.Join(watch, id+".magnet"), true)
			}
		})
	}
}
