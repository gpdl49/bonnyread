package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

const (
	tvFlowNZB     = `<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file><segments><segment>synthetic-episode</segment></segments></file></nzb>`
	tvFlowRelease = "Quiet.Harbor.S01E01.1080p.WEB-DL.H264-Test"
)

// tvFlowServices fakes TheTVDB, a Newznab indexer and NZBFast over HTTP.
type tvFlowServices struct {
	t         *testing.T
	downloads string
	payload   []byte
	added     chan struct{} // the client accepted the add and holds its reply

	mu        sync.Mutex
	fetches   int
	submitted [][]byte
	marker    string
}

func (s *tvFlowServices) serveTVDB(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v4/login":
		fmt.Fprint(w, `{"status":"success","data":{"token":"synthetic.tvdb.session"}}`)
	case "/v4/series/101/extended":
		fmt.Fprint(w, `{"status":"success","data":{"id":101,"name":"Quiet Harbor","year":"2021","firstAired":"2021-01-03","airsTime":"20:00",
			"originalCountry":"usa","originalLanguage":"eng","defaultSeasonType":1,"seasons":[{"id":201,"number":1,"type":{"id":1,"type":"official"}}]}}`)
	case "/v4/series/101/episodes/default":
		fmt.Fprint(w, `{"status":"success","data":{"series":{"id":101},"episodes":[
			{"id":301,"seriesId":101,"name":"Pilot","seasonNumber":1,"number":1,"aired":"2021-01-03","runtime":42}]}}`)
	default:
		http.NotFound(w, r)
	}
}

