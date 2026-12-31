package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatarefresh"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const autoRenameJob = "library.rename_metadata"

func applyMovieRenameRefresh(t testing.TB, db *store.Store, id int64, name, overview string, at time.Time) error {
	t.Helper()
	ctx := t.Context()
	root := db.Catalog.MetadataRefresh.Query().Where(metadatarefresh.ItemIDEQ(id)).OnlyX(ctx)
	movie := &tmdb.Movie{Title: name, Overview: overview, ReleaseDate: "2024-01-01"}
	doc, err := json.Marshal(movie)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = moviecatalog.ApplyMovieMetadata(ctx, db, root, movie, metadatarepo.MetadataDocInput{
		Source: "tmdb", Kind: "movie", SourceID: root.RootID, Doc: doc, Hash: doc, FetchedAt: at,
	}, nil, metadatarepo.RefreshOutcome{At: at, NextDueAt: at.Add(time.Hour), Success: true}, nil)
	return err
}

func renameJobs(t testing.TB, db *store.Store) []*rivertype.JobRow {
	t.Helper()
	jobs, err := db.Queue.JobList(t.Context(), river.NewJobListParams().Kinds(autoRenameJob))
	if err != nil {
		t.Fatal(err)
	}
	return jobs.Jobs
}

func awaitRenameFixture(t *testing.T, until func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if until() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out waiting for automatic rename fixture")
}

func startRenameQueue(t *testing.T, db *store.Store) {
	t.Helper()
	if err := db.Queue.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := db.Queue.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
}

func runRenameJob(t *testing.T, db *store.Store, id int64, expected rivertype.JobState) {
	t.Helper()
	if _, err := db.Queue.JobRetry(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	awaitRenameFixture(t, func() bool {
		job, err := db.Queue.JobGet(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if len(job.Errors) != 0 {
			t.Fatalf("automatic rename job errors: %+v", job.Errors)
		}
		return job.State == expected
	})
}

func TestAutomaticMetadataRename(t *testing.T) {
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				testAutomaticMetadataRename(t, database, kind)
			})
		})
	}
	t.Run("wake seeding snooze", func(t *testing.T) {
		checkPlatformEngines(t, testAutomaticRenameWakesSeedingSnooze)
	})
}

