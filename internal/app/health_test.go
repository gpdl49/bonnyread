package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
)

const (
	healthTestPassword = "fixture testing password"
	indexerTestKey     = "fixture-indexer-key-for-health"
	nzbfastTestKey     = "fixture-downloader-key-for-health"
)

// openHealthApp opens an app whose NZBFast origin refuses connections.
func openHealthApp(t *testing.T) (*App, string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"downloads", "library"} {
		if err := os.Mkdir(filepath.Join(base, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, "owner"), []byte(healthTestPassword), 0o600); err != nil {
		t.Fatal(err)
	}
	core, err := Open(t.Context(), Config{
		StateDir: filepath.Join(base, "state"), DownloadDir: filepath.Join(base, "downloads"),
		LibraryDir: filepath.Join(base, "library"), IndexerOrigin: "http://127.0.0.1:1", IndexerKey: indexerTestKey,
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: nzbfastTestKey,
		OwnerName: "fixture-owner", OwnerPasswordFile: filepath.Join(base, "owner"), NodeID: "node-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Close() })
	session, err := core.Login(t.Context(), "fixture-owner", healthTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	return core, session.Token, base
}

func TestHealthAndMetricsEndToEnd(t *testing.T) {
	ctx := t.Context()
	core, token, base := openHealthApp(t)
	handler, err := httpapi.New(core, "https://bonnyread.example")
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string, authenticated bool) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if authenticated {
			r.AddCookie(&http.Cookie{Name: "__Host-br_session", Value: token})
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, path := range []string{"/metrics", "/metrics/cluster", "/api/v1/health"} {
		if w := get(path, false); w.Code != http.StatusUnauthorized {
			t.Fatalf("%s without a session: %d", path, w.Code)
		}
	}

	if err := os.RemoveAll(filepath.Join(base, "library")); err != nil {
		t.Fatal(err)
	}
	for _, id := range core.observability.health.CheckIDs() {
		if err := core.observability.health.RunCheck(ctx, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}

	w := get("/api/v1/health", true)
	var list gen.HealthIssueList
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != http.StatusOK {
		t.Fatalf("health list %d %s (%v)", w.Code, w.Body, err)
	}
	found := map[string]gen.HealthIssue{}
	for _, issue := range list.Issues {
		found[issue.Code] = issue
	}
	library, unreachable := found[health.CodeRootMissing], found[health.CodeClientUnreachable]
	if !strings.HasPrefix(library.Subject, "root_folder:") || library.NodeId == nil || *library.NodeId != "node-test" || library.Severity != gen.HealthError {
		t.Fatalf("library issue %+v in %s", library, w.Body)
	}
	if unreachable.CheckId != "download_client" || unreachable.NodeId != nil || unreachable.DocsUrl == nil {
		t.Fatalf("client issue %+v in %s", unreachable, w.Body)
	}
	marker := found[health.CodeRootUnavailable]
	if marker.CheckId != "library_root_markers" || marker.Subject != library.Subject ||
		marker.NodeId == nil || *marker.NodeId != "node-test" || marker.Args["reason"] != "root_unavailable" {
		t.Fatalf("root marker health issue %+v", marker)
	}

	cluster := get("/metrics/cluster", true).Body.String()
	for _, want := range []string{
		`bonnyread_health_issues{check="download_client",severity="error"} 1`,
		`bonnyread_health_issues{check="roots",severity="error"} 1`,
		`bonnyread_health_issues{check="library_root_markers",severity="error"} 1`,
		`bonnyread_health_issues{check="state",severity="error"} 0`,
		`bonnyread_jobs{queue="default",state="available"} 0`,
		"bonnyread_movies ",
	} {
		if !strings.Contains(cluster, want) {
			t.Errorf("cluster metrics lack %q:\n%s", want, cluster)
		}
	}
	process := get("/metrics", true).Body.String()
	if !strings.Contains(process, `bonnyread_http_requests_total{method="GET",route="/api/v1/health",status_class="2xx"}`) {
		t.Errorf("process metrics lack the health route:\n%.2000s", process)
	}
	for name, body := range map[string]string{"metrics": process, "cluster": cluster, "health": w.Body.String()} {
		for _, secret := range []string{token, indexerTestKey, nzbfastTestKey} {
			if strings.Contains(body, secret) {
				t.Errorf("%s response contains a secret", name)
			}
		}
	}

	events, err := core.store.Catalog.Event.Query().Where(event.Topic(health.EventTopic)).Order(event.ByID()).All(ctx)
	if err != nil || len(events) != 3 {
		t.Fatalf("health events %d (%v)", len(events), err)
	}
	if err := os.Mkdir(filepath.Join(base, "library"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := core.observability.health.RunCheck(ctx, "roots"); err != nil {
		t.Fatal(err)
	}
	streamed, err := core.EventsAfter(ctx, int64(events[len(events)-1].ID), 10)
	if err != nil || len(streamed) != 1 || streamed[0].Type != health.EventRestored || streamed[0].Topic != "health" {
		t.Fatalf("restored event %+v (%v)", streamed, err)
	}
}

// TestStartRunsHealthSchedules shows the periodic jobs run on start and the
// trigger watcher stops with the app.
func TestStartRunsHealthSchedules(t *testing.T) {
	core, _, _ := openHealthApp(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := core.Start(ctx); err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = core.Stop(context.Background())
		}
	}()
	for {
		list, err := core.ListHealthIssues(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(list.Issues) > 0 && list.Issues[0].Code == health.CodeClientUnreachable {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("scheduled checks did not run: %+v", list)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := core.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	stopped = true
	select {
	case <-core.observability.health.Done():
	default:
		t.Fatal("trigger watcher still running after Stop")
	}
}
