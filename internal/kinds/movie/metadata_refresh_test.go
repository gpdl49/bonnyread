package movie

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/sources"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatadoc"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatarefresh"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
	"github.com/riverqueue/river"
)

func eachMovieMetadataEngine(t *testing.T, test func(*testing.T, *store.Store)) {
	run := func(t *testing.T, database store.DatabaseConfig) {
		db, err := store.OpenConfigured(t.Context(), t.TempDir(), database, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		test(t, db)
	}
	t.Run("sqlite", func(t *testing.T) { run(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { run(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

type refreshModule struct{ jobs *refresh.Jobs }

func (refreshModule) Name() string                           { return "fixture_metadata_refresh" }
func (m refreshModule) Register(r *registry.Registrar) error { return m.jobs.RegisterJobs(r) }

type emptyChanges struct{}

func (emptyChanges) Changes(context.Context, metadata.EntityKind, time.Time) (metadata.ChangeBatch, error) {
	return metadata.ChangeBatch{}, nil
}

func TestMovieChangePlannerWith5000Movies(t *testing.T) {
	eachMovieMetadataEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		at := time.Date(2031, 6, 1, 0, 0, 0, 0, time.UTC)
		var timestamp atomic.Int64
		timestamp.Store(at.Unix())
		clock := func() time.Time { return time.Unix(timestamp.Load(), 0).UTC() }
		var changes, details, tvChanges atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/3/movie/changes":
				changes.Add(1)
				fmt.Fprint(w, `{"page":1,"total_pages":1,"results":[{"id":1},{"id":9001}]}`)
			case "/3/tv/changes":
				tvChanges.Add(1)
				fmt.Fprint(w, `{"page":1,"total_pages":0,"results":[]}`)
			case "/3/movie/1":
				details.Add(1)
				fmt.Fprint(w, movieFixture)
			case "/3/movie/2":
				details.Add(1)
				fmt.Fprint(w, strings.Replace(movieFixture, `"id":1`, `"id":2`, 1))
			default:
				t.Errorf("unexpected request %s", r.URL.Path)
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		client := testMovieTMDb(t, server.URL, clock)
		repo := metadatarepo.New(db)
		first := seedMovieMetadataLibrary(t, db, 5000, at.Add(90*24*time.Hour))
		worker := MetadataRefresh{Store: db, Source: client, Now: clock, Random: func() float64 { return 0.5 }}
		jobs := refresh.NewJobs(db, emptyChanges{}, client, nil, clock, nil)
		jobs.Movie = worker
		reg, err := registry.Collect(refreshModule{jobs})
		if err != nil {
			t.Fatal(err)
		}
		workers, err := reg.Workers()
		if err != nil {
			t.Fatal(err)
		}
		if err := db.ConfigureQueue(workers, reg.Queues()...); err != nil {
			t.Fatal(err)
		}
		old := at.Add(-15 * 24 * time.Hour)
		if err := repo.SetChangeFeed(ctx, "tmdb:movie", &old, old); err != nil {
			t.Fatal(err)
		}
		if err := jobs.Plan(ctx); err != nil {
			t.Fatal(err)
		}
		if n := db.Catalog.MetadataRefresh.Query().Where(metadatarefresh.EnqueuedAtNotNil()).CountX(ctx); n != 0 || changes.Load() != 0 {
			t.Fatalf("old window paged or marked movies: %d roots, %d requests", n, changes.Load())
		}
		timestamp.Store(at.Add(16 * time.Minute).Unix())
		if err := jobs.Plan(ctx); err != nil {
			t.Fatal(err)
		}
		queued, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds(refresh.Args{}.Kind()))
		if err != nil || len(queued.Jobs) != 1 {
			t.Fatalf("queued jobs = %v, %v", queued, err)
		}
		if err := db.Queue.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := db.Queue.Stop(stop); err != nil {
				t.Error(err)
			}
		})
		deadline := time.Now().Add(10 * time.Second)
		for db.Catalog.Item.GetX(ctx, first).Title != "Updated Movie" {
			if time.Now().After(deadline) {
				t.Fatal("scheduled movie refresh did not run")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if changes.Load() != 1 || details.Load() != 1 || tvChanges.Load() != 1 {
			t.Fatalf("requests: movie changes=%d movie details=%d TV changes=%d", changes.Load(), details.Load(), tvChanges.Load())
		}
		if n := db.Catalog.MetadataRefresh.Query().Where(metadatarefresh.LastSuccessAtNotNil()).CountX(ctx); n != 1 {
			t.Fatalf("updated %d roots, want one", n)
		}
		if n := db.Catalog.Event.Query().Where(event.TypeEQ(catalog.MovieRefreshedEvent)).CountX(ctx); n != 1 {
			t.Fatalf("published %d refresh events, want one", n)
		}
		// After another missed window, only the root that reached its age
		// boundary becomes due. No change pages are read on this tick.
		second := db.Catalog.MetadataRefresh.Query().Where(metadatarefresh.RootIDEQ("2")).OnlyX(ctx)
		ageDue := at.Add(89 * 24 * time.Hour)
		second.Update().SetNextDueAt(ageDue).ExecX(ctx)
		timestamp.Store(ageDue.Unix())
		if err := jobs.Plan(ctx); err != nil {
			t.Fatal(err)
		}
		deadline = time.Now().Add(10 * time.Second)
		for db.Catalog.MetadataRefresh.GetX(ctx, second.ID).LastSuccessAt == nil {
			if time.Now().After(deadline) {
				t.Fatal("movie that reached its age limit did not refresh")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if changes.Load() != 1 || details.Load() != 2 || tvChanges.Load() != 1 {
			t.Fatalf("requests after age fallback: movie changes=%d movie details=%d TV changes=%d", changes.Load(), details.Load(), tvChanges.Load())
		}
	})
}

const movieFixture = `{"id":1,"title":"Updated Movie","original_title":"Original Movie","overview":"Invented description","runtime":114,
"release_date":"2005-05-02","poster_path":"/p.jpg","vote_average":8,"vote_count":11,
"external_ids":{"imdb_id":"tt1234567"},"release_dates":{"results":[{"iso_3166_1":"US","release_dates":[
{"release_date":"2005-05-12T00:00:00.000Z","type":4,"certification":"PG"}]}]}}`

type movieCovers struct{ paths []string }

func (c *movieCovers) EvictTMDbImages(_ context.Context, paths []string) error {
	c.paths = append(c.paths, paths...)
	return nil
}

func TestMovieMetadataNotFoundAnd200DayOutage(t *testing.T) {
	eachMovieMetadataEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		at := time.Date(2031, 6, 1, 0, 0, 0, 0, time.UTC)
		clock := func() time.Time { return at }
		var status atomic.Int32
		status.Store(http.StatusOK)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(int(status.Load()))
			if status.Load() == http.StatusOK {
				fmt.Fprint(w, movieFixture)
			}
		}))
		defer server.Close()
		client := testMovieTMDb(t, server.URL, clock)
		repo := metadatarepo.New(db)
		id := seedMovieMetadataLibrary(t, db, 1, at)
		worker := MetadataRefresh{Store: db, Source: client, Now: clock, Random: func() float64 { return 0.5 }}
		alias := db.Catalog.AltTitle.Create().SetItemID(id).SetTitle("My Movie").SetCleanTitle("my movie").
			SetSource(alttitle.SourceUser).SetUsage(alttitle.UsageAll).SaveX(ctx)
		run := func(want refresh.Outcome) refresh.Result {
			t.Helper()
			result, err := worker.RefreshMovie(ctx, id)
			if err != nil || result.Outcome != want {
				t.Fatalf("refresh = %+v, %v; want %s", result, err, want)
			}
			return result
		}
		got := run(refresh.OutcomeApplied)
		if got.Root.TermsDeadline == nil || !got.Root.TermsDeadline.Equal(at.Add(tmdb.HardMaxAge)) ||
			!got.Root.NextDueAt.Equal(at.Add(90*24*time.Hour)) {
			t.Fatalf("age policy after success: %+v", got.Root)
		}
		row := db.Catalog.Item.GetX(ctx, id)
		if row.Title != "Updated Movie" || row.RuntimeMin == nil || *row.RuntimeMin != 114 ||
			row.ReleaseAt.Format(time.DateOnly) != "2005-05-02" || !strings.Contains(string(row.TmdbMetadata), "2005-05-12") ||
			!strings.Contains(string(row.TmdbMetadata), "Original Movie") {
			t.Fatalf("movie projection: %+v, %s", row, row.TmdbMetadata)
		}
		// The existing catalog title, monitoring and a linked file survive
		// both the upstream 404 and the sweep.
		owner := db.Catalog.Title.Query().Where(title.ItemIDEQ(id)).OnlyX(ctx)
		db.Catalog.RootFolder.Create().SetID("fixture-root").SetPath("/fixture-movies").SetMediaKind(rootfolder.MediaKindMovie).
			SetMarker(uuid.New()).ExecX(ctx)
		db.Catalog.SlotDefinition.Create().SetID("fixture-slot").SetName("fixture slot").SetMediaKind(slotdefinition.MediaKindMovie).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("movie").SetDiscriminator("movie").ExecX(ctx)
		titleSlot := db.Catalog.TitleSlot.Create().SetTitleID(owner.ID).SetRootFolderID("fixture-root").SetSlotDefinitionID("fixture-slot").
			SetPath("My Movie").SetQualityProfileID(1).SaveX(ctx)
		itemSlot := db.Catalog.ItemSlot.Create().SetItemID(id).SetTitleSlotID(titleSlot.ID).SetSlotDefinitionID("fixture-slot").SetMonitored(true).SaveX(ctx)
		file := db.Catalog.CatalogFile.Create().SetRootFolderID("fixture-root").SetTitleSlotID(titleSlot.ID).
			SetPath("My Movie/Untouched.mkv").SetSizeBytes(1024).SaveX(ctx)
		db.Catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(itemSlot.ID).ExecX(ctx)
		row.Update().SetRuntimeMin(120).ExecX(ctx)
		resolver := credentials.NewResolverWithProjectKeys(db.Catalog, func(projectkeys.Source) (string, bool) { return "", false })
		health := sources.TermsCheck{Repository: repo, Resolver: func() *credentials.Resolver { return resolver }}
		// TMDb TV enrichment ages out alongside the movie. TVDB-owned
		// descriptive data and the movie's user alias remain usable.
		series := db.Catalog.Entity.Create().SetKind(entity.KindSeries).SetTitle("Series").SetCleanTitle("series").
			SetSortTitle("series").SetAttrs(map[string]any{"overview": "TVDB description"}).SaveX(ctx)
		if err := repo.PutMetadataDoc(ctx, metadatarepo.MetadataDocInput{Source: "tmdb", Kind: "series", SourceID: "2",
			Doc:       json.RawMessage(`{"id":2,"name":"Series","vote_count":3,"poster_path":"/series.jpg"}`),
			FetchedAt: at, HardMaxAge: tmdb.HardMaxAge}); err != nil {
			t.Fatal(err)
		}
		status.Store(http.StatusBadGateway)
		at = at.Add(100 * 24 * time.Hour)
		run(refresh.OutcomeError)
		at = at.Add(100 * 24 * time.Hour)
		covers := &movieCovers{}
		sweep, err := tmdb.TMDbTermsSweep(ctx, db, covers, at)
		if err != nil || sweep.Deleted != 2 || len(covers.paths) != 2 {
			t.Fatalf("terms sweep = %+v, %v, images %v", sweep, err, covers.paths)
		}
		row = db.Catalog.Item.GetX(ctx, id)
		compact := string(row.TmdbMetadata)
		for _, field := range []string{"overview", "poster_path", "vote_count", "certification"} {
			if strings.Contains(compact, field) {
				t.Errorf("stale %s in %s", field, compact)
			}
		}
		for _, value := range []string{"Original Movie", "2005-05-12"} {
			if !strings.Contains(compact, value) {
				t.Errorf("lost %s from %s", value, compact)
			}
		}
		if db.Catalog.AltTitle.GetX(ctx, alias.ID).Title != "My Movie" ||
			db.Catalog.Entity.GetX(ctx, series.ID).Attrs["overview"] != "TVDB description" {
			t.Fatal("terms sweep removed user or TVDB data")
		}
		if issues, err := health.Run(ctx); err != nil || len(issues) != 1 || issues[0].Code != sources.CodeTMDbTermsPurged || issues[0].Args["count"] != 2 {
			t.Fatalf("terms health = %+v, %v", issues, err)
		}
		status.Store(http.StatusOK)
		at = at.Add(time.Minute)
		run(refresh.OutcomeApplied)
		if row = db.Catalog.Item.GetX(ctx, id); !strings.Contains(string(row.TmdbMetadata), "Invented description") {
			t.Fatal("full refresh did not restore purged movie data")
		}
		if runtime := db.Catalog.Item.GetX(ctx, id).RuntimeMin; runtime == nil || *runtime != 120 {
			t.Fatalf("refresh replaced a locally set runtime: %v", runtime)
		}
		if !db.Catalog.ItemSlot.GetX(ctx, itemSlot.ID).Monitored ||
			db.Catalog.CatalogFile.GetX(ctx, file.ID).Path != "My Movie/Untouched.mkv" {
			t.Fatal("refresh changed monitoring or library files")
		}
		status.Store(http.StatusNotFound)
		at = at.Add(time.Hour)
		run(refresh.OutcomeNotFound)
		missing, err := repo.MetadataDoc(ctx, "tmdb", "movie", "1")
		if err != nil || missing.Status != metadatadoc.StatusNotFound || !strings.Contains(string(missing.Doc), "Invented description") {
			t.Fatalf("missing record lost cached data: %+v, %v", missing, err)
		}
		if issues, err := health.Run(ctx); err != nil || len(issues) != 2 || issues[1].Code != sources.CodeTMDbMoviesMissing || issues[1].Args["count"] != 1 {
			t.Fatalf("not-found health = %+v, %v", issues, err)
		}
		if row := db.Catalog.Item.GetX(ctx, id); row.CatalogState != item.CatalogStateTombstoned {
			t.Fatalf("confirmed deletion left item %s", row.CatalogState)
		}
		if _, err := worker.RefreshMovie(ctx, id); !ent.IsNotFound(err) {
			t.Fatalf("refreshing a tombstone: %v", err)
		}
		if !db.Catalog.ItemSlot.GetX(ctx, itemSlot.ID).Monitored ||
			db.Catalog.CatalogFile.GetX(ctx, file.ID).Path != "My Movie/Untouched.mkv" {
			t.Fatal("tombstoning changed monitoring or library files")
		}

	})
}

func TestMovieRefreshFollowsAdoptionTitleAndYearOnceTheyMatchTMDb(t *testing.T) {
	eachMovieMetadataEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		at := time.Date(2031, 6, 1, 0, 0, 0, 0, time.UTC)
		clock := func() time.Time { return at }
		id := seedMovieMetadataLibrary(t, db, 1, at)
		const localTitle = "Operator's Movie"
		release := time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)
		owner := db.Catalog.Title.Query().Where(title.ItemIDEQ(id)).OnlyX(ctx)
		db.Catalog.Item.UpdateOneID(id).SetTitle(localTitle).SetCleanTitle(catalogrow.CleanTitle(localTitle)).
			SetReleaseAt(release).SetReleasePrecision(item.ReleasePrecisionYear).ExecX(ctx)
		db.Catalog.SlotDefinition.Create().SetID("adoption-slot").SetName("adoption slot").SetMediaKind(slotdefinition.MediaKindMovie).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("movie").SetDiscriminator("movie").ExecX(ctx)
		db.Catalog.Intent.Create().SetTitleID(owner.ID).SetItemID(id).SetTargetKey(fmt.Sprintf("i:%d", id)).
			SetSlotDefinitionID("adoption-slot").SetOrigin(intent.OriginDiskImport).SetStatus(intent.StatusApproved).ExecX(ctx)

		var fetches atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			body := movieFixture
			if fetches.Add(1) == 2 {
				body = strings.Replace(body, "Updated Movie", localTitle, 1)
				body = strings.Replace(body, "2005-05-02", "1999-05-02", 1)
			}
			fmt.Fprint(w, body)
		}))
		defer server.Close()
		worker := MetadataRefresh{Store: db, Source: testMovieTMDb(t, server.URL, clock), Now: clock}
		for i := range 3 {
			result, err := worker.RefreshMovie(ctx, id)
			if err != nil || result.Outcome != refresh.OutcomeApplied {
				t.Fatalf("refresh = %+v, %v", result, err)
			}
			row := db.Catalog.Item.GetX(ctx, id)
			name, date, precision := localTitle, release.Format(time.DateOnly), item.ReleasePrecisionYear
			switch i {
			case 1:
				date, precision = "1999-05-02", item.ReleasePrecisionDay
			case 2:
				name, date, precision = "Updated Movie", "2005-05-02", item.ReleasePrecisionDay
			}
			if row.Title != name || row.CleanTitle != catalogrow.CleanTitle(name) || row.ReleaseAt == nil ||
				row.ReleaseAt.Format(time.DateOnly) != date || row.ReleasePrecision != precision ||
				!strings.Contains(string(row.TmdbMetadata), "2005-05-12") {
				t.Fatalf("refresh %d: adopted movie = %+v, projection = %s", i+1, row, row.TmdbMetadata)
			}
			at = at.Add(time.Hour)
		}
	})
}

