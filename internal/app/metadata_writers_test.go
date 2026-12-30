package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	"github.com/gpdl49/bonnyread/internal/domain/importing"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

func enableMetadataWriters(t *testing.T, ctx context.Context, app *App) {
	t.Helper()
	saved, err := app.ReplaceMetadataWriterSettings(ctx, gen.MetadataWriterSettings{Writers: []gen.MetadataWriterSetting{
		{Id: "kodi", Enabled: true}, {Id: "plex", Enabled: true}}})
	if err != nil || len(saved.Writers) != 2 || !saved.Writers[0].Enabled || !saved.Writers[1].Enabled {
		t.Fatalf("saved settings = %+v, %v", saved, err)
	}
}

func metadataJobs(t *testing.T, app *App) []workflow.Args {
	t.Helper()
	jobs, err := app.store.Queue.JobList(t.Context(), river.NewJobListParams().Kinds(workflow.Args{}.Kind()).First(100).
		States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable, rivertype.JobStatePending,
			rivertype.JobStateRunning, rivertype.JobStateCompleted, rivertype.JobStateDiscarded, rivertype.JobStateCancelled))
	if err != nil {
		t.Fatal(err)
	}
	var out []workflow.Args
	for _, job := range jobs.Jobs {
		var args workflow.Args
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			t.Fatal(err)
		}
		if args.Action == importing.WriteMetadataAction || args.Action == importing.TVWriteMetadataAction {
			out = append(out, args)
		}
	}
	return out
}

func readSidecar(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestMetadataWriterSettings(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		ctx := t.Context()
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		got, err := app.GetMetadataWriterSettings(ctx)
		if err != nil || len(got.Writers) != 2 || got.Writers[0].Enabled || got.Writers[1].Enabled {
			t.Fatalf("default settings = %+v, %v", got, err)
		}
		for name, writers := range map[string][]gen.MetadataWriterSetting{
			"unknown": {{Id: "comicinfo", Enabled: true}},
			"twice":   {{Id: "kodi", Enabled: true}, {Id: "kodi"}},
		} {
			var p *httpapi.Problem
			_, err := app.ReplaceMetadataWriterSettings(ctx, gen.MetadataWriterSettings{Writers: writers})
			if !errors.As(err, &p) || p.Status != http.StatusUnprocessableEntity {
				t.Errorf("%s: %v", name, err)
			}
		}
		enableMetadataWriters(t, ctx, app)
		// A writer that is not listed is disabled.
		got, err = app.ReplaceMetadataWriterSettings(ctx, gen.MetadataWriterSettings{Writers: []gen.MetadataWriterSetting{{Id: "plex", Enabled: true}}})
		if err != nil || got.Writers[0].Enabled || !got.Writers[1].Enabled {
			t.Fatalf("settings = %+v, %v", got, err)
		}
		if n := app.store.Catalog.AuditEvent.Query().Where(auditevent.ActionEQ("metadata_writers.updated")).CountX(ctx); n != 2 {
			t.Errorf("%d audit events, want 2", n)
		}
	})
}