func testAutomaticRenameWakesSeedingSnooze(t *testing.T, database store.DatabaseConfig) {
	t.Helper()
	ctx := t.Context()
	f := newTVImportFixture(t, database, model.TVCatalogEpisode{TVDBID: 303, Number: 3})
	db := f.app.store
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Keep the title folder stable so the seeding and non-seeding videos
	// can move independently.
	const folder = "shows/Harbor Signal"
	db.Catalog.TitleSlot.UpdateOneID(f.place.ID).SetPath(folder).ExecX(ctx)
	const (
		seedingPath = folder + "/Season 1/" + tvImportName
		otherPath   = folder + "/Season 1/Harbor Signal - S01E03 - TBA.mkv"
		renamed     = folder + "/Season 1/Harbor Signal - S01E03 - The Return.mkv"
	)
	writeLibraryFiles(t, f.library, seedingPath, otherPath)
	otherEpisode, err := db.TVEpisodeByTVDBID(ctx, 303)
	must(err)

	db.Catalog.Download.Create().SetID("wake-seeding").SetReleaseTitle("Fixture").SetReleaseID("fixture").
		SetNzbURL("https://fixture.invalid/download").SetPhase(download.PhaseImported).SetRetention(download.RetentionSeeding).
		SetSeedObligation(&model.SeedObligation{Mode: model.SeedTimeOnly, MinSeconds: 48 * 3600}).
		SetTorrentObservation(&model.TorrentObservation{SeedingSeconds: 3600}).ExecX(ctx)
	must(db.Transact(ctx, func(tx *store.Tx) error {
		file, err := tvcatalog.RecordTVFileInPlace(ctx, tx, tvcatalog.TVFileInput{RootID: tv.MonitoringRootID,
			Path: seedingPath, SizeBytes: int64(len(seedingPath)), Source: catalogfile.SourceRescan, Transfer: catalogfile.TransferInPlace,
			TitleSlotID: f.place.ID, EpisodeIDs: []int64{f.slot.ItemID}})
		if err != nil {
			return err
		}
		if err := tx.Catalog.CatalogFile.UpdateOneID(file.ID).SetDownloadID("wake-seeding").Exec(ctx); err != nil {
			return err
		}
		_, err = tvcatalog.RecordTVFileInPlace(ctx, tx, tvcatalog.TVFileInput{RootID: tv.MonitoringRootID,
			Path: otherPath, SizeBytes: int64(len(otherPath)), Source: catalogfile.SourceRescan,
			TitleSlotID: f.place.ID, EpisodeIDs: []int64{otherEpisode.ID}})
		return err
	}))

	refresh := func(seedingTitle, otherTitle string) {
		t.Helper()
		aired := "2021-01-10"
		_, err := tvcatalog.RefreshTVSeries(ctx, db, model.TVCatalogSeries{TVDBID: 101, Title: "Harbor Signal", FetchStartedAt: time.Now(),
			Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
			Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: []model.TVCatalogEpisode{
				{TVDBID: 302, Number: 2, Title: seedingTitle, AirDate: &aired},
				{TVDBID: 303, Number: 3, Title: otherTitle},
			}}}})
		must(err)
	}
	refresh("Ready for rename", "")
	queued := renameJobs(t, db)
	if len(queued) != 1 {
		t.Fatalf("initial rename jobs = %d, want 1", len(queued))
	}
	id := queued[0].ID
	// Another change during the debounce preserves the existing deadline.
	refresh("Still ready for rename", "")
	pending := renameJobs(t, db)
	if len(pending) != 1 || pending[0].ID != id || !pending[0].ScheduledAt.Equal(queued[0].ScheduledAt) {
		t.Fatal("a refresh during the debounce changed the job or its deadline")
	}

	startRenameQueue(t, db)
	runRenameJob(t, db, id, rivertype.JobStateScheduled)
	firstSnooze, err := db.Queue.JobGet(ctx, id)
	must(err)
	if time.Until(firstSnooze.ScheduledAt) < 46*time.Hour {
		t.Fatalf("seeding job was not deferred: %s", firstSnooze.ScheduledAt)
	}
	_, err = db.State.DB.ExecContext(ctx, store.Bind(db.IsPostgres(),
		"UPDATE river_job SET attempt = max_attempts WHERE id = ?"), id)
	must(err)

	// The refresh must wake this row without a manual retry. An exhausted
	// fixture exercises River's extension by one permitted attempt.
	refresh("Still ready for rename", "The Return")
	awaitRenameFixture(t, func() bool {
		job, err := db.Queue.JobGet(ctx, id)
		must(err)
		if len(job.Errors) != 0 {
			t.Fatalf("automatic rename job errors: %+v", job.Errors)
		}
		return exists(f.library, renamed) && job.State == rivertype.JobStateScheduled && job.ScheduledAt.After(firstSnooze.ScheduledAt)
	})
	jobs := renameJobs(t, db)
	if len(jobs) != 1 || jobs[0].ID != id || jobs[0].Attempt != firstSnooze.MaxAttempts ||
		jobs[0].MaxAttempts != firstSnooze.MaxAttempts+1 || time.Until(jobs[0].ScheduledAt) < 46*time.Hour {
		t.Fatalf("want the same job snoozed after a run at its attempt limit, got %+v", jobs)
	}
	if !exists(f.library, seedingPath) || exists(f.library, otherPath) {
		t.Fatal("refresh moved the seeding file or left the other file at its old path")
	}
}

