package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/metrics"
)

// observedBackend adds the authoriser, health and cluster metrics.
type observedBackend struct {
	*fakeBackend
	deny    bool
	mu      sync.Mutex
	granted []string
	issues  gen.HealthIssueList
	cluster []*dto.MetricFamily
}

func (b *observedBackend) Authorize(_ context.Context, credential Credential, permission string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if credential.Kind != CredentialSession || credential.Value != "session-token" {
		return &Problem{Status: 401, Code: "unauthenticated", Detail: "bad credential"}
	}
	b.granted = append(b.granted, permission)
	if b.deny {
		return &Problem{Status: 403, Code: "forbidden", Detail: "denied"}
	}
	return nil
}

func (b *observedBackend) permissions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.granted)
}

func (b *observedBackend) ListHealthIssues(context.Context) (gen.HealthIssueList, error) {
	return b.issues, nil
}

func (b *observedBackend) ClusterMetrics(context.Context) ([]*dto.MetricFamily, error) {
	return b.cluster, nil
}

func newObserved() *observedBackend {
	return &observedBackend{fakeBackend: &fakeBackend{execute: func(_ context.Context, call Call) (Reply, error) {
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
			if got := b.permissions(); len(got) != 0 {
				t.Fatalf("authoriser ran before authentication: %v", got)
			}

			b.deny = true
			checkProblem(t, serve(h, request("GET", tc.path, "")), 403, "forbidden")
			b.deny = false
			w := serve(h, request("GET", tc.path, ""))
			if w.Code != 200 {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if got := b.permissions(); len(got) != 2 || got[0] != tc.permission || got[1] != tc.permission {
				t.Fatalf("permissions checked %v, want %q", got, tc.permission)
			}
			if strings.HasPrefix(tc.path, "/metrics") && w.Header().Get("Content-Type") != metrics.ContentType {
				t.Fatalf("content type %q", w.Header().Get("Content-Type"))
			}
		})
	}
}

func TestEveryOperationIsAuthorizedWithItsContractPermission(t *testing.T) {
	b := newObserved()
	b.deny = true
	h := handlerFor(t, b)
	executed := false
	b.execute = func(context.Context, Call) (Reply, error) {
		executed = true
		return Reply{}, nil
	}
	checkProblem(t, serve(h, request("GET", "/api/v1/items", "")), 403, "forbidden")
	checkProblem(t, serve(h, request("GET", "/api/v1/jobs/7", "")), 403, "forbidden")
	if executed {
		t.Fatal("handler ran after authorisation denied")
	}
	if got := b.permissions(); !slices.Equal(got, []string{"library:read", "system:read:jobs"}) {
		t.Fatalf("permissions %v", got)
	}
	if w := serve(h, request("GET", "/livez", "")); w.Code != 204 {
		t.Fatalf("public operation status %d", w.Code)
	}
	if got := b.permissions(); len(got) != 2 {
		t.Fatalf("public operation consulted the authoriser: %v", got)
	}
}

func TestBackendWithoutAuthorizerTreatsSessionsAsOwner(t *testing.T) {
	h := handlerFor(t, &fakeBackend{})
	w := serve(h, request("GET", "/metrics", ""))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "go_goroutines") {
		t.Fatalf("status %d: %.200s", w.Code, w.Body)
	}
	checkProblem(t, serve(h, request("GET", "/api/v1/health", "")), 501, "not_implemented")
	checkProblem(t, serve(h, request("GET", "/metrics/cluster", "")), 501, "not_implemented")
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
	h, err := newHandler(b, testOrigin, 10*time.Millisecond, 75*time.Millisecond)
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
