package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// TestTVRootStartsDegraded restarts with an unavailable registered TV root
// while a movie and an episode wait to be imported.
func TestTVRootStartsDegraded(t *testing.T) {
	foreign := []byte(uuid.NewString() + "\n")
	for _, test := range []struct {
		name, reason string
		permissions  bool
		// damage returns a function that restores the root.
		damage func(f tvImportFixture, away string) func()
		// marker is the marker file that must survive the degraded run.
		marker []byte
	}{
		{name: "mount absent", reason: "root_unavailable", damage: func(f tvImportFixture, away string) func() {
			f.must(os.Rename(f.library, away))
			return func() { f.must(os.Rename(away, f.library)) }
		}},
		{name: "empty mount point", reason: "missing_marker", damage: func(f tvImportFixture, away string) func() {
			f.must(os.Rename(f.library, away))
			f.must(os.Mkdir(f.library, 0700))
			// Remove fails unless the mount point is still empty.
			return func() { f.must(os.Remove(f.library)); f.must(os.Rename(away, f.library)) }
		}},
		{name: "foreign marker", reason: "marker_mismatch", marker: foreign, damage: func(f tvImportFixture, away string) func() {
			f.must(os.Rename(f.library, away))
			f.must(os.Mkdir(f.library, 0700))
			f.must(os.WriteFile(filepath.Join(f.library, placement.RootMarker), foreign, 0600))
			return func() { f.must(os.RemoveAll(f.library)); f.must(os.Rename(away, f.library)) }
		}},
		{name: "replaced by a symlink", reason: "root_unavailable", damage: func(f tvImportFixture, away string) func() {
			f.must(os.Rename(f.library, away)) // the target holds the right marker
			f.must(os.Symlink(away, f.library))
			return func() { f.must(os.Remove(f.library)); f.must(os.Rename(away, f.library)) }
		}},
		{name: "access denied", reason: "root_unavailable", permissions: true, damage: func(f tvImportFixture, _ string) func() {
			f.must(os.Chmod(f.library, 0))
			f.Cleanup(func() { _ = os.Chmod(f.library, 0700) })
			return func() { f.must(os.Chmod(f.library, 0700)) }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.permissions && os.Geteuid() == 0 {
				t.Skip("root ignores file permissions")
			}
			checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				f := newTVImportFixture(t, database)
				h := f.web
				owner := cookieCredential(h.login())
				episode := queueTVImport(f)
				movie := queueMovieImport(f)
				before := f.app.store.Catalog.RootFolder.GetX(ctx, tv.MonitoringRootID)

				f.must(h.core.Close())
				repair := test.damage(f, f.library+"-away")
				h.open()
				h.core.downloader = &fakeDownloader{root: h.core.downloadDir, marker: movie}
				catalog := h.core.store.Catalog
				f.must(h.core.Start(ctx))
				t.Cleanup(func() {
					stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					if err := h.core.Stop(stop); err != nil {
						t.Error(err)
					}
				})

				// Movies import while the episode waits.
				waitUntil(t, ctx, func() bool { return catalog.Download.GetX(ctx, movie).Phase == download.PhaseImported })
				waitUntil(t, ctx, func() bool {
					row := catalog.Download.GetX(ctx, episode)
					return row.Phase == download.PhaseImporting && row.Detail == "library_root_unavailable"
				})
				h.expect(h.send("GET", "/readyz", "", credential{}), 204, "")
				waitUntil(t, ctx, func() bool {
					w := h.send("GET", "/api/v1/health", "", owner)
					for _, issue := range decode[gen.HealthIssueList](t, w).Issues {
						if issue.CheckId == tvRootHealthCheckID {
							return issue.Args["reason"] == test.reason
						}
					}
					return false
				})
				monitor := fmt.Sprintf("/api/v1/tv/series/%d/episodes/%d/monitoring", f.series, f.slot.ItemID)
				h.expect(h.send("PUT", monitor, `{"monitored":true}`, owner), 409, "conflict")
				marker, err := os.ReadFile(filepath.Join(f.library, placement.RootMarker))
				if test.name != "replaced by a symlink" && (string(marker) != string(test.marker) || (err == nil) != (test.marker != nil)) {
					t.Errorf("marker after a degraded start = %q, %v", marker, err)
				}
				if count := catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(tv.MonitoringRootID)).CountX(ctx); count != 0 {
					t.Errorf("a degraded start recorded %d TV files", count)
				}

				// The same process recovers. Retry replaces the snooze delay.
				repair()
				if _, err := os.Stat(filepath.Join(f.library, "shows")); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("a degraded start wrote to the TV library: %v", err)
				}
				after := catalog.RootFolder.GetX(ctx, tv.MonitoringRootID)
				if after.Marker != before.Marker || after.Path != before.Path || after.Version != before.Version {
					t.Errorf("the catalog root changed from %v to %v", before, after)
				}
				waitUntil(t, ctx, func() bool {
					jobs, err := h.core.store.Queue.JobList(ctx, river.NewJobListParams().Queues(workflow.TVQueue, workflow.IOQueue).States("scheduled", "available"))
					f.must(err)
					for _, job := range jobs.Jobs {
						_, err := h.core.store.Queue.JobRetry(ctx, job.ID)
						f.must(err)
					}
					return catalog.Download.GetX(ctx, episode).Phase == download.PhaseImported
				})
				path := filepath.Join(f.library, "shows/tvdb-101/Season 1", tvImportName)
				if content, err := os.ReadFile(path); err != nil || string(content) != tvImportContent {
					t.Errorf("recovered import = %q, %v", content, err)
				}
				h.expect(h.send("PUT", monitor, `{"monitored":true}`, owner), 200, "")
			})
		})
	}
}

