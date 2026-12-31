//go:build darwin || linux

package app

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/extract"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// stagingHarness grabs one movie torrent through a blackhole client and
// starts the app; complete then writes the settled entry.
type stagingHarness struct {
	app       *App
	id        string
	completed string
	ctx       context.Context
}

func newStagingHarness(t *testing.T, db store.DatabaseConfig, before func(*App)) *stagingHarness {
	t.Helper()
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
	t.Cleanup(provider.Close)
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
		BaseUrl: provider.URL, ApiKey: nullable.NewNullableWithValue("synthetic-staging-key")})
	if err != nil {
		t.Fatal(err)
	}
	h.indexer = source.Id.String()
	if before != nil {
		before(h.app)
	}
	release := h.candidate(webAlpha, h.now)
	release.Release.Protocol = model.ProtocolTorrent
	release.Release.Download = provider.URL + "/api?t=get&id=synthetic"
	result := h.run(grabdecision.SourceRss, h.now, release)
	if result.Grabbed == nil {
		t.Fatal("torrent release was not grabbed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)
	if err := h.app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopTestApp(t, h.app) })
	s := &stagingHarness{app: h.app, id: result.Grabbed.ID, completed: completed, ctx: ctx}
	s.wait(t, download.PhaseDownloading, "blackhole_waiting")
	return s
}

func (s *stagingHarness) wait(t *testing.T, phase download.Phase, detail string) *ent.Download {
	t.Helper()
	var row *ent.Download
	waitUntil(t, s.ctx, func() bool {
		var err error
		row, err = s.app.store.Catalog.Download.Get(s.ctx, s.id)
		return err == nil && row.Phase == phase && (detail == "" || row.Detail == detail)
	})
	return row
}

// complete writes the settled entry <completed>/<id>/ with files.
func (s *stagingHarness) complete(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir := filepath.Join(s.completed, s.id+".partial-write")
	for name, data := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(s.completed, s.id)
	if err := os.Rename(dir, entry); err != nil {
		t.Fatal(err)
	}
	return entry
}

func zipOf(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for name, data := range files {
		entry, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func eventCount(t *testing.T, app *App, kind string) int {
	t.Helper()
	n, err := app.store.Catalog.Event.Query().Where(event.TypeEQ(kind)).Count(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTorrentArchiveIsExtractedIntoStagingAndImported(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		s := newStagingHarness(t, db, nil)
		// Random bytes would be fine too; a short payload keeps the ratio low.
		archive := zipOf(t, map[string][]byte{"Movie/movie.mp4": []byte("extracted movie payload")})
		entry := s.complete(t, map[string][]byte{"movie.zip": archive})
		row := s.wait(t, download.PhaseImported, "")
		if row.StagingPath != s.app.staging().Dir(s.id) || row.OutputPath != entry {
			t.Fatalf("staging = %q, output = %q", row.StagingPath, row.OutputPath)
		}
		if row.SourcePath != filepath.Join(extract.StagingDirName, s.id, "Movie", "movie.mp4") {
			t.Fatalf("import source = %q", row.SourcePath)
		}
		// The client's payload is never modified (DLD-069).
		if data, err := os.ReadFile(filepath.Join(entry, "movie.zip")); err != nil || string(data) != string(archive) {
			t.Fatalf("client archive changed: %v", err)
		}
		// The first hour protects recent staging even after import finishes.
		if err := s.app.downloadStaging().Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		assertFile(t, filepath.Join(s.app.downloadDir, filepath.FromSlash(row.SourcePath)), true)
		root, err := libraryroots.DefaultMovieRoot(t.Context(), s.app.store.Catalog)
		if err != nil {
			t.Fatal(err)
		}
		libraryPath := filepath.Join(root.Path, filepath.FromSlash(row.LibraryPath))
		if err := s.app.downloadStaging().SweepAt(t.Context(), time.Now().Add(2*time.Hour)); err != nil {
			t.Fatal(err)
		}
		assertFile(t, row.StagingPath, false)
		if data, err := os.ReadFile(libraryPath); err != nil || string(data) != "extracted movie payload" {
			t.Fatalf("library file changed during staging sweep: %q, %v", data, err)
		}
	})
}

func TestCorruptArchiveFailsTheDownload(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		s := newStagingHarness(t, db, nil)
		archive := zipOf(t, map[string][]byte{"movie.mp4": make([]byte, 64<<10)})
		s.complete(t, map[string][]byte{"movie.zip": archive[:len(archive)/3]})
		waitUntil(t, s.ctx, func() bool {
			row, err := s.app.store.Catalog.Download.Get(s.ctx, s.id)
			return err == nil && (row.Phase == download.PhaseFailed || row.Phase == download.PhaseImportBlocked)
		})
		row, _ := s.app.store.Catalog.Download.Get(s.ctx, s.id)
		if row.Detail != string(extract.ReasonCorrupt) && row.Detail != string(extract.ReasonUnsupported) {
			t.Fatalf("detail = %q", row.Detail)
		}
		if eventCount(t, s.app, contract.ExtractionFailed) != 1 {
			t.Fatal("download.extraction_failed was not published once")
		}
	})
}

func processingRule(timeout int64, onTimeout gen.ProcessingRuleOnTimeout) gen.ProcessingRules {
	kinds := []gen.ProcessingRuleScopeMediaKinds{gen.ProcessingKindMovie}
	return gen.ProcessingRules{Items: []gen.ProcessingRule{{Id: "transcode", Name: "Transcode", Enabled: true,
		TimeoutSeconds: timeout, OnTimeout: onTimeout, OnFailed: gen.ProcessingRuleOnFailed("import_blocked"),
		Scope: &gen.ProcessingRuleScope{MediaKinds: &kinds}}}}
}

