package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexerdiscoveredrelease"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexersearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func openIndexerTestApp(t *testing.T) *App {
	t.Helper()
	return openTestApp(t, indexerTestConfig(t))
}

func openTestApp(t *testing.T, config Config) *App {
	t.Helper()
	app, err := Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	return app
}

func indexerTestConfig(t *testing.T) Config {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"download", "library"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	password := filepath.Join(root, "owner")
	if err := os.WriteFile(password, []byte("synthetic indexer test password"), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(nil)
	fixtureOrigin := &url.URL{Scheme: "http", Host: server.Listener.Addr().String()}
	server.Config.Handler = fixture.HTTP(fixtureOrigin, "synthetic-fixture-key")
	server.Start()
	t.Cleanup(server.Close)
	return Config{
		StateDir: filepath.Join(root, "state"), DownloadDir: filepath.Join(root, "download"), LibraryDir: filepath.Join(root, "library"),
		IndexerOrigin: server.URL, IndexerKey: "synthetic-fixture-key", NZBFastOrigin: "http://127.0.0.1:1",
		NZBFastKey: "synthetic-download-key", OwnerName: "test-owner", OwnerPasswordFile: password,
	}
}

const syntheticIndexerKey = "synthetic-managed-indexer-key"

func TestIndexerFanoutRSSAndAutomaticSearch(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the real River worker")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	app := openIndexerTestApp(t)
	slow := make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(slow) })
	var rssRequests, movieRequests, grabs, tmdbQueries atomic.Int32

	provider := func(torrent bool) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			if query.Get("apikey") != syntheticIndexerKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch query.Get("t") {
			case "caps":
				fmt.Fprint(w, `<caps><limits max="100"/><searching><movie-search available="yes" supportedParams="q,year,tmdbid"/></searching><categories><category id="2000" name="Movies"/></categories></caps>`)
			case "movie", "search":
				if query.Get("t") == "movie" {
					movieRequests.Add(1)
					if query.Get("tmdbid") == "987654321" {
						tmdbQueries.Add(1)
					}
					if torrent {
						select {
						case <-r.Context().Done():
							return
						case <-slow:
						}
					}
				} else {
					rssRequests.Add(1)
				}
				fmt.Fprintf(w, `<rss><channel><item><guid>same-guid</guid><title>Lantern.Harbor.2024.1080p.WEB-DL.H264-Managed</title><enclosure url="/api?t=get&amp;apikey=%s" length="1024"/><attr name="category" value="2000"/></item></channel></rss>`, syntheticIndexerKey)
			case "get":
				grabs.Add(1)
				fmt.Fprint(w, `<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb"><file><segments><segment>synthetic</segment></segments></file></nzb>`)
			default:
				w.WriteHeader(400)
			}
		}))
	}
	newznab, torznab := provider(false), provider(true)
	defer newznab.Close()
	defer torznab.Close()
	defer unblock.Do(func() { close(slow) })
	create := func(name, driver, base string, priority int) gen.Indexer {
		t.Helper()
		rss := true
		row, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: name, Driver: gen.IndexerDriver(driver),
			BaseUrl: base, EnableRss: &rss, Priority: &priority, ApiKey: nullable.NewNullableWithValue(syntheticIndexerKey),
			Limits: &gen.IndexerLimits{QueryWindow: "day", GrabWindow: "day", GrabLimit: 1}})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	first := create("Synthetic Newznab", "newznab", newznab.URL, 25)
	second := create("Synthetic Torznab", "torznab", torznab.URL, 1)
	for _, row := range []gen.Indexer{first, second} {
		got, _, err := app.TestIndexer(ctx, row.Id.String())
		if err != nil || got.Capabilities == nil || len(got.Capabilities.Modes["movie"]) != 3 {
			t.Fatalf("test connection: %+v %v", got.Capabilities, err)
		}
	}

	if err := app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = app.Stop(stop)
	}()
	// Operations run as the Owner's request principal (IAM-060).
	login, err := app.Login(ctx, "test-owner", "synthetic indexer test password")
	if err != nil {
		t.Fatal(err)
	}
	principal, err := app.Authenticate(ctx, access.CredentialSession, login.Token)
	if err != nil || !principal.Authenticated() {
		t.Fatalf("session=%+v, %v", principal, err)
	}
	ctx = httpapi.WithPrincipal(ctx, principal)
	execute := func(call httpapi.Call) httpapi.Reply {
		t.Helper()
		reply, err := app.Execute(ctx, call)
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	var monitored struct{ ID string }
	if err := json.Unmarshal(execute(httpapi.Call{Operation: "monitorMovie", MetadataID: "fixture:lantern-harbor"}).Body, &monitored); err != nil {
		t.Fatal(err)
	}
	var search struct{ SearchID string }
	if err := json.Unmarshal(execute(httpapi.Call{Operation: "createSearch", ItemID: monitored.ID}).Body, &search); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, ctx, func() bool {
		events, err := app.EventsAfter(ctx, 0, 500)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if event.Type == "search.indexer_completed" && bytes.Contains(event.Data, []byte(first.Id.String())) {
				return true
			}
		}
		return false
	})
	if count, _ := app.store.Catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(search.SearchID)).Count(ctx); count != 1 {
		t.Fatalf("persisted %d outcomes while the Torznab provider was held", count)
	}
	var releases struct{ Items []model.Release }
	if err := json.Unmarshal(execute(httpapi.Call{Operation: "listSearchResults", SearchID: search.SearchID, IndexerID: first.Id.String()}).Body, &releases); err != nil ||
		len(releases.Items) != 1 || !releases.Items[0].Accepted || releases.Items[0].Protocol != model.ProtocolUsenet {
		t.Fatalf("first provider results: %+v, %v", releases, err)
	}
	unblock.Do(func() { close(slow) })
	waitUntil(t, ctx, func() bool {
		row, err := app.store.Catalog.Search.Get(ctx, search.SearchID)
		return err == nil && row.State == "succeeded"
	})
	if err := json.Unmarshal(execute(httpapi.Call{Operation: "listSearchResults", SearchID: search.SearchID}).Body, &releases); err != nil ||
		len(releases.Items) != 2 || releases.Items[0].ID == releases.Items[1].ID {
		t.Fatalf("provider releases shared an identity: %+v, %v", releases, err)
	}
	// Accepted releases are ranked first (EVL-100); the rejected torrent
	// from the higher-priority Torznab provider follows.
	torrent := releases.Items[1]
	if !releases.Items[0].Accepted || releases.Items[0].Evaluation == nil || !strings.HasPrefix(torrent.ID, "managed:"+second.Id.String()) {
		t.Fatalf("accepted release was not ranked ahead of the rejected torrent: %+v", releases.Items)
	}
	assertTorrentVerdict(t, torrent)
	verifyTorrentGrabRejected(t, ctx, app, search.SearchID, second.Id.String(), torrent.ID)
	if grabs.Load() != 0 {
		t.Fatal("a torrent grab reached the upstream")
	}
	candidates, err := managed.ManagedSearchResults(ctx, app.store.Catalog, search.SearchID, first.Id.String())
	if err != nil || len(candidates) != 1 {
		t.Fatalf("managed release unavailable: %v", err)
	}
	record := &ent.Download{ReleaseID: candidates[0].ID, NzbURL: candidates[0].NZBURL}
	if _, err := app.managed.FetchIndexerNZB(ctx, record); err != nil {
		t.Fatal(err)
	}
	if _, err := app.managed.FetchIndexerNZB(ctx, record); err == nil || grabs.Load() != 1 {
		t.Fatalf("grab limit did not hold: attempts=%d error=%v", grabs.Load(), err)
	}

	dispatch := func(ids ...string) {
		t.Helper()
		for _, id := range ids {
			if err := app.store.Catalog.Schedule.UpdateOneID(managed.RSSScheduleKey(id)).
				SetNextRunAtMs(time.Now().Add(-time.Minute).UnixMilli()).Exec(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := app.schedules().Dispatch(ctx); err != nil {
			t.Fatal(err)
		}
	}
	dispatch(first.Id.String(), second.Id.String())
	waitUntil(t, ctx, func() bool {
		rows, err := app.store.Catalog.IndexerDiscoveredRelease.Query().All(ctx)
		return err == nil && len(rows) == 2 && len(rows[0].Verdicts) == 1 && len(rows[1].Verdicts) == 1
	})
	dispatch(first.Id.String())
	waitUntil(t, ctx, func() bool { return rssRequests.Load() >= 3 })
	discovered, err := app.store.Catalog.IndexerDiscoveredRelease.Query().
		Where(indexerdiscoveredrelease.IndexerIDEQ(first.Id.String())).Only(ctx)
	if err != nil || discovered.Release.Download != "" || len(discovered.Verdicts) != 1 {
		t.Fatalf("RSS record was duplicated or not redacted/evaluated: %v", err)
	}
	for _, verdict := range discovered.Verdicts {
		if !verdict.Accepted || verdict.Protocol != model.ProtocolUsenet {
			t.Fatalf("Newznab RSS release was not eligible: %+v", verdict)
		}
	}
	discovered, err = app.store.Catalog.IndexerDiscoveredRelease.Query().
		Where(indexerdiscoveredrelease.IndexerIDEQ(second.Id.String())).Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, verdict := range discovered.Verdicts {
		assertTorrentVerdict(t, verdict)
	}
	history, err := app.ListReleaseDecisions(ctx, monitored.ID, gen.ListReleaseDecisionsParams{})
	if err != nil {
		t.Fatal(err)
	}
	sources := map[gen.ReleaseDecisionSource]int{}
	for _, decision := range history.Items {
		sources[decision.Source]++
	}
	if sources["search"] != 2 || sources["rss"] != 2 {
		t.Fatalf("decision history lacks search or RSS evaluations: %v", sources)
	}
	// The earlier payload fetch consumed the Newznab limit. RSS must hold
	// its candidate, then grab it from that hold when the quota is raised.
	holds := func(tx *store.Tx) *ent.PendingGrabQuery {
		return tx.Catalog.PendingGrab.Query().Where(pendinggrab.IndexerIDEQ(first.Id.String()),
			pendinggrab.ReasonEQ(pendinggrab.ReasonGrabBudget))
	}
	if !app.store.Catalog.PendingGrab.Query().Where(pendinggrab.IndexerIDEQ(first.Id.String()),
		pendinggrab.ReasonEQ(pendinggrab.ReasonGrabBudget)).ExistX(ctx) || app.store.Catalog.Download.Query().ExistX(ctx) {
		t.Fatal("the exhausted indexer quota must hold the RSS release before download")
	}
	if err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := tx.Catalog.Indexer.UpdateOneID(first.Id.String()).
			SetLimits(model.Limits{GrabLimit: 2, GrabWindow: "day"}).Exec(ctx); err != nil {
			return err
		}
		return app.movieSearch().ResolveHolds(ctx, tx, holds(tx))
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, ctx, func() bool { return app.store.Catalog.Download.Query().ExistX(ctx) })

	// The backlog lane's search repeats the interactive queries; forget the
	// memo (ACQ-085) so that it fans out to the indexers again (DLD-110).
	app.managed.ResetQueryMemoForTest()
	if err := app.store.Transact(ctx, func(tx *store.Tx) error {
		slot, err := tx.Catalog.ItemSlot.Query().Only(ctx)
		if err != nil {
			return err
		}
		_, err = app.managed.QueueItemSearch(ctx, tx, slot.ItemID, searchintent.LaneBacklog, "missing", nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, ctx, func() bool { return movieRequests.Load() >= 4 })
	var outcomes []*ent.IndexerSearch
	waitUntil(t, ctx, func() bool {
		var err error
		outcomes, err = app.store.Catalog.IndexerSearch.Query().Where(indexersearch.SearchIDNEQ(search.SearchID)).All(ctx)
		return err == nil && len(outcomes) == 2 && outcomes[0].Outcome.Count == 1 && outcomes[1].Outcome.Count == 1
	})
	for _, outcome := range outcomes {
		if outcome.IndexerID == second.Id.String() {
			assertTorrentVerdict(t, outcome.Releases[0])
		}
	}
	automaticResults, err := managed.ManagedSearchResults(ctx, app.store.Catalog, outcomes[0].SearchID, "")
	if err != nil || len(automaticResults) != 2 || automaticResults[0].Protocol != model.ProtocolTorrent {
		t.Fatalf("automatic search results: %+v (%v)", automaticResults, err)
	}
	// The RSS hold resolved into a Newznab grab. The search sees its
	// InFlight download in the same slot.
	grabbed, err := app.store.Catalog.Download.Query().All(ctx)
	if err != nil || len(grabbed) != 1 || !strings.HasPrefix(grabbed[0].ReleaseID, "managed:"+first.Id.String()) {
		t.Fatalf("RSS automatic grab: %+v (%v)", grabbed, err)
	}
	usenet := automaticResults[1]
	if usenet.Protocol != model.ProtocolUsenet || usenet.Accepted || !slices.Contains(usenet.Reasons, "CutoffMet") {
		t.Fatalf("the Newznab result should meet the cutoff through the RSS grab: %+v", automaticResults)
	}
	if got := tmdbQueries.Load(); got != 4 {
		t.Fatalf("sent %d TMDb ID queries, want one per indexer in both search modes", got)
	}
}

func assertTorrentVerdict(t *testing.T, release model.Release) {
	t.Helper()
	if release.Protocol != model.ProtocolTorrent || release.Accepted ||
		!slices.Contains(release.Reasons, acquisition.TorrentClientUnavailable) || release.NZBURL != "" {
		t.Fatalf("torrent verdict should be unavailable: %+v", release)
	}
}

func verifyTorrentGrabRejected(t *testing.T, ctx context.Context, app *App, searchID, indexerID, resultID string) {
	t.Helper()
	// Simulate an old accepted row that has neither protocol metadata nor a
	// torrent reason. The transaction must still reject by the configured driver.
	row, err := app.store.Catalog.IndexerSearch.Query().Where(indexersearch.SearchIDEQ(searchID), indexersearch.IndexerIDEQ(indexerID)).Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := row.Update().SetReleases([]model.Release{{ID: resultID, Title: "Legacy accepted result", Accepted: true}}).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	handler, err := httpapi.New(app, "http://127.0.0.1:7979")
	if err != nil {
		t.Fatal(err)
	}
	login, err := app.Login(ctx, "test-owner", "synthetic indexer test password")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/searches/"+searchID+"/results/"+resultID+"/grab", nil)
	req.Header.Set("Origin", "http://127.0.0.1:7979")
	req.Header.Set("Idempotency-Key", uuid.NewString())
	req.AddCookie(&http.Cookie{Name: "__Host-br_session", Value: login.Token})
	reply := httptest.NewRecorder()
	handler.ServeHTTP(reply, req)
	var response gen.Problem
	if err := json.Unmarshal(reply.Body.Bytes(), &response); err != nil || reply.Code != http.StatusConflict || response.Code != "protocol_unsupported" {
		t.Fatalf("torrent grab response %d: %s (%v)", reply.Code, reply.Body, err)
	}
	if count, err := app.store.Catalog.Download.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("torrent grab created downloads: %d (%v)", count, err)
	}
	// An older queued Download must also exit before facet or quota accounting.
	if _, err := app.managed.FetchIndexerNZB(ctx, &ent.Download{ReleaseID: resultID}); !errors.Is(err, managed.ErrTorrentClientUnavailable) {
		t.Fatalf("older torrent download entered the NZB fetch path: %v", err)
	}
	state, err := managed.IndexerState(ctx, app.store.Catalog, indexerID)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := state.Facets["grab"]; exists {
		t.Fatal("the torrent attempt changed grab health")
	}
	var grabs int
	if err := app.store.State.DB.QueryRowContext(ctx,
		"SELECT count(*) FROM rate_limit_usage WHERE quota LIKE 'grab.%'").Scan(&grabs); err != nil || grabs != 0 {
		t.Fatalf("the torrent attempt consumed grab budget: %d (%v)", grabs, err)
	}
}

func TestIndexerBudgetAcrossConnectionsAndRestart(t *testing.T) {
	checkPlatformEngines(t, checkIndexerBudgetAcrossConnectionsAndRestart)
}

func checkIndexerBudgetAcrossConnectionsAndRestart(t *testing.T, database store.DatabaseConfig) {
	ctx := t.Context()
	dir := t.TempDir()
	db, err := store.OpenConfigured(ctx, dir, database, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	app := &App{store: db, auditTransact: identity.NewAuditTransaction(db, httpapi.AuditMetadata)}
	app.setupManagedIndexers()
	t.Cleanup(func() { _ = app.Close() })
	row, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Limiter fixture", Driver: "newznab",
		BaseUrl: "http://127.0.0.1:1", Limits: &gen.IndexerLimits{
			QueryLimit: 1, QueryWindow: "hour", GrabLimit: 1, GrabWindow: "day", MinIntervalSeconds: 2,
		}})
	if err != nil {
		t.Fatal(err)
	}
	config, err := db.Catalog.Indexer.Get(ctx, row.Id.String())
	if err != nil {
		t.Fatal(err)
	}
	peer := indexerCoordinationApp(openPlatformPeer(t, ctx, dir, database))
	type attempt struct {
		node *App
		slot time.Time
		err  error
	}
	before := time.Now()
	results := make(chan attempt, 2)
	start := make(chan struct{})
	for _, instance := range []*App{app, peer} {
		go func() {
			<-start
			slot, err := instance.managed.ReserveIndexerRequest(ctx, config, "interactive")
			results <- attempt{instance, slot, err}
		}()
	}
	close(start)
	var permitted []attempt
	var denied int
	for range 2 {
		outcome := <-results
		var limited *acquisition.RequestError
		switch {
		case outcome.err == nil:
			permitted = append(permitted, outcome)
		case errors.As(outcome.err, &limited) && limited.Class == "budget_denied" &&
			limited.RetryAt.After(before.Add(59*time.Minute)) && limited.RetryAt.Before(before.Add(62*time.Minute)):
			denied++
		default:
			t.Fatalf("unexpected shared quota outcome: %v", outcome.err)
		}
	}
	if len(permitted) != 1 || denied != 1 {
		t.Fatalf("allowed=%d denied=%d", len(permitted), denied)
	}
	// SQLite has one node and spaces requests in memory (PLT-132); PostgreSQL
	// shares the spacing with the other node.
	spaced := permitted[0].node
	if database.IsPostgres() {
		if spaced == app {
			spaced = peer
		} else {
			spaced = app
		}
	}
	slot, err := spaced.managed.ReserveIndexerRequest(ctx, config, "grab")
	if err != nil || slot.Sub(permitted[0].slot) < 2*time.Second {
		t.Fatalf("spacing slot=%s after %s, err=%v", slot, permitted[0].slot, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := store.OpenConfigured(ctx, dir, database, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	app.store = restarted
	app.setupManagedIndexers()
	for _, purpose := range []string{"interactive", "grab"} {
		_, err := app.managed.ReserveIndexerRequest(ctx, config, purpose)
		var limited *acquisition.RequestError
		if !errors.As(err, &limited) || limited.Class != "budget_denied" {
			t.Fatalf("%s budget reset after restart: %v", purpose, err)
		}
	}
	// Age the usage past the hour window.
	if _, err := restarted.State.DB.ExecContext(ctx, "UPDATE rate_limit_usage SET bucket_start = bucket_start - 7200"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.managed.ReserveIndexerRequest(ctx, config, "interactive"); err != nil {
		t.Fatalf("query window did not reset: %v", err)
	}
}

func TestIndexerHTTPCRUDAndSecret(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	handler, err := httpapi.New(app, "http://127.0.0.1:7979")
	if err != nil {
		t.Fatal(err)
	}
	login, err := app.Login(ctx, "test-owner", "synthetic indexer test password")
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string, headers map[string]string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1:7979"+path, strings.NewReader(body))
		req.Header.Set("Origin", "http://127.0.0.1:7979")
		req.AddCookie(&http.Cookie{Name: "__Host-br_session", Value: login.Token})
		if body != "" {
			contentType := "application/json"
			if method == http.MethodPatch {
				contentType = "application/merge-patch+json"
			}
			req.Header.Set("Content-Type", contentType)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status || strings.Contains(rec.Body.String(), syntheticIndexerKey) ||
			strings.Contains(rec.Body.String(), `"apiKey":`) {
			t.Fatalf("%s %s: status %d (wanted %d), response %s", method, path, rec.Code, status, rec.Body)
		}
		return rec
	}
	body := fmt.Sprintf(`{"name":"Private Newznab","driver":"newznab","baseUrl":"http://127.0.0.1:1","apiKey":%q}`, syntheticIndexerKey)
	created := call("POST", "/api/v1/indexers", body, nil, 201)
	path := created.Header().Get("Location")
	tag := created.Header().Get("ETag")
	if !strings.Contains(created.Body.String(), `"apiKeySet":true`) || tag == "" || !strings.HasPrefix(path, "/api/v1/indexers/") {
		t.Fatal("create did not return indexer metadata")
	}
	call("GET", path, "", map[string]string{"If-None-Match": tag}, 304)
	call("PATCH", path, `{"name":"Renamed indexer"}`, nil, 428)
	newTag := call("PATCH", path, `{"name":"Renamed indexer"}`, map[string]string{"If-Match": tag}, 200).Header().Get("ETag")
	if newTag == tag {
		t.Fatal("ETag did not advance")
	}
	stale := call("DELETE", path, "", map[string]string{"If-Match": tag}, 412)
	if stale.Header().Get("ETag") != newTag {
		t.Fatal("stale write did not report current ETag")
	}
	keyRetained, err := app.store.Catalog.Indexer.Query().Where(indexer.NameEQ("Renamed indexer")).Only(ctx)
	if err != nil || keyRetained.APIKey != syntheticIndexerKey {
		t.Fatal("omitting the key did not retain it")
	}
	cleared := call("PATCH", path, `{"apiKey":null}`, map[string]string{"If-Match": newTag}, 200)
	if !strings.Contains(cleared.Body.String(), `"apiKeySet":false`) {
		t.Fatal("null did not remove the key")
	}
	list := call("GET", "/api/v1/indexers?include=totalCount&limit=1", "", nil, 200)
	if !strings.Contains(list.Body.String(), `"totalCount":1`) {
		t.Fatal("list omitted the requested count")
	}
	call("GET", "/api/v1/indexers?cursor="+uuid.NewString(), "", nil, 400)
	call("DELETE", path, "", map[string]string{"If-Match": cleared.Header().Get("ETag")}, 204)
	call("GET", path, "", nil, 404)
}
