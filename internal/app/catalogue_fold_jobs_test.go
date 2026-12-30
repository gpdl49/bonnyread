package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestCatalogueFoldQueuedMovieJobs(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		indexer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("q") != "Surviving Movie" {
				http.Error(w, "expected the surviving movie", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/rss+xml")
			fmt.Fprint(w, "<rss><channel></channel></rss>")
		}))
		t.Cleanup(indexer.Close)
		h := openIdentityApp(t, func(c *Config) {
			c.Database = database
			c.IndexerOrigin = indexer.URL
		})
		app := h.core
		db := app.store
		var from, to *catalogrow.Movie
		var err error
		searchID := uuid.NewString()
		downloadID := uuid.NewString()
		storage := filepath.Join(app.downloadDir, nzbfast.Category, downloadID)
		if err := os.MkdirAll(storage, 0700); err != nil {
			t.Fatal(err)
		}
		payload, err := os.ReadFile("../platform/fixture/lantern-harbor.mp4")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(storage, fixture.MediaName), payload, 0600); err != nil {
			t.Fatal(err)
		}
		work := attempt{app: app}
		effect, err := work.inspectImportPayload(ctx, downloadID, storage)
		if err != nil {
			t.Fatal(err)
		}
		jobs := map[int64]rivertype.JobState{}
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			from, err = moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: fixture.MovieTitle, Year: fixture.MovieYear, Slot: Slot, ExternalIDs: []string{"tmdb:991"}})
			if err != nil {
				return err
			}
			to, err = moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: "Surviving Movie", Year: 2020, Slot: Slot, ExternalIDs: []string{"tmdb:992"}})
			if err != nil {
				return err
			}
			if err := tx.Catalog.Search.Create().SetID(searchID).SetItemID(from.ID).Exec(ctx); err != nil {
				return err
			}
			effect, err = work.movieAttempt().PlanImport(ctx, tx, from, fixture.AcceptedTitle, effect)
			if err != nil {
				return err
			}
			if err := tx.Catalog.Download.Create().SetID(downloadID).SetReleaseID(fixture.AcceptedGUID).
				SetReleaseTitle(fixture.AcceptedTitle).SetNzbURL("http://127.0.0.1:1/fixture").SetPhase(download.PhaseImporting).
				SetClientID("fixture-client").SetAddIntent(true).SetLibraryPath(effect.Destination).SetSourcePath(effect.Source).
				SetSha256(effect.Fingerprint.SHA256).SetSizeBytes(effect.Fingerprint.Size).Exec(ctx); err != nil {
				return err
			}
			if _, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, downloadID, from.ItemSlotID); err != nil {
				return err
			}
			for name, target := range map[string]string{"submit": downloadID, "import": downloadID, "search": searchID} {
				row, err := app.enqueue(ctx, tx, workflow.Args{Action: name, ItemID: from.ID, Target: target, Owner: "fixture-owner"}, 0)
				if err != nil {
					return err
				}
				jobs[row.ID] = rivertype.JobStateCompleted
			}
			resolve, err := db.Queue.InsertTx(ctx, tx.SQL, movie.PendingResolveArgs{ItemID: from.ID, Slot: Slot}, nil)
			if err != nil {
				return err
			}
			jobs[resolve.Job.ID] = rivertype.JobStateCancelled
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			source, err := metadatarepo.FindIdentity(ctx, tx.Catalog, "tmdb", "movie", "991")
			if err != nil {
				return err
			}
			return moviecatalog.MergeMovie(ctx, tx, source, "992", time.Now())
		}); err != nil {
			t.Fatal(err)
		}
		runFoldedQueue(t, db, jobs)
		if found := db.Catalog.Search.GetX(ctx, searchID); found.ItemID != to.ID || string(found.State) != "succeeded" {
			t.Fatalf("queued search did not finish on the survivor: %+v", found)
		}
		if id, err := downloadrow.DownloadItemID(ctx, db.Catalog, downloadID); err != nil || id != to.ID {
			t.Fatalf("queued submit and import target: %d, %v", id, err)
		}
		if row := db.Catalog.Download.GetX(ctx, downloadID); row.Phase != download.PhaseImported {
			t.Fatalf("queued import did not finish: %+v", row)
		}
		if data, err := os.ReadFile(filepath.Join(h.config.LibraryDir, effect.Destination)); err != nil || string(data) != string(payload) {
			t.Fatalf("imported bytes did not reach their original destination: %v", err)
		}
	})
}

type queueFoldProvider struct{}

func (queueFoldProvider) Fetch(_ context.Context, ref metadata.Ref, _ metadata.FetchOpts) (metadata.Doc, error) {
	ref.ID = "402"
	return nil, &metadata.RedirectedError{To: ref}
}