func TestProcessingHoldWaitsForTheCallbackThenImports(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		s := newStagingHarness(t, db, func(app *App) {
			if _, err := app.ReplaceProcessingRules(t.Context(), processingRule(3600, "import_blocked")); err != nil {
				t.Fatal(err)
			}
		})
		owner := ownerContext(t)
		// Not held yet: a callback is a conflict (DLD-079).
		if _, err := s.app.ResolveDownloadProcessing(owner, s.id, gen.ProcessingCallback{Result: ptr(gen.ProcessingCallbackResult("ready"))}); !isStatus(err, http.StatusConflict) {
			t.Fatalf("callback before the hold: %v", err)
		}
		entry := s.complete(t, map[string][]byte{"movie.mp4": []byte("original payload"), "movie.nfo": []byte("nfo")})
		row := s.wait(t, download.PhaseProcessing, "processing_requested")
		workdir := s.app.staging().Dir(s.id)
		if row.StagingPath != workdir || row.ProcessingDeadline == nil || len(row.ProcessingFiles) != 1 || row.ProcessingFiles[0].Path != "movie.mp4" {
			t.Fatalf("hold = %+v", row)
		}
		if eventCount(t, s.app, contract.ProcessingRequested) != 1 {
			t.Fatal("download.processing_requested was not published")
		}
		// The tool rewrites its copy; the client's copy stays.
		if err := os.WriteFile(filepath.Join(workdir, "movie.mp4"), []byte("processed payload"), 0o600); err != nil {
			t.Fatal(err)
		}
		hold, err := s.app.ResolveDownloadProcessing(owner, s.id, gen.ProcessingCallback{Files: &[]gen.ProcessingCallbackFile{{Path: "movie.mp4", Result: "ready"}}})
		if err != nil || hold.Files[0].Result != "ready" {
			t.Fatalf("callback = %+v, %v", hold, err)
		}
		row = s.wait(t, download.PhaseImported, "")
		if row.SourcePath != filepath.Join(extract.StagingDirName, s.id, "movie.mp4") || row.SizeBytes != int64(len("processed payload")) {
			t.Fatalf("imported %q (%d bytes)", row.SourcePath, row.SizeBytes)
		}
		if data, _ := os.ReadFile(filepath.Join(entry, "movie.mp4")); string(data) != "original payload" {
			t.Fatalf("client payload changed: %q", data)
		}
	})
}

func TestProcessingHoldTimesOutIntoImportBlocked(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		s := newStagingHarness(t, db, func(app *App) {
			if _, err := app.ReplaceProcessingRules(t.Context(), processingRule(60, "import_blocked")); err != nil {
				t.Fatal(err)
			}
			// A one-second timeout, below the API minimum, keeps the test short.
			if err := app.store.Catalog.ProcessingRule.UpdateOneID("transcode").SetTimeoutSeconds(1).Exec(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
		s.complete(t, map[string][]byte{"movie.mp4": []byte("payload")})
		s.wait(t, download.PhaseProcessing, "")
		s.wait(t, download.PhaseImportBlocked, "processing_timeout")
		if eventCount(t, s.app, contract.ProcessingTimedOut) != 1 {
			t.Fatal("download.processing_timed_out was not published")
		}
		wantDownloadNotice(t, s.app.store.Catalog, s.id, contract.ManualInteraction, "Processing timeout.", "fail ignore")
		blocked, err := s.app.store.Catalog.Blocklist.Query().Count(t.Context())
		if err != nil || blocked != 0 {
			t.Fatalf("a processing timeout blocklisted the release: %d, %v", blocked, err)
		}
	})
}

func TestProcessingHoldManualFail(t *testing.T) {
	s := newStagingHarness(t, store.DatabaseConfig{}, func(app *App) {
		if _, err := app.ReplaceProcessingRules(t.Context(), processingRule(3600, "import_blocked")); err != nil {
			t.Fatal(err)
		}
	})
	s.complete(t, map[string][]byte{"movie.mp4": []byte("payload")})
	s.wait(t, download.PhaseProcessing, "")
	manual := gen.ProcessingManualFail
	if _, err := s.app.ResolveDownloadProcessing(ownerContext(t), s.id, gen.ProcessingCallback{Manual: &manual}); err != nil {
		t.Fatal(err)
	}
	s.wait(t, download.PhaseFailed, downloads.DetailManualFail)
	if n, _ := s.app.store.Catalog.Blocklist.Query().Count(t.Context()); n != 0 {
		t.Fatal("a user fail of a hold blocklisted the release")
	}
	if _, err := s.app.ResolveDownloadProcessing(ownerContext(t), s.id, gen.ProcessingCallback{Manual: &manual}); !isStatus(err, http.StatusConflict) {
		t.Fatalf("callback after the hold: %v", err)
	}
}

func TestProcessingRulesValidation(t *testing.T) {
	app := openTestApp(t, indexerTestConfig(t))
	if got, err := app.GetProcessingRules(t.Context()); err != nil || len(got.Items) != 0 {
		t.Fatalf("no rule exists by default: %+v, %v", got, err)
	}
	bad := processingRule(10, "import_blocked")
	if _, err := app.ReplaceProcessingRules(t.Context(), bad); !isStatus(err, http.StatusUnprocessableEntity) {
		t.Fatalf("timeout below 60 s: %v", err)
	}
	saved, err := app.ReplaceProcessingRules(t.Context(), processingRule(21600, "import_unprocessed"))
	if err != nil || len(saved.Items) != 1 || saved.Items[0].OnTimeout != "import_unprocessed" || saved.Items[0].Scope == nil {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
}

func isStatus(err error, status int) bool {
	var p *httpapi.Problem
	return errors.As(err, &p) && p.Status == status
}
