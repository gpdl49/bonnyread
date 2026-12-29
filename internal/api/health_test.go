package api

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

// observedBackend adds health and cluster metrics. Its session principal
// holds grants, so tests can withhold or grant exactly one permission.
type observedBackend struct {
	*fakeBackend
	mu      sync.Mutex
	grants  []string
	issues  gen.HealthIssueList
	cluster []*dto.MetricFamily
}

func (b *observedBackend) Authenticate(ctx context.Context, kind access.CredentialKind, token string) (access.Principal, error) {
	principal, err := b.fakeBackend.Authenticate(ctx, kind, token)
	if err != nil || !principal.Authenticated() {
		return principal, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	principal.Grants = slices.Clone(b.grants)
	return principal, nil
}

func (b *observedBackend) setGrants(grants ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.grants = grants
}

func (b *observedBackend) ListHealthIssues(context.Context) (gen.HealthIssueList, error) {
	return b.issues, nil
}

func (b *observedBackend) ClusterMetrics(context.Context) ([]*dto.MetricFamily, error) {
	return b.cluster, nil
}

func newObserved() *observedBackend {
	return &observedBackend{grants: []string{"*"}, fakeBackend: &fakeBackend{execute: func(_ context.Context, call Call) (Reply, error) {
		return Reply{Status: 200, Body: json.RawMessage(`{"items":[],"nextCursor":null}`)}, nil
	}}}
}

func TestMetricsAndHealthRequirePermission(t *testing.T) {
	for _, tc := range []struct{ path, permission string }{
		{"/metrics", "metrics:read"},
		{"/metrics/cluster", "metrics:read"},
		{"/api/v1/health", "system:read:health"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			b := newObserved()
			h := handlerFor(t, b)
			anonymous := request("GET", tc.path, "")
			anonymous.Header.Del("Cookie")
			checkProblem(t, serve(h, anonymous), 401, "unauthenticated")
			stale := request("GET", tc.path, "")
			stale.Header.Del("Cookie")
			stale.AddCookie(&http.Cookie{Name: sessionCookie, Value: "expired"})
			checkProblem(t, serve(h, stale), 401, "unauthenticated")

			// Every other read permission, but not this operation's.
			b.setGrants("library:read", "system:read:jobs", "activity:read", "audit:read")
			if tc.permission == "metrics:read" {
				b.setGrants("library:read", "system:read:health", "activity:read")
			}
			checkProblem(t, serve(h, request("GET", tc.path, "")), 403, "forbidden")
			b.setGrants(tc.permission)
			w := serve(h, request("GET", tc.path, ""))
			if w.Code != 200 {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if strings.HasPrefix(tc.path, "/metrics") && w.Header().Get("Content-Type") != metrics.ContentType {
				t.Fatalf("content type %q", w.Header().Get("Content-Type"))
			}
		})
	}
}

func TestListHealth(t *testing.T) {
	b := newObserved()
	h := handlerFor(t, b)
	w := serve(h, request("GET", "/api/v1/health", ""))
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"issues":[]}` {
		t.Fatalf("empty list: %d %s", w.Code, w.Body)
	}
	node := "node-a"
	seen := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	b.issues = gen.HealthIssueList{Issues: []gen.HealthIssue{{
		Id: "3", CheckId: "roots", Code: "platform.root_missing", Severity: gen.HealthError, Subject: "library",
		NodeId: &node, Args: map[string]any{"root": "library"}, FirstSeen: seen, LastSeen: seen,
	}}}
	w = serve(h, request("GET", "/api/v1/health", ""))
	var body gen.HealthIssueList
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Issues) != 1 ||
		body.Issues[0].Code != "platform.root_missing" || body.Issues[0].Args["root"] != "library" {
		t.Fatalf("list: %d %s (%v)", w.Code, w.Body, err)
	}
}

func TestMetricsUseRouteTemplatesAndHideSecrets(t *testing.T) {
	const secret = "configured-indexer-secret-value"
	metrics.Secrets.Add(secret)
	b := newObserved()
	b.cluster = clusterFamilies(t, secret, "brk_abc_123secret")
	h := handlerFor(t, b)
	b.execute = func(_ context.Context, call Call) (Reply, error) {
		return Reply{Status: 200, Body: json.RawMessage(`{"items":[],"nextCursor":null}`)}, nil
	}
	results := request("GET", "/api/v1/searches/"+searchID+"/results", "")
	results.Header.Set("Authorization", "Bearer brk_abc_123secret")
	serve(h, results)
	serve(h, request("GET", "/api/v1/jobs/"+secret, ""))
	missing := request("GET", "/api/v1/no-such-route/"+secret, "")
	serve(h, missing)

	scrape := serve(h, request("GET", "/metrics", "")).Body.String()
	cluster := serve(h, request("GET", "/metrics/cluster", "")).Body.String()
	if !strings.Contains(scrape, `route="/api/v1/searches/{searchId}/results"`) ||
		!strings.Contains(scrape, `route="/api/v1/jobs/{jobId}"`) {
		t.Fatalf("route templates missing:\n%s", grepLines(scrape, "bonnyread_http_requests_total"))
	}
	for name, body := range map[string]string{"metrics": scrape, "cluster": cluster} {
		for _, leaked := range []string{searchID, secret, "session-token", "brk_abc", "no-such-route", sessionCookie} {
			if strings.Contains(body, leaked) {
				t.Errorf("%s exposition contains %q", name, leaked)
			}
		}
	}
	if !strings.Contains(cluster, `bonnyread_test_gauge{label="[REDACTED]"`) {
		t.Fatalf("cluster label not scrubbed:\n%s", cluster)
	}
}

func clusterFamilies(t *testing.T, values ...string) []*dto.MetricFamily {
	t.Helper()
	registry := prometheus.NewRegistry()
	gauge := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "bonnyread_test_gauge", Help: "Help " + values[0]}, []string{"label"})
	registry.MustRegister(gauge)
	for _, value := range values {
		gauge.WithLabelValues(value).Set(1)
	}
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	return families
}

func grepLines(body, prefix string) string {
	var out []string
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, prefix) {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

func TestEventStreamDeliversHealthEvents(t *testing.T) {
	b := &fakeBackend{events: []Event{
		{ID: 4, Topic: "health", Type: "health.failed", Data: json.RawMessage(`{"type":"health.failed","id":"1","checkId":"roots","code":"platform.root_missing","severity":"error","subject":"library"}`)},
		{ID: 5, Topic: "health", Type: "health.restored", Data: json.RawMessage(`{"type":"health.restored","id":"1","checkId":"roots","code":"platform.root_missing","severity":"error","subject":"library"}`)},
	}}
	seen := streamEventTypes(t, b, "/api/v1/events?topics=health", 2)
	if !slices.Equal(seen, []string{"health.failed", "health.restored"}) {
		t.Fatalf("events %v", seen)
	}
}

func streamEventTypes(t *testing.T, b Backend, path string, want int) []string {
	t.Helper()
	h, err := newHandler(b, testOrigin, 10*time.Millisecond, 75*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+path, nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session-token"})
	r.Header.Set("Last-Event-ID", "3")
	resp, err := ts.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	var seen []string
	for len(seen) < want {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended after %v: %v", seen, err)
		}
		if strings.HasPrefix(line, "event: ") {
			seen = append(seen, strings.TrimSpace(strings.TrimPrefix(line, "event: ")))
		}
	}
	return seen
}

// principal.changed reaches only the affected user's stream, which then ends
// (IAM-016, API-062).
func TestEventStreamScopesPrincipalChanged(t *testing.T) {
	b := &fakeBackend{events: []Event{
		{ID: 4, Topic: "system", Type: "principal.changed", Data: json.RawMessage(`{"type":"principal.changed","userId":"someone-else","principalVersion":2}`)},
		{ID: 5, Topic: "health", Type: "health.failed", Data: json.RawMessage(`{"type":"health.failed","id":"1","checkId":"roots","code":"platform.root_missing","severity":"error","subject":"library"}`)},
		{ID: 6, Topic: "system", Type: "principal.changed", Data: json.RawMessage(`{"type":"principal.changed","userId":"owner","principalVersion":3}`)},
		{ID: 7, Topic: "health", Type: "health.restored", Data: json.RawMessage(`{"type":"health.restored","id":"1","checkId":"roots","code":"platform.root_missing","severity":"error","subject":"library"}`)},
	}}
	h, err := newHandler(b, testOrigin, 10*time.Millisecond, 75*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/v1/events", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session-token"})
	r.Header.Set("Last-Event-ID", "3")
	resp, err := ts.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("stream did not end after principal.changed: %v", err)
	}
	events := grepLines(string(body), "event: ")
	if events != "event: health.failed\nevent: principal.changed" || strings.Contains(string(body), "someone-else") {
		t.Fatalf("stream %q", body)
	}
}

// plugin.changed reaches administrators' streams (PLT-152).
func TestEventStreamDeliversPluginChanged(t *testing.T) {
	b := &fakeBackend{events: []Event{
		{ID: 4, Topic: "plugins", Type: "plugin.changed", Permission: "system:manage",
			Data: json.RawMessage(`{"type":"plugin.changed","id":"7d3c1c1e-1b40-4a8e-9d6c-3c3b8f0e9a11","pluginId":"example.guest","version":"1.0.0","action":"enabled"}`)},
	}}
	seen := streamEventTypes(t, b, "/api/v1/events?topics=plugins", 1)
	if !slices.Equal(seen, []string{"plugin.changed"}) {
		t.Fatalf("events %v", seen)
	}
}