// queueTVImport journals a finished episode and queues its import.
func queueTVImport(f tvImportFixture) string {
	f.Helper()
	ctx := f.Context()
	row, storage := f.download(tvImportRelease, tvImportFile)
	payload, err := (attempt{app: f.app}).tvAttempt().InspectImport(ctx, row, storage)
	f.must(err)
	journal, err := f.plan(payload)
	f.must(err)
	f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
		if _, _, err := tvcatalog.RecordTVObservation(ctx, tx, row.ID, row.Version, store.TVObservation{Phase: download.PhaseImporting, Journal: &journal}); err != nil {
			return err
		}
		_, err := f.app.enqueue(ctx, tx, workflow.Args{Action: workflow.TVImportAction, Target: row.ID, Owner: "fixture-owner"}, 0)
		return err
	}))
	return row.ID
}

// queueMovieImport queues the observation of a finished movie download.
func queueMovieImport(f tvImportFixture) string {
	f.Helper()
	ctx, id := f.Context(), uuid.NewString()
	output := filepath.Join(f.app.downloadDir, nzbfast.Category, id)
	f.must(os.MkdirAll(output, 0700))
	f.must(os.WriteFile(filepath.Join(output, "source.mkv"), []byte("synthetic movie"), 0600))
	f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
		movie, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: "Movie", Year: 2024, Slot: Slot})
		if err != nil {
			return err
		}
		if err := tx.Catalog.Download.Create().SetID(id).SetPhase(download.PhaseDownloading).
			SetReleaseTitle("Movie Release").SetReleaseID("fixture:download").SetNzbURL("http://127.0.0.1:1/example").
			SetAddIntent(true).SetClientID("NZB-fixture").Exec(ctx); err != nil {
			return err
		}
		if err := targetMovie(ctx, tx, id, movie); err != nil {
			return err
		}
		_, err = f.app.enqueue(ctx, tx, workflow.Args{Action: "observe", ItemID: movie.ID, Target: id, Owner: "fixture-owner"}, 0)
		return err
	}))
	return id
}