func testAutomaticMetadataRename(t *testing.T, database store.DatabaseConfig, kind string) {
	t.Helper()
	ctx := t.Context()
	f := newTVImportFixture(t, database)
	db := f.app.store
	at := time.Now().UTC()
	must := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	movieRoot, err := libraryroots.DefaultMovieRoot(ctx, db.Catalog)
	must(err)
	id := f.place.TitleID
	var file *ent.CatalogFile
	var library, from, to string
	var refresh func()
	if kind == "movie" {
		movie := newTestMovie(t, db, moviecatalog.MovieInput{Title: "Harbor Light", ExternalIDs: []string{"tmdb:701"}})
		id = db.Catalog.TitleSlot.GetX(ctx, movie.TitleSlotID).TitleID
		library, from, to = movieRoot.Path, "Harbor Light (2024)/Harbor Light (2024).mkv", "HARBOR LIGHT (2024)/HARBOR LIGHT (2024).mkv"
		file = addTestMovieFile(t, db, movie.ID, movieRoot.ID, from, int64(len(from)), catalogfile.SourceImport)
		must(applyMovieRenameRefresh(t, db, movie.ID, "Harbor Light", "initial", at))
		must(applyMovieRenameRefresh(t, db, movie.ID, "Harbor Light", "changed overview", at.Add(time.Second)))
		refresh = func() {
			for i, name := range []string{"Harbor Lights", "Harbor Light", "HARBOR LIGHT"} {
				must(applyMovieRenameRefresh(t, db, movie.ID, name, "changed overview", at.Add(time.Duration(i+2)*time.Second)))
			}
		}
	} else {
		library = f.library
		from = "shows/tvdb-101/Season 1/" + tvImportName
		to = "shows/Harbor Beacon/Season 1/Harbor Beacon - S01E03 - The Tide.mkv"
		must(db.Transact(ctx, func(tx *store.Tx) (err error) {
			file, err = tvcatalog.RecordTVFileInPlace(ctx, tx, tvcatalog.TVFileInput{RootID: tv.MonitoringRootID,
				Path: from, SizeBytes: int64(len(from)), Source: catalogfile.SourceRescan,
				TitleSlotID: f.place.ID, EpisodeIDs: []int64{f.slot.ItemID}})
			return err
		}))
		refresh = func() {
			aired := "2021-01-11"
			_, err := tvcatalog.RefreshTVSeries(ctx, db, model.TVCatalogSeries{TVDBID: 101, Title: "Harbor Beacon", FetchStartedAt: time.Now(),
				Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
				Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: []model.TVCatalogEpisode{
					{TVDBID: 302, Number: 3, Title: "The Tide", AirDate: &aired},
				}}}})
			must(err)
		}
	}
	sub := from[:len(from)-len(".mkv")] + ".en.srt"
	poster := filepath.ToSlash(filepath.Join(filepath.Dir(from), "poster.jpg"))
	unaffected := "Unchanged (2024)/Unchanged (2024).mkv"
	other := newTestMovie(t, db, moviecatalog.MovieInput{Title: "Unchanged", ExternalIDs: []string{"tmdb:702"}})
	addTestMovieFile(t, db, other.ID, movieRoot.ID, unaffected, int64(len(unaffected)), catalogfile.SourceImport)
	writeLibraryFiles(t, movieRoot.Path, unaffected)
	writeLibraryFiles(t, library, from, sub, poster)
	addTestExtra(t, db.Catalog, file.ID, sub, catalogfileextra.KindSubtitle)
	addTestExtra(t, db.Catalog, file.ID, poster, catalogfileextra.KindImage)
	unaffectedPath := filepath.Join(movieRoot.Path, unaffected)
	before, err := os.Stat(unaffectedPath)
	must(err)
	stream, err := os.Open(filepath.Join(library, from))
	must(err)
	defer stream.Close()
	first := make([]byte, 5)
	_, err = io.ReadFull(stream, first)
	must(err)
	must(applyMovieRenameRefresh(t, db, other.ID, "Unchanged", "same", at))
	must(applyMovieRenameRefresh(t, db, other.ID, "Unchanged", "same", at.Add(time.Second)))
	if jobs := renameJobs(t, db); len(jobs) != 0 {
		t.Fatalf("unchanged metadata queued %d renames", len(jobs))
	}

	seen := make(chan map[string]string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Updates []struct{ Path, UpdateType string }
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		paths := make(map[string]string)
		for _, update := range body.Updates {
			paths[update.Path] = update.UpdateType
		}
		seen <- paths
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	db.Catalog.NotificationTarget.Create().SetID("rename-fixture").SetName("Media refresh fixture").SetImpl(notificationtarget.ImplJellyfin).
		SetUrls([]string{server.URL}).SetScriptArgs([]string{}).SetAccessToken("fixture").ExecX(ctx)
	db.Catalog.NotificationSubscription.Create().SetTargetID("rename-fixture").SetEventPattern(contract.FileRenamed).SetFilter(contract.Filter{}).ExecX(ctx)

	refresh()
	jobs := renameJobs(t, db)
	if len(jobs) != 1 {
		t.Fatalf("got %d jobs for one title", len(jobs))
	}
	holder, ok, err := jobkey.TryAcquire(ctx, db.State.DB, jobkey.Title(id), 1, "fixture-import")
	must(err)
	if !ok {
		t.Fatal("fixture could not hold title key")
	}
	defer jobkey.Release(ctx, db.State.DB, holder)
	startRenameQueue(t, db)
	_, err = db.Queue.JobRetry(ctx, jobs[0].ID)
	must(err)
	awaitRenameFixture(t, func() bool {
		job, err := db.Queue.JobGet(ctx, jobs[0].ID)
		must(err)
		var metadata struct {
			Snoozes int `json:"snoozes"`
		}
		must(json.Unmarshal(job.Metadata, &metadata))
		return metadata.Snoozes > 0
	})
	if got := db.Catalog.CatalogFile.GetX(ctx, file.ID).Path; got != from {
		t.Fatalf("rename planned while import held key: %s", got)
	}
	jobkey.Release(ctx, db.State.DB, holder)
	runRenameJob(t, db, jobs[0].ID, rivertype.JobStateCompleted)

	after, err := os.Stat(unaffectedPath)
	must(err)
	if !os.SameFile(before, after) || before.ModTime() != after.ModTime() {
		t.Fatal("unaffected file changed")
	}
	last, err := io.ReadAll(stream)
	must(err)
	if got := string(first) + string(last); got != from {
		t.Fatalf("open file stream read %q, want %q", got, from)
	}
	if got := db.Catalog.CatalogFile.GetX(ctx, file.ID).Path; got != to {
		t.Fatalf("video catalog path %q, want %q", got, to)
	}
	if !exists(library, to) || !exists(library, to[:len(to)-len(".mkv")]+".en.srt") ||
		!exists(library, filepath.Join(filepath.Dir(to), "poster.jpg")) {
		t.Fatal("video or extra missing from new directory")
	}
	if kind == "movie" {
		oldExact, err := os.ReadDir(library)
		must(err)
		if slices.ContainsFunc(oldExact, func(entry os.DirEntry) bool { return entry.Name() == filepath.Dir(from) }) {
			t.Fatal("old case-only directory spelling still exists")
		}
	} else if db.Catalog.TitleSlot.GetX(ctx, f.place.ID).Path != "shows/Harbor Beacon" || exists(library, "shows/tvdb-101") {
		t.Fatal("series slot or files still point at old title folder")
	}
	if events := notificationsOf(t, db.Catalog, contract.FileRenamed); len(events) != 1 || events[0]["to"] != to {
		t.Fatalf("rename events: %+v", events)
	}
	if count := db.Catalog.AuditEvent.Query().Where(auditevent.ActionEQ("library.rename"),
		auditevent.ActorSystemEQ("metadata"), auditevent.OutcomeEQ(auditevent.OutcomeOk)).CountX(ctx); count != 1 {
		t.Fatalf("system rename history count = %d", count)
	}
	awaitRenameFixture(t, func() bool {
		rows, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds("notify.deliver"))
		must(err)
		for _, job := range rows.Jobs {
			if job.State == rivertype.JobStateScheduled {
				_, err = db.Queue.JobRetry(ctx, job.ID)
				must(err)
				return true
			}
			if job.State == rivertype.JobStateCompleted {
				return true
			}
		}
		return false
	})
	select {
	case paths := <-seen:
		if paths[filepath.ToSlash(filepath.Join(library, from))] != "Deleted" ||
			paths[filepath.ToSlash(filepath.Join(library, to))] != "Modified" || len(paths) != 2 {
			t.Fatalf("server updates = %v", paths)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no media server refresh")
	}
	awaitRenameFixture(t, func() bool {
		return db.Catalog.NotificationDelivery.Query().Where(notificationdelivery.TargetIDEQ("rename-fixture"),
			notificationdelivery.StatusEQ(notificationdelivery.StatusSent)).CountX(ctx) == 1
	})
}