func TestCatalogueFoldQueuedTVJobs(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f := newTVImportFixture(t, database)
		ctx, app := t.Context(), f.app
		db := app.store
		series, _, err := tvcatalog.IngestTVSeries(ctx, db, model.TVCatalogSeries{TVDBID: 102, Title: "Harbor Signal",
			Seasons: []model.TVCatalogSeason{{TVDBID: 202, Number: 1, Episodes: []model.TVCatalogEpisode{{TVDBID: 402, Title: "Low Tide", Number: 2}}}}})
		if err != nil {
			t.Fatal(err)
		}
		targetEpisode, err := db.TVEpisodeByTVDBID(ctx, 402)
		if err != nil {
			t.Fatal(err)
		}
		jobs := map[int64]rivertype.JobState{}
		packID := uuid.NewString()
		downloadID := uuid.NewString()
		owner := db.Catalog.User.Query().OnlyX(ctx)
		oldSeason := f.info.SeasonID
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			slot, _, err := tvcatalog.SetTVEpisodeMonitoring(ctx, tx, model.TVMonitoringInput{SeriesID: series.ID, EpisodeID: targetEpisode.ID,
				QualityProfileID: f.place.QualityProfileID, RootFolderID: f.place.RootFolderID, SlotDefinitionID: f.place.SlotDefinitionID,
				Path: "shows/tvdb-102", Monitored: true})
			if err != nil {
				return err
			}
			newSeason := tx.Catalog.EpisodeInfo.GetX(ctx, targetEpisode.ID).SeasonID
			// The resolver and season search must handle a removed season and title slot.
			for _, pair := range []struct {
				table string
				id    int64
			}{{"entities", newSeason}, {"title_slots", slot.TitleSlotID}} {
				if _, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), "UPDATE "+pair.table+" SET created_at = ? WHERE id = ?"),
					time.Now().AddDate(-1, 0, 0), pair.id); err != nil {
					return err
				}
			}
			for _, id := range []string{downloadID, packID} {
				if err := tx.Catalog.Download.Create().SetID(id).SetReleaseID(id).SetReleaseTitle("Harbor Signal").
					SetNzbURL("http://127.0.0.1:1/fixture").SetPhase(download.PhaseImported).Exec(ctx); err != nil {
					return err
				}
			}
			if _, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, downloadID, f.slot.ID); err != nil {
				return err
			}
			if err := tx.Catalog.TVPackDownload.Create().SetDownloadID(packID).SetReleaseID(packID).SetTitleSlotID(f.place.ID).
				SetSeasonID(oldSeason).SetRootFolderID(f.place.RootFolderID).SetPlacementPath(f.place.Path).SetFullSeason(true).Exec(ctx); err != nil {
				return err
			}
			for _, action := range []string{workflow.TVSubmitAction, workflow.TVImportAction, workflow.TVSeasonSearchAction} {
				args := workflow.Args{Action: action, Target: downloadID, Owner: "fixture-owner"}
				want := rivertype.JobStateCompleted
				if action == workflow.TVSeasonSearchAction {
					args.Target, args.TVSeasonPlacement = strconv.FormatInt(oldSeason, 10), strconv.FormatInt(f.place.ID, 10)
					args.Requester, args.TVSeasonRoot = owner.ID, f.place.RootFolderID
					want = rivertype.JobStateCancelled
				}
				row, err := app.enqueue(ctx, tx, args, 0)
				if err != nil {
					return err
				}
				jobs[row.ID] = want
			}
			resolve, err := db.Queue.InsertTx(ctx, tx.SQL, tv.ResolveArgs{TitleSlotID: f.place.ID, SeasonID: oldSeason}, nil)
			if err != nil {
				return err
			}
			jobs[resolve.Job.ID] = rivertype.JobStateCompleted
			submit, err := db.Queue.InsertTx(ctx, tx.SQL, tv.PackArgs{GrabID: packID}, nil)
			if err != nil {
				return err
			}
			jobs[submit.Job.ID] = rivertype.JobStateCompleted
			importJob, err := db.Queue.InsertTx(ctx, tx.SQL, tv.PackImportArgs{GrabID: packID}, nil)
			if err != nil {
				return err
			}
			jobs[importJob.Job.ID] = rivertype.JobStateCompleted
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		source, err := metadatarepo.FindIdentity(ctx, db.Catalog, "tvdb", "series", "101")
		if err != nil {
			t.Fatal(err)
		}
		snapshot := tvassemble.Snapshot{Series: tvassemble.Series{Ref: metadata.Ref{Source: "tvdb", Kind: metadata.Series, ID: "102"}, Name: series.Title},
			Seasons: []tvassemble.Season{{Ref: metadata.Ref{Source: "tvdb", Kind: metadata.Season, ID: "202"}, Number: 1, Name: "Season 1",
				Episodes: []tvassemble.Episode{{Ref: metadata.Ref{Source: "tvdb", Kind: metadata.Episode, ID: "402"}, Name: "Low Tide", SeasonNumber: 1, EpisodeNumber: 2}}}}}
		plan, err := tvcatalog.PrepareTVFold(ctx, db, source, snapshot, queueFoldProvider{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Transact(ctx, func(tx *store.Tx) error { return plan.Apply(ctx, tx, time.Now()) }); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Catalog.Entity.Get(ctx, oldSeason); !ent.IsNotFound(err) {
			t.Fatalf("old season still present: %v", err)
		}
		runFoldedQueue(t, db, jobs)
		pack, err := downloadrow.ReadTVPack(ctx, db.Catalog, packID)
		if err != nil || pack.Edges.TvPack.SeasonID == oldSeason || pack.Edges.TvPack.TitleSlotID == f.place.ID {
			t.Fatalf("pack jobs lost their durable reservation: %+v, %v", pack, err)
		}
	})
}

func runFoldedQueue(t *testing.T, db *store.Store, jobs map[int64]rivertype.JobState) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := db.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := db.Queue.StopAndCancel(stop); err != nil {
			t.Error(err)
		}
	})
	for id, want := range jobs {
		waitUntil(t, ctx, func() bool {
			row, err := db.Queue.JobGet(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if row.State == rivertype.JobStateRetryable || row.State == rivertype.JobStateDiscarded ||
				(row.State == rivertype.JobStateCancelled && want != row.State) {
				t.Fatalf("queued job %d (%s): want %s, got %s (%v)", id, row.Kind, want, row.State, row.Errors)
			}
			return row.State == want
		})
	}
}