func TestTVRootStartupRefusals(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		config := rootFolderTestConfig(t, false)
		config.Database, config.NodeID = database, "tv-startup"
		base := filepath.Dir(config.LibraryDir)
		television, link := filepath.Join(base, "television"), filepath.Join(base, "link")
		start := func(path string) (*ent.RootFolder, error) {
			t.Helper()
			config.TVLibraryDir = path
			core, err := Open(ctx, config)
			if err != nil {
				return nil, err
			}
			defer func() { must(core.Close()) }()
			root, err := core.store.Catalog.RootFolder.Get(ctx, tv.MonitoringRootID)
			if ent.IsNotFound(err) {
				return nil, nil
			}
			return root, err
		}
		refuse := func(name, path string) {
			t.Helper()
			if _, err := start(path); err == nil || !strings.Contains(err.Error(), "configure TV library") {
				t.Errorf("%s: %v, want a refused start", name, err)
			}
		}

		// First setup stays strict and registers nothing.
		refuse("first setup, absent", television)
		refuse("first setup, relative", "television")
		refuse("first setup, movie library", config.LibraryDir)
		must(os.WriteFile(television, nil, 0600))
		refuse("first setup, file", television)
		must(os.Remove(television))
		must(os.Mkdir(television, 0700))
		marker, foreign := filepath.Join(television, placement.RootMarker), uuid.NewString()+"\n"
		must(os.WriteFile(marker, []byte(foreign), 0600))
		refuse("first setup, foreign marker", television)
		if content, err := os.ReadFile(marker); err != nil || string(content) != foreign {
			t.Errorf("first setup changed a foreign marker: %q, %v", content, err)
		}
		if root, err := start(""); root != nil || err != nil {
			t.Fatalf("a refused setup registered %v, %v", root, err)
		}
		must(os.Remove(marker))
		registered, err := start(television)
		must(err)

		// Another path is refused, even with a copy of the right marker.
		other := filepath.Join(base, "other")
		must(os.Mkdir(other, 0700))
		refuse("registered, other directory", other)
		original, err := os.ReadFile(marker)
		must(err)
		must(os.WriteFile(filepath.Join(other, placement.RootMarker), original, 0600))
		refuse("registered, copied marker", other)
		refuse("registered, absent other path", filepath.Join(base, "absent"))
		refuse("registered, relative", "television")
		must(os.Symlink(other, link))
		refuse("registered, link to another directory", link)
		must(os.Remove(link))

		// An alias is accepted only while it resolves to the stored path.
		must(os.Symlink(television, link))
		for _, path := range []string{link, television + "/"} {
			if _, err := start(path); err != nil {
				t.Errorf("start with %s: %v", filepath.Base(path), err)
			}
		}
		must(os.Rename(television, television+"-away"))
		refuse("registered, dangling link", link)
		for _, path := range []string{television, television + "/"} {
			if root, err := start(path); err != nil || root.Marker != registered.Marker || root.Path != television {
				t.Errorf("start with an absent registered root = %v, %v", root, err)
			}
		}
		if _, err := os.Lstat(television); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a degraded start created the root: %v", err)
		}

		// Setup runs under the migration lock and leaves the alias unresolved.
		config.TVLibraryDir = television
		core, err := Open(ctx, config)
		must(err)
		if err := core.tvMonitoringRoot().SetupMonitoringRoot(ctx, link); err != nil {
			t.Errorf("setup resolved the alias under the lock: %v", err)
		}
		if err := core.checkTVLibraryPath(ctx, link); !errors.Is(err, tv.ErrLibraryMismatch) {
			t.Errorf("the later check accepted a dangling alias: %v", err)
		}
		_, err = core.store.State.DB.ExecContext(ctx, store.Bind(database.IsPostgres(), "UPDATE root_folders SET read_only = ? WHERE id = ?"), true, tv.MonitoringRootID)
		must(err)
		must(core.Close())
		must(os.Rename(television+"-away", television))
		refuse("registered, read-only", television)
	})
}