func (s *tvFlowServices) serveIndexer(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Query().Get("t") {
	case "caps":
		fmt.Fprint(w, `<caps><limits max="100"/><searching><tv-search available="yes" supportedParams="q,tvdbid,season,ep"/></searching><categories><category id="5000" name="TV"/></categories></caps>`)
	case "tvsearch":
		fmt.Fprintf(w, `<rss><channel><item><guid>pilot</guid><title>%s</title><enclosure url="/api?t=get&amp;id=pilot&amp;apikey=%s" length="480000000"/><attr name="category" value="5000"/></item></channel></rss>`,
			tvFlowRelease, syntheticIndexerKey)
	case "get":
		s.mu.Lock()
		s.fetches++
		s.mu.Unlock()
		fmt.Fprint(w, tvFlowNZB)
	default:
		s.t.Errorf("unexpected indexer request %q", r.URL.Query().Get("t"))
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (s *tvFlowServices) serveNZBFast(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	marker := s.marker
	s.mu.Unlock()
	storage := filepath.Join(s.downloads, nzbfast.TVCategory, marker)
	if r.URL.Query().Get("name") == "delete" {
		fmt.Fprint(w, `{"status":true}`)
		return
	}
	switch r.URL.Query().Get("mode") {
	case "version":
		fmt.Fprint(w, `{"nzbfast":"1.11.0"}`)
	case "get_config":
		fmt.Fprint(w, tvNZBFastConfig(s.downloads, nzbfast.TVCategory))
	case "queue":
		fmt.Fprint(w, `{"queue":{"slots":[],"noofslots":0,"noofslots_total":0}}`)
	case "history":
		if marker == "" {
			fmt.Fprint(w, `{"history":{"slots":[],"noofslots":0}}`)
			return
		}
		fmt.Fprint(w, tvNZBFastHistory(marker, storage))
	case "addfile":
		s.accept(r)
		// The add took effect. Its reply never arrives.
		select {
		case <-r.Context().Done():
		case <-time.After(20 * time.Second):
			s.t.Error("the worker kept waiting for a lost reply")
		}
	default:
		s.t.Errorf("unexpected NZBFast request %q", r.URL.Query().Get("mode"))
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (s *tvFlowServices) accept(r *http.Request) {
	file, _, err := r.FormFile("nzbfile")
	if err != nil {
		s.t.Errorf("read the submitted NZB: %v", err)
		return
	}
	defer file.Close()
	nzb, err := io.ReadAll(file)
	marker := r.URL.Query().Get("nzbname")
	storage := filepath.Join(s.downloads, nzbfast.TVCategory, marker)
	if err == nil {
		err = os.MkdirAll(storage, 0700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(storage, tvFlowRelease+".mkv"), s.payload, 0600)
	}
	if err != nil || r.URL.Query().Get("cat") != nzbfast.TVCategory {
		s.t.Errorf("submission in category %q: %v", r.URL.Query().Get("cat"), err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.submitted, s.marker = append(s.submitted, nzb), marker
	if len(s.submitted) == 1 {
		close(s.added)
	}
}

// stoppedPlacement publishes the file and then never returns to the worker.
type stoppedPlacement struct {
	mediaRoots
	published chan struct{}
}

func (roots stoppedPlacement) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	transfer, err := roots.mediaRoots.Commit(ctx, effect)
	if err != nil {
		return transfer, err
	}
	close(roots.published)
	<-ctx.Done()
	return transfer, ctx.Err()
}

// TestTVEpisodeWorkflow drives one episode through the public API, from
// metadata to the library. The process restarts after the client accepted the
// NZB but before its reply, and again after the file was published but before
// it was recorded.
func TestTVEpisodeWorkflow(t *testing.T) {
	checkPlatformEngines(t, checkTVEpisodeWorkflow)
}

func checkTVEpisodeWorkflow(t *testing.T, database store.DatabaseConfig) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	services := &tvFlowServices{t: t, added: make(chan struct{}), payload: bytes.Repeat([]byte("synthetic episode \x00\xff\n"), 20_000)}
	serve := func(handler http.HandlerFunc) string {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		return server.URL
	}
	indexerURL := serve(services.serveIndexer)
	var library string
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		library = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		config.TVLibraryDir = library
		if err := os.Mkdir(library, 0700); err != nil {
			t.Fatal(err)
		}
		services.downloads = config.DownloadDir
		config.TVDBOrigin, config.NZBFastOrigin = serve(services.serveTVDB), serve(services.serveNZBFast)
	})
	running := false
	start := func() {
		t.Helper()
		if err := h.core.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		running = true
	}
	stop := func() {
		if !running {
			return
		}
		running = false
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := h.core.Stop(shutdown); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(stop)
	await := func(signal <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-signal:
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", what)
		}
	}
	h.rotatePeers = true
	f := &scopeFixture{identityHarness: h, owner: h.login()}
	start()

	// Add and monitor the episode, then search for it.
	f.expect(f.call(http.MethodPut, "/api/v1/metadata/credentials/tvdb/api-key", `{"secret":"synthetic-tvdb-key"}`, f.owner), http.StatusOK, "")
	added := f.call(http.MethodPost, "/api/v1/tv/series", `{"metadataId":"tvdb:101"}`, f.owner)
	f.expect(added, http.StatusOK, "")
	seriesPath := "/api/v1/tv/series/" + decode[struct{ ID string }](t, added).ID
	episodePath := seriesPath + "/episodes/" + decode[gen.TVSeriesDetails](t, f.call(http.MethodGet, seriesPath, "", f.owner)).Seasons[0].Episodes[0].Id
	f.expect(f.call(http.MethodPut, episodePath+"/monitoring", `{"monitored":true}`, f.owner), http.StatusOK, "")
	coverage := func() gen.TVEpisodeCoverage {
		t.Helper()
		details := decode[gen.TVSeriesDetails](t, f.call(http.MethodGet, seriesPath, "", f.owner))
		return valueOf(details.Seasons[0].Episodes[0].Coverage)
	}
	wanted := func() int {
		t.Helper()
		return len(decode[gen.TVWantedPage](t, f.call(http.MethodGet, "/api/v1/tv/wanted", "", f.owner)).Items)
	}
	if wanted() != 1 || coverage() != "none" {
		t.Fatal("the monitored episode is not wanted")
	}
	f.expect(f.call(http.MethodPost, "/api/v1/indexers", fmt.Sprintf(`{"name":"Synthetic TV","driver":"newznab","baseUrl":%q,"apiKey":%q}`,
		indexerURL, syntheticIndexerKey), f.owner), http.StatusCreated, "")
	search := f.call(http.MethodPost, episodePath+"/searches", "", f.owner)
	f.expect(search, http.StatusAccepted, "")
	resultsPath := "/api/v1/tv/searches/" + decode[gen.SearchAccepted](t, search).SearchId.String() + "/results"
	var results gen.TVSearchResults
	waitUntil(t, ctx, func() bool {
		results = decode[gen.TVSearchResults](t, f.call(http.MethodGet, resultsPath, "", f.owner))
		return valueOf(results.State) == "succeeded"
	})
	if len(results.Items) != 1 || !results.Items[0].Accepted {
		t.Fatalf("unexpected search results %+v", results.Items)
	}

	// Stop while the add response is outstanding.
	grabPath := resultsPath + "/" + results.Items[0].Id + "/grab"
	grab := f.call(http.MethodPost, grabPath, "", f.owner, "Idempotency-Key", "tv-workflow-grab")
	f.expect(grab, http.StatusAccepted, "")
	jobPath := grab.Header().Get("Location")
	id := decode[gen.Job](t, grab).Target.Id
	await(services.added, "the submission")
	stop()
	row := h.core.store.Catalog.Download.GetX(ctx, id)
	if !row.AddIntent || row.Phase != download.PhaseSubmitting || row.ClientID != "" {
		t.Fatalf("interrupted submission = %s/%s, client %q", row.Phase, row.Detail, row.ClientID)
	}

	// Observation recovers the download. Stop again once its file is published.
	h.reopen()
	published := make(chan struct{})
	h.core.files = stoppedPlacement{mediaRoots: h.core.files, published: published}
	start()
	replay := f.call(http.MethodPost, grabPath, "", f.owner, "Idempotency-Key", "tv-workflow-grab")
	f.expect(replay, http.StatusAccepted, "")
	if replay.Header().Get("Idempotent-Replayed") != "true" || replay.Header().Get("Location") != jobPath {
		t.Fatalf("grab replay changed: %v", replay.Header())
	}
	again := f.call(http.MethodPost, grabPath, "", f.owner)
	f.expect(again, http.StatusAccepted, "")
	if again.Header().Get("Location") != jobPath {
		t.Fatalf("a repeated grab started job %s, want %s", again.Header().Get("Location"), jobPath)
	}
	await(published, "placement")
	stop()
	row = h.core.store.Catalog.Download.GetX(ctx, id)
	if row.Phase != download.PhaseImporting || row.LibraryPath == "" {
		t.Fatalf("interrupted import = %s/%s", row.Phase, row.Detail)
	}
	if count := h.core.store.Catalog.CatalogFile.Query().CountX(ctx); count != 0 {
		t.Fatalf("%d files were recorded before the import completed", count)
	}
	destination := filepath.Join(library, filepath.FromSlash(row.LibraryPath))
	before, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}

	h.reopen()
	start()
	catalog := h.core.store.Catalog
	waitUntil(t, ctx, func() bool { return catalog.Download.GetX(ctx, id).Phase == download.PhaseImported })

	services.mu.Lock()
	if len(services.submitted) != 1 || string(services.submitted[0]) != tvFlowNZB || services.fetches != 1 || services.marker != id {
		t.Errorf("%d submissions and %d NZB fetches, want one of each with the indexer's bytes", len(services.submitted), services.fetches)
	}
	services.mu.Unlock()
	after, err := os.Stat(destination)
	if err != nil || !os.SameFile(before, after) {
		t.Errorf("recovery replaced the published file: %v", err)
	}
	if content, err := os.ReadFile(destination); err != nil || !bytes.Equal(content, services.payload) {
		t.Errorf("the library file differs from the payload: %d bytes, %v", len(content), err)
	}
	if stages, err := filepath.Glob(filepath.Join(filepath.Dir(destination), ".bonnyread-import-*")); err != nil || len(stages) != 0 {
		t.Errorf("staging files remain: %v, %v", stages, err)
	}
	link := catalog.CatalogFileLink.Query().WithFile().WithItemSlot().OnlyX(ctx)
	if file := link.Edges.File; file.Path != row.LibraryPath || file.RootFolderID != tv.MonitoringRootID || file.SizeBytes != int64(len(services.payload)) ||
		link.ItemSlotID != tvDownloadSlotID(t, catalog, row.ID) || link.Edges.ItemSlot.Coverage != itemslot.CoverageComplete || catalog.CatalogFile.Query().CountX(ctx) != 1 {
		t.Errorf("unexpected file link %+v to %+v", link, file)
	}
	if movies, files := catalog.Download.Query().Where(downloadrow.NotTVDownload()).CountX(ctx), len(testMovieFiles(t, f.core.store, 0)); movies != 0 || files != 0 {
		t.Errorf("the TV workflow wrote %d movie downloads and %d movie files", movies, files)
	}

	// The API reports the finished import.
	downloads := decode[gen.TVDownloads](t, f.call(http.MethodGet, "/api/v1/tv/downloads", "", f.owner))
	if len(downloads.Items) != 1 || downloads.Items[0].Id.String() != id || downloads.Items[0].Phase != gen.TVDownloadPhase(download.PhaseImported) {
		t.Errorf("unexpected TV downloads %+v", downloads.Items)
	}
	if wanted() != 0 || coverage() != "complete" {
		t.Errorf("the imported episode is still wanted or has coverage %q", coverage())
	}
	f.expect(f.call(http.MethodGet, jobPath, "", f.owner), http.StatusOK, "")
	checkTVFlowVisibility(t, f, id)
}

// checkTVFlowVisibility reads every job and event of the download as users
// inside and outside its scope.
func checkTVFlowVisibility(t *testing.T, f *scopeFixture, id string) {
	t.Helper()
	ctx := t.Context()
	_, tv := f.scopedUser("tv-flow-manager", `{"role":"manager","kinds":["tv"]}`)
	_, movies := f.scopedUser("movie-flow-manager", `{"role":"manager","kinds":["movie"]}`)
	principal := func(cookie *http.Cookie) access.Principal {
		p, err := f.core.Authenticate(ctx, access.CredentialSession, cookie.Value)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// The source release and NZBFast removal follow the import.
	waitUntil(t, ctx, func() bool {
		unfinished, err := f.core.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).States(
			rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStatePending))
		return err == nil && len(unfinished.Jobs) == 0
	})
	jobs, err := f.core.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).First(1000))
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, job := range jobs.Jobs {
		var args workflow.Args
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			t.Fatal(err)
		}
		if job.Queue != workQueue(args) || job.State != rivertype.JobStateCompleted {
			t.Errorf("%s job ended as %s in queue %q", args.Action, job.State, job.Queue)
		}
		if args.Target != id {
			continue
		}
		actions = append(actions, args.Action)
		path := fmt.Sprintf("/api/v1/jobs/%d", job.ID)
		visible := f.call(http.MethodGet, path, "", tv)
		f.expect(visible, http.StatusOK, "")
		if body := decode[gen.Job](t, visible); body.Type != args.Action || body.Target.Type != "tv_download" || body.Target.Id != id {
			t.Errorf("unexpected job body %+v", body)
		}
		// A manager's system:read:jobs grant includes jobs across library groups.
		f.expect(f.call(http.MethodGet, path, "", movies), http.StatusOK, "")
	}
	for _, action := range []string{workflow.TVSubmitAction, workflow.TVImportAction} {
		if count := len(slices.DeleteFunc(slices.Clone(actions), func(seen string) bool { return seen != action })); count != 1 {
			t.Errorf("%d %s jobs ran, want 1 in %v", count, action, actions)
		}
	}

	events := f.core.store.Catalog.Event.Query().Where(event.TopicEQ("activity")).Order(event.ByID()).AllX(ctx)
	version := f.core.store.Catalog.Download.GetX(ctx, id).Version
	if int64(len(events)) != version || !strings.Contains(string(events[0].Data), `"created"`) {
		t.Errorf("%d events describe %d versions of the download", len(events), version)
	}
	for _, row := range events {
		change := httpapi.Event{ID: int64(row.ID), Type: row.Type, Topic: row.Topic, Data: row.Data}
		if seen, err := f.core.EventVisible(ctx, principal(tv), change); err != nil || !seen {
			t.Errorf("a TV user cannot see %s: %v", row.Data, err)
		}
		if seen, err := f.core.EventVisible(ctx, principal(movies), change); err != nil || seen {
			t.Errorf("a movie user can see %s: %v", row.Data, err)
		}
	}
}
