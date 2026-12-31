package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/oapi-codegen/nullable"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestTVSeasonSearchHTTP(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		t.Run("pack", func(t *testing.T) { checkTVSeasonSearchHTTP(t, database, true) })
		t.Run("multi_episode", func(t *testing.T) {
			if database.IsPostgres() {
				database = store.PostgreSQL(storetest.PostgresDSN(t))
			}
			checkTVSeasonSearchHTTP(t, database, false)
		})
	})
}

func checkTVSeasonSearchHTTP(t *testing.T, database store.DatabaseConfig, fullSeason bool) {
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
			t.Fatal(err)
		}
	})
	h.rotatePeers = true
	f := &scopeFixture{identityHarness: h, owner: h.login()}
	ctx := t.Context()
	app := h.core
	db := app.store.Catalog
	group := func(name, root string) string {
		t.Helper()
		w := f.call("POST", "/api/v1/library-groups", fmt.Sprintf(`{"name":%q,"rootFolderIds":[%q]}`, name, root), f.owner)
		f.expect(w, http.StatusCreated, "")
		return decode[struct{ ID string }](t, w).ID
	}
	tvGroup := group("TV", tv.MonitoringRootID)
	movieRoot, err := libraryroots.DefaultMovieRoot(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	movieGroup := group("Movies", movieRoot.ID)
	scoped := func(name, role, kind, groupID string) (string, *http.Cookie) {
		return f.scopedUser(name, fmt.Sprintf(`{"role":%q,"kinds":[%q],"libraryGroupIds":[%q]}`, role, kind, groupID))
	}
	memberID, member := scoped("season-operator", "member", "tv", tvGroup)
	_, wrongGroup := scoped("season-other-library", "member", "tv", movieGroup)
	_, wrongKind := scoped("season-other-kind", "member", "movie", tvGroup)
	_, viewer := scoped("season-viewer", "viewer", "tv", tvGroup)

	web := httptest.NewServer(h.handler)
	t.Cleanup(web.Close)
	request := func(method, path, key string, cookie *http.Cookie, status int, code string) *httptest.ResponseRecorder {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, web.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", identityOrigin)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		res, err := web.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		w := httptest.NewRecorder()
		w.WriteHeader(res.StatusCode)
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		if _, err := io.Copy(w, res.Body); err != nil {
			t.Fatal(err)
		}
		f.expect(w, status, code)
		return w
	}

	aired := "2021-01-03"
	episode := func(id int64, number int) model.TVCatalogEpisode {
		return model.TVCatalogEpisode{TVDBID: id, Title: "Episode", Number: number, AirDate: &aired}
	}
	series, _, err := tvcatalog.IngestTVSeries(ctx, app.store, model.TVCatalogSeries{
		TVDBID: 101, Title: "Quiet Harbor", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
		Seasons: []model.TVCatalogSeason{
			{TVDBID: 201, Number: 1, Episodes: []model.TVCatalogEpisode{episode(301, 1), episode(302, 2)}},
			{TVDBID: 202, Number: 2, Episodes: []model.TVCatalogEpisode{episode(303, 1)}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	seriesPath := fmt.Sprintf("/api/v1/tv/series/%d", series.ID)
	seasons := decode[gen.TVSeriesDetails](t, request("GET", seriesPath, "", f.owner, 200, "")).Seasons
	search := seriesPath + "/seasons/" + seasons[0].Id + "/searches"
	otherSeason := seriesPath + "/seasons/" + seasons[1].Id + "/searches"
	request("POST", search, "", member, 400, "validation_failed")
	request("POST", search, "anonymous", nil, 401, "unauthenticated")
	request("POST", search, "viewer", viewer, 403, "forbidden")
	request("POST", search, "missing-placement", f.owner, 409, "conflict")
	request("POST", "/api/v1/tv/series/999999/seasons/"+seasons[0].Id+"/searches", "unrelated", member, 404, "not_found")
	request("POST", seriesPath+"/seasons/001/searches", "malformed", member, 400, "validation_failed")
	for _, e := range seasons[0].Episodes {
		f.expect(f.call("PUT", seriesPath+"/episodes/"+e.Id+"/monitoring", `{"monitored":true}`, f.owner), 200, "")
		id, err := tv.ParseCatalogID(e.Id)
		if err != nil {
			t.Fatal(err)
		}
		db.Item.UpdateOneID(id).SetRuntimeMin(42).SaveX(ctx)
	}
	placement := db.TitleSlot.Query().OnlyX(ctx)
	db.ItemSlot.Update().Where(itemslot.TitleSlotIDEQ(placement.ID)).SetSearchHold(true).ExecX(ctx)
	otherID, err := tv.ParseCatalogID(seasons[1].Episodes[0].Id)
	if err != nil {
		t.Fatal(err)
	}
	otherSlot := db.ItemSlot.Create().SetItemID(otherID).SetTitleSlotID(placement.ID).
		SetSlotDefinitionID(placement.SlotDefinitionID).SetSearchHold(true).SaveX(ctx)
	db.QualityProfile.UpdateOneID(placement.QualityProfileID).SetItems([]model.QualityProfileItem{
		{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
	}).SetCutoff("WEBDL-1080p").SaveX(ctx)
	db.Title.UpdateOneID(placement.TitleID).SetSeriesType(title.SeriesTypeDaily).SaveX(ctx)
	request("POST", search, "daily", member, 409, "conflict")
	if db.ItemSlot.Query().Where(itemslot.MonitoredEQ(true), itemslot.SearchHoldEQ(true)).CountX(ctx) != 2 {
		t.Fatal("a refused season search cleared a hold")
	}
	db.Title.UpdateOneID(placement.TitleID).SetSeriesType(title.SeriesTypeStandard).SetUseSceneNumbering(true).SaveX(ctx)
	request("POST", search, "scene-numbering", member, 409, "conflict")
	db.Title.UpdateOneID(placement.TitleID).SetUseSceneNumbering(false).SaveX(ctx)

	var queries atomic.Int32
	payload := "S01"
	if !fullSeason {
		payload = "S01E01E02"
	}
	const downloadSecret = "fixture-download-token-must-not-leak"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch q.Get("t") {
		case "caps":
			fmt.Fprint(w, `<caps><limits max="100"/><searching><tv-search available="yes" supportedParams="tvdbid,season"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
		case "tvsearch":
			queries.Add(1)
			if q.Get("apikey") != syntheticIndexerKey || q.Get("tvdbid") != "101" || q.Get("season") != "1" ||
				q.Has("ep") || q.Get("cat") != "5000" || strings.HasPrefix(r.URL.Path, "/limited") {
				t.Error("indexer received an unexpected or over-budget season query")
			}
			fmt.Fprintf(w, `<rss><channel>
			  <item><guid>pack</guid><title>Quiet.Harbor.%s.1080p.WEB-DL.H264-Test</title><enclosure url="/api?t=get&amp;id=%s" length="1000000"/><attr name="category" value="5000"/></item>
			  <item><guid>single</guid><title>Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Test</title><enclosure url="/api?t=get&amp;id=%s" length="1000000"/><attr name="category" value="5000"/></item>
			  <item><guid>wrong</guid><title>Quiet.Harbor.S02.1080p.WEB-DL.H264-Test</title><enclosure url="/api?t=get&amp;id=%s" length="1000000"/><attr name="category" value="5000"/></item>
			<item><guid>unsafe</guid><title>Quiet.Harbor.S01E02.1080p.WEB-DL.H264-Test</title><enclosure url="/api?t=get&amp;token=%s" length="1000000"/><attr name="category" value="5000"/></item>
			</channel></rss>`, payload, downloadSecret, downloadSecret, downloadSecret, downloadSecret)
		default:
			t.Errorf("unexpected indexer action %q", q.Get("t"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(upstream.Close)
	configure := func(path, name string, limit int) string {
		t.Helper()
		row, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: name, Driver: gen.IndexerDriver("newznab"),
			BaseUrl: upstream.URL + path, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey),
			EnableAutoSearch: new(false), Limits: &gen.IndexerLimits{QueryLimit: limit, QueryWindow: "day", GrabWindow: "day", MinIntervalSeconds: 1}})
		if err != nil {
			t.Fatal(err)
		}
		return row.Id.String()
	}
	mainIndexer := configure("", "Synthetic season TV", 0)
	budgetIndexer := configure("/limited", "Synthetic limited TV", 1)

	const key = "season-search-key"
	for _, denied := range []*http.Cookie{wrongGroup, wrongKind} {
		request("POST", search, key, denied, 404, "not_found")
	}
	first := request("POST", search, key, member, 202, "")
	if db.ItemSlot.Query().Where(itemslot.MonitoredEQ(true), itemslot.SearchHoldEQ(true)).ExistX(ctx) {
		t.Fatal("manual season search left a hold on a monitored episode")
	}
	if !db.ItemSlot.GetX(ctx, otherSlot.ID).SearchHold {
		t.Fatal("manual season search cleared the hold in another season")
	}
	queued := decode[gen.TVSeasonSearchJob](t, first)
	poll := first.Header().Get("Location")
	if queued.State != "queued" || queued.Result != nil || poll != "/api/v1/tv/season-searches/"+queued.Id {
		t.Fatalf("unexpected acceptance %s %s", poll, first.Body)
	}
	replay := request("POST", search, key, member, 202, "")
	if replay.Header().Get("Idempotent-Replayed") != "true" || decode[gen.TVSeasonSearchJob](t, replay) != queued || replay.Header().Get("Location") != poll {
		t.Fatalf("unexpected replay %v %s", replay.Header(), replay.Body)
	}
	dedupe := request("POST", search, "independent-key", member, 202, "")
	if decode[gen.TVSeasonSearchJob](t, dedupe).Id != queued.Id {
		t.Fatalf("duplicate job accepted: %s", dedupe.Body)
	}
	request("POST", otherSeason, key, member, 422, "idempotency_key_reused")
	request("POST", otherSeason, "unmonitored-season", member, 409, "conflict")
	for _, denied := range []*http.Cookie{wrongGroup, wrongKind, f.owner} {
		request("GET", poll, "", denied, 404, "not_found")
	}
	request("GET", "/api/v1/jobs/"+queued.Id, "", f.owner, 404, "not_found")
	request("GET", poll, "", viewer, 403, "forbidden")
	request("GET", poll, "", nil, 401, "unauthenticated")

	// A different principal can submit the same key, but loses job access
	// before a worker starts when their library group assignment is revoked.
	revokedID, revoked := scoped("season-revoked", "member", "tv", tvGroup)
	revokedJob := request("POST", search, key, revoked, 202, "")
	revokedPoll := revokedJob.Header().Get("Location")
	if revokedPoll == poll {
		t.Fatal("different requesters shared a job")
	}
	assignment := f.assignments(revokedID)[0]
	f.assign(revokedID, fmt.Sprintf(`{"role":"member","kinds":["tv"],"libraryGroupIds":[%q]}`, movieGroup), f.owner)
	f.expect(f.call("DELETE", "/api/v1/users/"+revokedID+"/role-assignments/"+assignment.ID, "", f.owner), 204, "")
	jobs, err := app.store.Queue.JobList(ctx, river.NewJobListParams().Queues(workflow.TVSeasonSearchQueue))
	if err != nil || len(jobs.Jobs) != 2 || queries.Load() != 0 {
		t.Fatalf("jobs before worker: %v, %v, queries=%d", jobs, err, queries.Load())
	}
	if err := app.store.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := app.store.Queue.StopAndCancel(stop); err != nil {
			t.Error(err)
		}
	}()

	var result gen.TVSeasonSearchJob
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		w := request("GET", poll, "", member, 200, "")
		if strings.Contains(w.Body.String(), downloadSecret) || strings.Contains(w.Body.String(), syntheticIndexerKey) ||
			strings.Contains(w.Body.String(), "t=get") || strings.Contains(w.Body.String(), upstream.URL) {
			t.Fatal("season search response exposed download or indexer credentials")
		}
		result = decode[gen.TVSeasonSearchJob](t, w)
		if result.State != "queued" && result.State != "running" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if result.State != "succeeded" || result.Result == nil || len(result.Result.Indexers) != 2 {
		t.Fatalf("unexpected completed job %+v", result)
	}
	for _, report := range result.Result.Indexers {
		switch report.IndexerId.String() {
		case mainIndexer:
			if report.Outcome != "ok" || report.Count != 4 || len(report.Candidates) != 4 {
				t.Fatalf("unexpected indexer result %+v", report)
			}
			pack, single, wrong, unsafe := report.Candidates[0], report.Candidates[1], report.Candidates[2], report.Candidates[3]
			if !pack.Selected || pack.FullSeason != fullSeason || !slices.Equal(pack.Gain, []int{1, 2}) || pack.Rank == nil ||
				single.Selected || !single.Fallback || len(single.Findings) == 0 || wrong.Verdict != "reject" ||
				unsafe.Verdict != "reject" || !slices.ContainsFunc(unsafe.Findings, func(finding gen.EvaluationFinding) bool {
				return finding.Code == "untrusted_nzb_origin"
			}) {
				t.Fatalf("unexpected candidate recommendations %+v", report.Candidates)
			}
		case budgetIndexer:
			if report.Outcome != "budget_denied" || report.RetryAt == nil || len(report.Candidates) != 0 {
				t.Fatalf("unexpected budget outcome %+v", report)
			}
		default:
			t.Fatalf("unexpected indexer %s", report.IndexerId)
		}
	}
	id, _ := strconv.ParseInt(queued.Id, 10, 64)
	stored, err := app.store.Queue.JobGet(ctx, id)
	if err != nil || !json.Valid(stored.Output()) || strings.Contains(string(stored.Output()), downloadSecret) ||
		strings.Contains(string(stored.Output()), syntheticIndexerKey) {
		t.Fatal("missing or unsafe stored job output", err)
	}
	revokedJobID := decode[gen.TVSeasonSearchJob](t, revokedJob).Id
	revokedIDNum, _ := strconv.ParseInt(revokedJobID, 10, 64)
	var revokedState string
	for time.Now().Before(deadline) {
		job, err := app.store.Queue.JobGet(ctx, revokedIDNum)
		if err != nil {
			t.Fatal(err)
		}
		revokedState = workflow.JobState(job.State)
		if revokedState == "cancelled" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if revokedState != "cancelled" || queries.Load() != 1 {
		t.Fatalf("revoked job state=%s, total season queries=%d", revokedState, queries.Load())
	}
	if db.TVSearch.Query().CountX(ctx) != 0 || db.IndexerSearch.Query().CountX(ctx) != 1 || db.Download.Query().CountX(ctx) != 0 ||
		db.PendingGrab.Query().CountX(ctx) != 0 || db.ItemSlot.Query().Where(itemslot.MonitoredEQ(true)).CountX(ctx) != 2 {
		t.Fatal("season search did not keep exactly one private source, or changed acquisition state")
	}

	checkTVPackPreparation(t, f, stored, memberID, tvGroup, mainIndexer, member)

	if _, err := app.store.State.DB.ExecContext(ctx, store.Bind(app.store.IsPostgres(),
		"UPDATE river_job SET created_at = ? WHERE id = ?"), time.Now().UTC().Add(-2*time.Hour), id); err != nil {
		t.Fatal(err)
	}
	request("GET", poll, "", member, 422, "search_expired")
	request("GET", poll, "", f.owner, 404, "not_found")
}