func TestAutomaticRenameWaitsForSeedingAndHonorsRenameOff(t *testing.T) {
	for _, mode := range []string{"same inode", "in place"} {
		t.Run(mode, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				ctx := t.Context()
				f := newTVImportFixture(t, database)
				db := f.app.store
				root, err := libraryroots.DefaultMovieRoot(ctx, db.Catalog)
				if err != nil {
					t.Fatal(err)
				}
				movie := newTestMovie(t, db, moviecatalog.MovieInput{Title: "Vessel", ExternalIDs: []string{"tmdb:703"}})
				const from = "Vessel (2024)/Vessel (2024).mkv"
				writeLibraryFiles(t, root.Path, from)
				dl := db.Catalog.Download.Create().SetID("seeding-fixture").SetReleaseTitle("Fixture").SetReleaseID("fixture").
					SetNzbURL("https://fixture.invalid/download").SetPhase(download.PhaseImported).SetRetention(download.RetentionSeeding)
				wait := time.Hour
				transfer := catalogfile.TransferCopy
				if mode == "same inode" {
					if err := os.Link(filepath.Join(root.Path, from), filepath.Join(f.app.downloadDir, "payload.mkv")); err != nil {
						t.Fatal(err)
					}
					dl.SetSourcePath("payload.mkv")
				} else {
					transfer = catalogfile.TransferInPlace
					dl.SetSeedObligation(&model.SeedObligation{Mode: model.SeedTimeOnly, MinSeconds: 4 * 3600}).
						SetTorrentObservation(&model.TorrentObservation{SeedingSeconds: 3600})
					wait = 3 * time.Hour
				}
				dl.ExecX(ctx)
				var file *ent.CatalogFile
				if err := db.Transact(ctx, func(tx *store.Tx) error {
					var err error
					file, err = moviecatalog.AddMovieFile(ctx, tx, movie.ID, moviecatalog.MovieFileInput{RootID: root.ID,
						Path: from, SizeBytes: int64(len(from)), Source: catalogfile.SourceImport, Transfer: transfer})
					if err != nil {
						return err
					}
					if mode == "in place" {
						return tx.Catalog.CatalogFile.UpdateOneID(file.ID).SetDownloadID("seeding-fixture").Exec(ctx)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if err := applyMovieRenameRefresh(t, db, movie.ID, "New Vessel", "", time.Now()); err != nil {
					t.Fatal(err)
				}
				jobs := renameJobs(t, db)
				if len(jobs) != 1 {
					t.Fatalf("jobs = %d", len(jobs))
				}
				startRenameQueue(t, db)
				for range 2 {
					started := time.Now()
					runRenameJob(t, db, jobs[0].ID, rivertype.JobStateScheduled)
					job, err := db.Queue.JobGet(ctx, jobs[0].ID)
					if err != nil {
						t.Fatal(err)
					}
					if job.AttemptedAt != nil {
						started = *job.AttemptedAt
					}
					if delay := job.ScheduledAt.Sub(started); delay < wait-time.Second || delay > wait+time.Minute {
						t.Fatalf("seeding retry delay = %v, want %v", delay, wait)
					}
					if job.Attempt != jobs[0].Attempt || job.MaxAttempts != 25 {
						t.Fatalf("snooze spent an attempt: got %d/%d, started at %d/25", job.Attempt, job.MaxAttempts, jobs[0].Attempt)
					}
				}
				awaitRenameFixture(t, func() bool {
					return db.Catalog.AuditEvent.Query().Where(auditevent.ActionEQ("library.rename"),
						auditevent.TargetIDEQ(strconv.FormatInt(file.ID, 10)), auditevent.OutcomeEQ(auditevent.OutcomeDenied)).ExistX(ctx)
				})
				if !exists(root.Path, from) {
					t.Fatal("seeding payload was renamed")
				}
				db.Catalog.Download.UpdateOneID("seeding-fixture").SetRetention(download.RetentionStopped).ExecX(ctx)
				runRenameJob(t, db, jobs[0].ID, rivertype.JobStateCompleted)
				if !exists(root.Path, "New Vessel (2024)/New Vessel (2024).mkv") || mode == "same inode" && !exists(f.app.downloadDir, "payload.mkv") {
					t.Fatal("seeding completion did not resume the rename with its payload intact")
				}
			})
		})
	}
	t.Run("off", func(t *testing.T) {
		checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
			ctx := t.Context()
			cfg := indexerTestConfig(t)
			cfg.Database = database
			core := openTestApp(t, cfg)
			db := core.store
			root, err := libraryroots.DefaultMovieRoot(ctx, db.Catalog)
			if err != nil {
				t.Fatal(err)
			}
			options := namingsvc.BuiltinMovieScheme().Options
			options.Rename = false
			scheme, err := core.namingService().CreateScheme(ctx, namingsvc.NamingSchemeInput{Name: "Keep names",
				Templates: namingsvc.BuiltinMovieScheme().Templates, Options: options}, nil)
			if err != nil {
				t.Fatal(err)
			}
			db.Catalog.RootFolder.UpdateOneID(root.ID).SetDefaultNamingSchemeID(scheme.Id).ExecX(ctx)
			movie := newTestMovie(t, db, moviecatalog.MovieInput{Title: "Station", ExternalIDs: []string{"tmdb:704"}})
			const from = "Station (2024)/Station (2024).mkv"
			writeLibraryFiles(t, root.Path, from)
			addTestMovieFile(t, db, movie.ID, root.ID, from, int64(len(from)), catalogfile.SourceImport)
			if err := applyMovieRenameRefresh(t, db, movie.ID, "New Station", "", time.Now()); err != nil {
				t.Fatal(err)
			}
			if len(renameJobs(t, db)) != 0 || !exists(root.Path, from) {
				t.Fatal("rename off changed the file or queued work")
			}
		})
	})
}