func TestMetadataWriterTVImport(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _, row := journaledTVFixture(t, database)
		ctx := f.Context()
		enableMetadataWriters(t, ctx, f.app)
		folder := filepath.Join(f.library, filepath.FromSlash(f.place.Path))
		f.must(os.MkdirAll(folder, 0o700))
		// Someone else's series NFO is never overwritten.
		f.must(os.WriteFile(filepath.Join(folder, "tvshow.nfo"), []byte("unmanaged"), 0o600))
		f.run(workflow.TVImportAction)
		if jobs := metadataJobs(t, f.app); len(jobs) != 1 || jobs[0].Action != importing.TVWriteMetadataAction || jobs[0].Target != row.ID {
			t.Fatalf("metadata jobs = %+v", jobs)
		}
		f.run(importing.TVWriteMetadataAction)

		video := f.destination(row)
		episode := strings.TrimSuffix(video, filepath.Ext(video)) + ".nfo"
		body := readSidecar(t, episode)
		for _, want := range []string{"<episodedetails>", "<title>Low: Tide?</title>", "<season>1</season>", "<episode>2</episode>",
			"<aired>2021-01-10</aired>", `<uniqueid type="tvdb" default="true">302</uniqueid>`} {
			if !strings.Contains(body, want) {
				t.Errorf("episode NFO lacks %s:\n%s", want, body)
			}
		}
		plexmatch := filepath.Join(folder, ".plexmatch")
		if got, want := readSidecar(t, plexmatch), "title: Harbor Signal\ntvdbid: 101\n"; got != want {
			t.Errorf(".plexmatch = %q, want %q", got, want)
		}
		if got := readSidecar(t, filepath.Join(folder, "tvshow.nfo")); got != "unmanaged" {
			t.Errorf("the unmanaged tvshow.nfo became %q", got)
		}
		rows := func() []*ent.CatalogFileExtra {
			return f.app.store.Catalog.CatalogFileExtra.Query().Order(ent.Asc(catalogfileextra.FieldPath)).AllX(ctx)
		}
		recorded := rows()
		if len(recorded) != 2 {
			t.Fatalf("extras = %v", recorded)
		}
		for _, extra := range recorded {
			if !extra.Managed || extra.Kind != catalogfileextra.KindNfo || extra.ContentHash == nil {
				t.Errorf("extra = %v", extra)
			}
		}
		// Each written sidecar is announced (IMP-095 extra.written).
		written := notificationsOf(t, f.app.store.Catalog, contract.ExtraWritten)
		if len(written) != 2 {
			t.Errorf("extra.written = %v", written)
		}

		// Writing again skips unchanged files and adds no rows.
		old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		f.must(os.Chtimes(episode, old, old))
		f.run(importing.TVWriteMetadataAction)
		if info, err := os.Stat(episode); err != nil || !info.ModTime().Equal(old) {
			t.Errorf("an unchanged NFO was rewritten: %v", err)
		}
		// An edited file is left alone; a deleted one is written again.
		f.must(os.WriteFile(plexmatch, []byte("edited"), 0o600))
		f.must(os.Remove(episode))
		f.run(importing.TVWriteMetadataAction)
		if got := readSidecar(t, plexmatch); got != "edited" || readSidecar(t, episode) != body {
			t.Errorf(".plexmatch = %q", got)
		}
		if len(rows()) != 2 {
			t.Errorf("extras = %v", rows())
		}
	})
}

func TestMetadataWriterMovieImport(t *testing.T) {
	for name, enabled := range map[string]bool{"disabled": false, "enabled": true} {
		t.Run(name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) { testMovieMetadata(t, database, enabled) })
		})
	}
}