func testMovieTMDb(t *testing.T, url string, now func() time.Time) *tmdb.Client {
	t.Helper()
	client, err := tmdb.New(tmdb.Config{Origin: url, Now: now, RequestsPerSecond: 1000,
		Credentials: func(context.Context) (string, error) { return "invented", nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func seedMovieMetadataLibrary(t *testing.T, db *store.Store, count int, due time.Time) int64 {
	t.Helper()
	var first int64
	for offset := 0; offset < count; offset += 200 {
		err := db.Transact(t.Context(), func(tx *store.Tx) error {
			size := min(200, count-offset)
			rows := make([]*ent.ItemCreate, size)
			for i := range rows {
				rows[i] = tx.Catalog.Item.Create().SetKind(item.KindMovie).SetTitle("Old Movie").SetCleanTitle("old movie").SetSortKey(0)
			}
			saved, err := tx.Catalog.Item.CreateBulk(rows...).Save(t.Context())
			if err != nil {
				return err
			}
			if offset == 0 {
				first = saved[0].ID
			}
			titles := make([]*ent.TitleCreate, size)
			ids := make([]*ent.ExternalIDCreate, size)
			roots := make([]*ent.MetadataRefreshCreate, size)
			for i, row := range saved {
				ref := strconv.Itoa(offset + i + 1)
				titles[i] = tx.Catalog.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(row.ID)
				ids[i] = tx.Catalog.ExternalID.Create().SetItemID(row.ID).SetProvider("tmdb").SetNamespace("movie").SetValue(ref)
				roots[i] = tx.Catalog.MetadataRefresh.Create().SetRootSource("tmdb").SetRootKind("movie").SetRootID(ref).
					SetItemID(row.ID).SetPolicy(metadatarefresh.PolicyMovie).SetNextDueAt(due)
			}
			if err := tx.Catalog.Title.CreateBulk(titles...).Exec(t.Context()); err != nil {
				return err
			}
			if err := tx.Catalog.ExternalID.CreateBulk(ids...).Exec(t.Context()); err != nil {
				return err
			}
			return tx.Catalog.MetadataRefresh.CreateBulk(roots...).Exec(t.Context())
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return first
}
