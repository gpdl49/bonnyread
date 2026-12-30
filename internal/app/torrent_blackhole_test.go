//go:build darwin || linux

package app

import (
	"bytes"
	"context"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpolicy"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river/rivertest"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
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
	return gen.TorrentClientInput{Mode: gen.TorrentClientMode(torrenttransport.BlackholeMode),
		Blackhole: &gen.TorrentBlackholeSettings{WatchDir: watch, CompletedDir: completed, SettleSeconds: &settle}}
}

func TestBlackholeUnavailableRelease(t *testing.T) {
	var fetches atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("t") == "get" {
			fetches.Add(1)
			w.WriteHeader(http.StatusGone)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(provider.Close)
	config := indexerTestConfig(t)
	config.BlackholeOwner = model.BlackholeOwner{Node: uuid.New(), Namespace: uuid.New()}
	h := newAutograbHarnessFor(t, openTestApp(t, config))
	watch := canonicalDir(t, filepath.Join(t.TempDir(), "watch"))
	completed := canonicalDir(t, filepath.Join(h.app.downloadDir, "completed"))
	if _, err := h.app.ReplaceTorrentClient(t.Context(), blackholeInput(watch, completed, 1)); err != nil {
		t.Fatal(err)
	}
	source, _, err := h.app.CreateIndexer(t.Context(), gen.IndexerCreate{Name: "Synthetic Torznab", Driver: "torznab",
		BaseUrl: provider.URL, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey)})
	if err != nil {
		t.Fatal(err)
	}
	h.indexer = source.Id.String()
	release := h.candidate(webAlpha, h.now)
	release.Release.Protocol = model.ProtocolTorrent
	release.Release.Download = provider.URL + "/api?t=get&id=expired"
	first := h.run(grabdecision.SourceAutomatic, h.now, release).Grabbed
	if first == nil {
		t.Fatal("expected a torrent download")
	}
	ctx := t.Context()
	if err := startIdentityTestJob(t, h.app, first.ID, "submit").run(rivertest.WorkContext(ctx, h.app.store.Queue)); err != nil {
		t.Fatal(err)
	}
	catalog := h.app.store.Catalog
	row := catalog.Download.GetX(ctx, first.ID)
	if row.Phase != download.PhaseFailed || row.Detail != downloads.DetailReleaseUnavailable ||
		row.AddIntent || fetches.Load() != 1 {
		t.Fatalf("blackhole = %s/%s, intent=%t, fetches=%d", row.Phase, row.Detail, row.AddIntent, fetches.Load())
	}
	entry := catalog.Blocklist.Query().Where(blocklist.DownloadIDEQ(row.ID)).OnlyX(ctx)
	if entry.Reason != downloads.DetailReleaseUnavailable || entry.Protocol != blocklist.ProtocolTorrent {
		t.Fatalf("blackhole blocklist = %s/%s", entry.Protocol, entry.Reason)
	}
	assertFile(t, filepath.Join(watch, first.ID+".torrent"), false)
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
		config.BlackholeOwner = model.BlackholeOwner{Node: uuid.New(), Namespace: uuid.New()}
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
		release.Release.Protocol = model.ProtocolTorrent
		release.Release.Download = provider.URL + "/api?t=get&id=synthetic"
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
				i.Blackhole.MaxAgeSeconds = ptr(int64(downloads.MaxBlackholeMaxAge + 1))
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
			"without folders": {Mode: gen.TorrentClientMode(torrenttransport.BlackholeMode)},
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
		if *got.Blackhole.MaxAgeSeconds != downloads.DefaultBlackholeMaxAge || *got.Blackhole.MaxAgeAction != "notify" || *got.Blackhole.SaveMagnetFiles {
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
		row, err := app.store.Catalog.TorrentClient.Get(t.Context(), torrenttransport.MovieClientID)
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
		app.blackholeOwner = model.BlackholeOwner{Node: uuid.New(), Namespace: uuid.New()}
		if _, err := app.TestTorrentClient(t.Context()); err == nil {
			t.Fatal("foreign node passed the connection test")
		}
	})
}

func TestRegistryBlackholeOwnerOverride(t *testing.T) {
	// The variables still override the registry.
	config := indexerTestConfig(t)
	override := model.BlackholeOwner{Node: uuid.New(), Namespace: uuid.New()}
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
	release.Release.Protocol = model.ProtocolTorrent
	release.Release.Download = download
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
		time.Sleep(2 * workflow.ObservationDelay)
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