func testMovieMetadata(t *testing.T, database store.DatabaseConfig, enabled bool) {
	const marker = "018f29b0-7a50-7afe-aada-7a1bee152099"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config := Config{
		Database: database,
		StateDir: filepath.Join(root, "state"), DownloadDir: filepath.Join(root, "download"), LibraryDir: filepath.Join(root, "library"),
		IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture-indexer",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader",
		OwnerName: "fixture-owner", OwnerPasswordFile: filepath.Join(root, "owner"),
	}
	storage := filepath.Join(config.DownloadDir, nzbfast.Category, marker)
	for _, dir := range []string{storage, config.LibraryDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		config.OwnerPasswordFile:            "fixture testing password",
		filepath.Join(storage, "movie.mkv"): "synthetic incoming movie",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	app := openTestApp(t, config)
	app.downloader = &fakeDownloader{root: config.DownloadDir, marker: marker}
	if enabled {
		enableMetadataWriters(t, ctx, app)
	}
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		movie, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: "Harbor Light", Year: 2024, Slot: Slot,
			ExternalIDs: []string{"tmdb:11", "imdb:tt0000011"}})
		if err != nil {
			return err
		}
		err = tx.Catalog.Download.Create().SetID(marker).SetPhase(download.PhaseDownloading).
			SetReleaseTitle("Harbor.Light.2024").SetReleaseID("fixture:light").
			SetNzbURL("http://127.0.0.1:1/example").SetAddIntent(true).SetClientID("NZB-fixture").Exec(ctx)
		if err != nil {
			return err
		}
		if err := targetMovie(ctx, tx, marker, movie); err != nil {
			return err
		}
		_, err = app.enqueue(ctx, tx, workflow.Args{Action: "observe", ItemID: movie.ID, Target: marker, Owner: config.OwnerName}, 0)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := app.Stop(shutdown); err != nil {
			t.Error(err)
		}
	}()
	folder := filepath.Join(config.LibraryDir, "Harbor Light (2024)")
	nfo, plexmatch := filepath.Join(folder, "Harbor Light (2024).nfo"), filepath.Join(folder, ".plexmatch")
	waitUntil(t, ctx, func() bool {
		row, err := app.store.Catalog.Download.Get(ctx, marker)
		if err != nil || row.Phase != download.PhaseImported {
			return false
		}
		if !enabled {
			return true
		}
		count, err := app.store.Catalog.CatalogFileExtra.Query().Count(ctx)
		return err == nil && count == 2
	})
	if !enabled {
		if jobs := metadataJobs(t, app); len(jobs) != 0 {
			t.Fatalf("metadata jobs while disabled = %+v", jobs)
		}
		if _, err := os.Stat(nfo); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("NFO while disabled: %v", err)
		}
		return
	}
	body := readSidecar(t, nfo)
	for _, want := range []string{"<movie>", "<title>Harbor Light</title>", "<year>2024</year>",
		`<uniqueid type="tmdb" default="true">11</uniqueid>`, `<uniqueid type="imdb">tt0000011</uniqueid>`} {
		if !strings.Contains(body, want) {
			t.Errorf("movie NFO lacks %s:\n%s", want, body)
		}
	}
	// The catalog knows only the year, so no release date is made up.
	if strings.Contains(body, "premiered") {
		t.Errorf("movie NFO has a date:\n%s", body)
	}
	if got, want := readSidecar(t, plexmatch), "title: Harbor Light\nyear: 2024\ntmdbid: 11\nimdbid: tt0000011\n"; got != want {
		t.Errorf(".plexmatch = %q, want %q", got, want)
	}

	// A scan keeps the writers' rows, including the hidden .plexmatch, and
	// does not add duplicates.
	movieRoot, err := libraryroots.DefaultMovieRoot(ctx, app.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.scanService().Run(ctx, scanning.Args{RootID: movieRoot.ID, Mode: string(libraryscan.ModeFull), Trigger: scanning.TriggerManual}); err != nil {
		t.Fatal(err)
	}
	extras := app.store.Catalog.CatalogFileExtra.Query().AllX(ctx)
	if len(extras) != 2 {
		t.Fatalf("extras after a scan = %v", extras)
	}
	for _, extra := range extras {
		if !extra.Managed || extra.ContentHash == nil {
			t.Errorf("extra = %v", extra)
		}
	}
}

// A season pack records episodes without a Download, so its job names the grab.
func TestMetadataWriterTVPackImport(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, ctx := readyPackFixture(t, database, 4)
		f.finish(packShared)
		f.finish(packLast)
		enableMetadataWriters(t, f.Context(), f.app)
		work, journal := f.planPackImport(queueImportPack(t, f.app, ctx, f.pack.ID))
		// The second placement holds two episodes in one file.
		shared := journal[0]
		f.must(work.Apply(f.workCtx, shared.ID, false))
		jobs := metadataJobs(t, f.app)
		if len(jobs) != 1 || jobs[0].Action != importing.TVWriteMetadataAction || jobs[0].Target != f.pack.ID {
			t.Fatalf("metadata jobs = %+v", jobs)
		}
		ids, err := (attempt{app: f.app, job: &river.Job[workflow.Args]{Args: jobs[0]}}).tvAttempt().ImportedFiles(ctx)
		f.must(err)
		writers, err := importing.EnabledMetadataWriters(ctx, f.app.store.Catalog)
		f.must(err)
		if len(ids) != 1 {
			t.Fatalf("files = %v", ids)
		}
		f.must(f.app.writeFileMetadata(ctx, ids[0], writers))
		video := filepath.Join(f.library, filepath.FromSlash(shared.LibraryPath))
		if body := readSidecar(t, strings.TrimSuffix(video, filepath.Ext(video))+".nfo"); strings.Count(body, "<episodedetails>") != len(shared.ItemSlotIds) {
			t.Errorf("episode NFO:\n%s", body)
		}
	})
}