func TestAutomaticRenameRefreshRollbackAndConflict(t *testing.T) {
	core, cfg := openNamingTestApp(t, SettingsPreviewSource{}, false)
	ctx, db := t.Context(), core.store
	root, err := libraryroots.DefaultMovieRoot(ctx, db.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	a := newTestMovie(t, db, moviecatalog.MovieInput{Title: "First", ExternalIDs: []string{"tmdb:705"}})
	b := newTestMovie(t, db, moviecatalog.MovieInput{Title: "Second", ExternalIDs: []string{"tmdb:706"}})
	currentA, currentB := "First (2024)/First (2024).mkv", "Second (2024)/Second (2024).mkv"
	target := "Collision (2024)/Collision (2024).mkv"
	writeLibraryFiles(t, cfg.LibraryDir, currentA, currentB, target)
	addTestMovieFile(t, db, a.ID, root.ID, currentA, 1, catalogfile.SourceImport)
	addTestMovieFile(t, db, b.ID, root.ID, currentB, 1, catalogfile.SourceImport)
	publish := db.OnPublish
	fail := errors.New("fail after enqueue")
	db.OnPublish = func(ctx context.Context, tx *store.Tx, event *ent.Event) error {
		if err := publish(ctx, tx, event); err != nil {
			return err
		}
		if event.Type == moviecatalog.MovieRefreshedEvent {
			return fail
		}
		return nil
	}
	now := time.Now()
	if err := applyMovieRenameRefresh(t, db, a.ID, "Collision", "", now); !errors.Is(err, fail) {
		t.Fatalf("refresh error = %v", err)
	}
	db.OnPublish = publish
	if len(renameJobs(t, db)) != 0 || db.Catalog.Item.GetX(ctx, a.ID).Title != "First" {
		t.Fatal("failed refresh left a job or metadata changes")
	}
	// G1 publishes the retained catalog item ID in the same transaction.
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		if err := tx.Catalog.Item.UpdateOneID(a.ID).SetTitle("Collision").Exec(ctx); err != nil {
			return err
		}
		return tx.Publish(ctx, "movie", "catalog.entity_merged", map[string]string{
			"from": "999999", "to": strconv.FormatInt(a.ID, 10),
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := applyMovieRenameRefresh(t, db, b.ID, "Collision", "", now); err != nil {
		t.Fatal(err)
	}
	jobs := renameJobs(t, db)
	if len(jobs) != 2 {
		t.Fatalf("jobs for two titles = %d", len(jobs))
	}
	startRenameQueue(t, db)
	for _, job := range jobs {
		runRenameJob(t, db, job.ID, rivertype.JobStateCompleted)
	}
	for _, name := range []string{currentA, currentB, target} {
		data, err := os.ReadFile(filepath.Join(cfg.LibraryDir, name))
		if err != nil || string(data) != name {
			t.Fatalf("conflict changed %s: %q, %v", name, data, err)
		}
	}
	if err := os.Remove(filepath.Join(cfg.LibraryDir, target)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(cfg.LibraryDir, filepath.Dir(target))); err != nil {
		t.Fatal(err)
	}
	unknown := filepath.ToSlash(filepath.Join(filepath.Dir(currentA), "unknown.txt"))
	writeLibraryFiles(t, cfg.LibraryDir, unknown)
	for _, job := range jobs {
		var args struct {
			TitleID int64 `json:"titleId,string"`
		}
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			t.Fatal(err)
		}
		if args.TitleID == a.TitleID {
			runRenameJob(t, db, job.ID, rivertype.JobStateCompleted)
		}
	}
	if exists(cfg.LibraryDir, target) || !exists(cfg.LibraryDir, unknown) || !exists(cfg.LibraryDir, currentA) {
		t.Fatal("automatic rename moved a partially managed folder")
	}
	if err := os.Remove(filepath.Join(cfg.LibraryDir, unknown)); err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs {
		runRenameJob(t, db, job.ID, rivertype.JobStateCompleted)
	}
	if !exists(cfg.LibraryDir, target) || exists(cfg.LibraryDir, currentA) == exists(cfg.LibraryDir, currentB) {
		t.Fatal("exactly one of the competing titles should acquire the destination")
	}
}

func TestAutomaticRenameIgnores5000UnchangedTitles(t *testing.T) {
	core, _ := openNamingTestApp(t, SettingsPreviewSource{}, false)
	ctx, db := t.Context(), core.store
	seedRootlessMovies(t, db, 5000)
	release := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	db.Catalog.Item.Update().Where(item.KindEQ(item.KindMovie)).SetReleaseAt(release).SetReleasePrecision(item.ReleasePrecisionDay).ExecX(ctx)
	now := time.Now().UTC()
	repo := metadatarepo.New(db)
	n, err := repo.EnsureMovieRefreshRoots(ctx, now, 0)
	if err != nil || n != 5000 {
		t.Fatalf("refresh roots = %d: %v", n, err)
	}
	roots := db.Catalog.MetadataRefresh.Query().AllX(ctx)
	start := time.Now()
	for _, row := range roots {
		if err := applyMovieRenameRefresh(t, db, *row.ItemID, "Legacy Movie", "New overview", now); err != nil {
			t.Fatal(err)
		}
	}
	if jobs := renameJobs(t, db); len(jobs) != 0 {
		t.Fatalf("unchanged naming inputs queued %d jobs", len(jobs))
	}
	t.Logf("5000 metadata refreshes with unchanged naming inputs completed in %s, 0 rename jobs", time.Since(start))
}
