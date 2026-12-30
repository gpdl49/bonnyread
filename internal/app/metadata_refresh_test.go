package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatarefresh"
)

// Adding a series stores its TMDb id and refresh root (MET-077, MET-102),
// the planner enqueues due roots once (MET-074), and the refresh worker
// writes the TMDb document cache (MET-063).
func TestMetadataRefreshPlannerAndWorker(t *testing.T) {
	checkPlatformEngines(t, checkMetadataRefreshPlannerAndWorker)
}

func checkMetadataRefreshPlannerAndWorker(t *testing.T, database store.DatabaseConfig) {
	var tmdbFetches, finds atomic.Int32
	var episodeMode atomic.Int32
	providers := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v4/login":
			fmt.Fprint(w, `{"data":{"token":"invented-token"}}`)
		case "/v4/series/101/extended", "/v4/series/102/extended":
			id := r.URL.Path[len("/v4/series/") : len("/v4/series/")+3]
			fmt.Fprintf(w, `{"data":{"id":%s,"name":"Invented Ferry %s","status":{"name":"Continuing"},
				"defaultSeasonType":1,"seasons":[{"id":%s1,"number":1,"type":{"id":1}}]}}`, id, id, id)
		case "/v4/series/101/episodes/default", "/v4/series/102/episodes/default":
			id := r.URL.Path[len("/v4/series/") : len("/v4/series/")+3]
			switch episodeMode.Load() {
			case 1:
				fmt.Fprintf(w, `{"data":{"series":{"id":%s},"episodes":[]}}`, id)
			case 2:
				w.WriteHeader(http.StatusBadGateway)
			default:
				fmt.Fprintf(w, `{"data":{"series":{"id":%s},"episodes":[{"id":%s2,"seriesId":%s,"name":"Ferry Pilot","seasonNumber":1,"number":1}]}}`, id, id, id)
			}
		case "/3/find/102":
			finds.Add(1)
			fmt.Fprint(w, `{"movie_results":[],"tv_results":[{"id":62,"name":"Invented Ferry"}]}`)
		case "/3/tv/51":
			if tmdbFetches.Add(1) == 1 { // resolution during the add
				fmt.Fprint(w, `{"id":51,"external_ids":{"tvdb_id":101}}`)
				return
			}
			w.Header().Set("ETag", `"invented"`)
			fmt.Fprint(w, `{"id":51,"overview":"Invented overview","external_ids":{"tvdb_id":101}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(providers.Close)
	h := openIdentityApp(t, func(cfg *Config) {
		cfg.Database = database
		cfg.TVDBOrigin, cfg.TMDbOrigin = providers.URL, providers.URL
	})
	f := &scopeFixture{identityHarness: h, owner: h.login()}
	for _, source := range []string{"tvdb", "tmdb"} {
		f.expect(f.call("PUT", "/api/v1/metadata/credentials/"+source+"/api-key", `{"secret":"fixture-only"}`, f.owner), 200, "")
	}
	ctx := t.Context()
	db := h.core.store
	added := map[string]gen.TVSeries{}
	for _, id := range []string{"tmdb:51", "tvdb:102"} {
		w := f.call("POST", "/api/v1/tv/series", fmt.Sprintf(`{"metadataId":%q}`, id), f.owner)
		f.expect(w, 200, "")
		added[id] = decode[gen.TVSeries](t, w)
	}
	tmdbIDs := map[string]string{}
	rows := db.Catalog.ExternalID.Query().Where(externalid.ProviderEQ("tmdb")).AllX(ctx)
	for _, row := range rows {
		tmdbIDs[strconv.FormatInt(*row.EntityID, 10)] = row.Namespace + ":" + row.Value
	}
	if tmdbIDs[added["tmdb:51"].Id] != "tv:51" || tmdbIDs[added["tvdb:102"].Id] != "tv:62" || finds.Load() != 1 {
		t.Fatalf("TMDb ids at ingest = %v (finds %d)", tmdbIDs, finds.Load())
	}
	roots := db.Catalog.MetadataRefresh.Query().AllX(ctx)
	if len(roots) != 2 {
		t.Fatalf("roots after ingest = %d", len(roots))
	}
	// Make both due; the planner enqueues each once.
	db.Catalog.MetadataRefresh.Update().SetNextDueAt(time.Now().Add(-time.Minute)).ExecX(ctx)
	for range 2 {
		if err := h.core.metadataRefreshJobs().Plan(ctx); err != nil {
			t.Fatal(err)
		}
	}
	jobs, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds(refresh.Args{}.Kind()))
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs.Jobs) != 2 {
		t.Fatalf("refresh jobs = %d, want 2", len(jobs.Jobs))
	}
	root := db.Catalog.MetadataRefresh.Query().Where(metadatarefresh.RootIDEQ("101")).OnlyX(ctx)
	if root.EnqueuedAt == nil {
		t.Fatal("claimed root has no enqueued_at")
	}
	result, err := h.core.metadataRefreshJobs().Run(ctx, root)
	if err != nil || result.Err != nil {
		t.Fatalf("refresh = %+v, %v", result, err)
	}
	doc, err := metadatarepo.New(db).MetadataDoc(ctx, "tmdb", "series", "51")
	if err != nil || doc.Etag == nil || *doc.Etag != `"invented"` || doc.HardExpiresAt == nil {
		t.Fatalf("TMDb document = %+v, %v", doc, err)
	}
	if after := db.Catalog.MetadataRefresh.GetX(ctx, root.ID); after.EnqueuedAt != nil || after.LastSuccessAt == nil ||
		after.TermsDeadline == nil {
		t.Fatalf("root after refresh = %+v", after)
	}
	episode, err := db.TVEpisodeByTVDBID(ctx, 1012)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []int32{1, 2} {
		episodeMode.Store(mode)
		active := db.Catalog.MetadataRefresh.GetX(ctx, root.ID)
		failed, err := h.core.metadataRefreshJobs().Run(ctx, active)
		if err != nil || failed.Outcome != refresh.OutcomeError {
			t.Fatalf("episode feed mode %d: %+v, %v", mode, failed, err)
		}
		current, err := db.TVEpisodeByTVDBID(ctx, 1012)
		if err != nil || current.ID != episode.ID || !current.UpdatedAt.Equal(episode.UpdatedAt) {
			t.Fatalf("episode feed mode %d changed the episode: %+v, %v", mode, current, err)
		}
	}

}
