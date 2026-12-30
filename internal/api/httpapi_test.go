package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/platform/logging"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
)

const testOrigin = "https://bonnyread.example"
const searchID = "123e4567-e89b-12d3-a456-426614174000"

type fakeBackend struct {
	execute  func(context.Context, Call) (Reply, error)
	login    func(context.Context, string, string) (identity.LoginSession, error)
	logout   func(context.Context, string) error
	readyErr error
	mu       sync.Mutex
	events   []Event
	revoked  atomic.Bool
}

func (b *fakeBackend) Authenticate(_ context.Context, kind access.CredentialKind, token string) (access.Principal, error) {
	if kind != access.CredentialSession || token != "session-token" || b.revoked.Load() {
		return access.Principal{}, nil
	}
	return access.Principal{UserID: "owner", Username: "owner", Kind: "human", Role: "owner", Grants: []string{"*"},
		CredentialKind: access.CredentialSession, CredentialID: "session"}, nil
}

func (b *fakeBackend) LoginTOTP(context.Context, string, string, string) (identity.LoginSession, error) {
	return identity.LoginSession{}, &Problem{Status: 401, Code: "invalid_credentials", Detail: "invalid"}
}

func (b *fakeBackend) Login(ctx context.Context, user, password string) (identity.LoginSession, error) {
	return b.login(ctx, user, password)
}

func (b *fakeBackend) Logout(ctx context.Context, token string) error {
	if b.logout != nil {
		return b.logout(ctx, token)
	}
	b.revoked.Store(true)
	return nil
}

func (b *fakeBackend) Execute(ctx context.Context, call Call) (Reply, error) {
	return b.execute(ctx, call)
}
func (b *fakeBackend) Ready(context.Context) error { return b.readyErr }

func (b *fakeBackend) EventBounds(context.Context) (int64, int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.events) == 0 {
		return 0, 0, nil
	}
	return b.events[0].ID, b.events[len(b.events)-1].ID, nil
}

func (b *fakeBackend) EventsAfter(_ context.Context, cursor int64, limit int) ([]Event, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var batch []Event
	for _, event := range b.events {
		if event.ID > cursor && len(batch) < limit {
			batch = append(batch, event)
		}
	}
	return batch, nil
}

func handlerFor(t *testing.T, b Backend) http.Handler {
	t.Helper()
	h, err := New(b, testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func request(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session-token"})
	if method == http.MethodPost {
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/json")
	}
	return r
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func checkProblem(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var problem struct {
		Type, Title, Code, Detail, Instance string
		Status                              int
	}
	if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil {
		t.Fatalf("status %d, invalid problem body %s: %v", w.Code, w.Body, err)
	}
	id := w.Header().Get("X-Request-Id")
	if w.Code != status || w.Header().Get("Content-Type") != "application/problem+json" ||
		problem.Status != status || problem.Code != code || id == "" || problem.Instance != id ||
		problem.Type != "https://bonnyread.dev/problems/"+code || problem.Detail == "" || problem.Title == "" {
		t.Fatalf("status %d, headers %v, body %s, expected %d %q", w.Code, w.Header(), w.Body, status, code)
	}
}

func TestRequestValidation(t *testing.T) {
	h := handlerFor(t, &fakeBackend{})
	for _, tc := range []struct {
		name, method, path, body, key, contentType string
		status                                     int
	}{
		{"invalid limit", "GET", "/api/v1/items?limit=501", "", "", "", 400},
		{"empty limit", "GET", "/api/v1/items?limit=", "", "", "", 400},
		{"empty cursor", "GET", "/api/v1/items?cursor=", "", "", "", 400},
		{"missing TV search query", "GET", "/api/v1/metadata/tv/search", "", "", "", 400},
		{"long TV search query", "GET", "/api/v1/metadata/tv/search?q=" + strings.Repeat("x", 201), "", "", "", 400},
		{"noncanonical TV ID", "POST", "/api/v1/tv/series", `{"metadataId":"tmdb:001"}`, "", "application/json", 400},
		{"unsupported TV ID source", "POST", "/api/v1/tv/series", `{"metadataId":"imdb:1"}`, "", "application/json", 400},
		{"invalid UUID", "GET", "/api/v1/searches/bad/results", "", "", "", 400},
		{"missing password", "POST", "/api/v1/auth/login", `{"username":"owner"}`, "", "application/json", 400},
		{"duplicate limit", "GET", "/api/v1/items?limit=2&limit=3", "", "", "", 400},
		{"trailing value", "POST", "/api/v1/items", `{"metadataId":"a"}{}`, "", "application/json", 400},
		{"unknown field", "POST", "/api/v1/items", `{"metadataId":"a","extra":true}`, "", "application/json", 400},
		{"invalid field", "POST", "/api/v1/items", `{"metadataId":""}`, "", "application/json; charset=utf-8", 400},
		{"wrong media type", "POST", "/api/v1/items", `{"metadataId":"a"}`, "", "application/vnd.custom+json", 400},
		{"no media type", "POST", "/api/v1/items", `{"metadataId":"a"}`, "", "", 400},
		{"no idempotency key", "POST", "/api/v1/searches", `{"itemId":"a"}`, "", "application/json", 400},
		{"long idempotency key", "POST", "/api/v1/searches", `{"itemId":"a"}`, strings.Repeat("x", 256), "application/json", 400},
		{"body forbidden", "POST", "/api/v1/library/reindex", `{}`, "x", "application/json", 400},
		{"oversized", "POST", "/api/v1/auth/login", strings.Repeat("x", maxBody+1), "", "application/json", 413},
		{"invalid event id", "GET", "/api/v1/events", "", "", "", 400},
		{"overflow event id", "GET", "/api/v1/events", "", "", "", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := request(tc.method, tc.path, tc.body)
			r.Header.Set("Content-Type", tc.contentType)
			if tc.key != "" {
				r.Header.Set("Idempotency-Key", tc.key)
			}
			switch tc.name {
			case "invalid event id":
				r.Header.Set("Last-Event-ID", "-2")
			case "overflow event id":
				r.Header.Set("Last-Event-ID", "9223372036854775808")
			}
			checkProblem(t, serve(h, r), tc.status, "validation_failed")
		})
	}
}

func TestAuthenticationAndOrigin(t *testing.T) {
	b := &fakeBackend{readyErr: errors.New("private database error")}
	h := handlerFor(t, b)
	if _, err := New(b, "https://bonnyread.example/api"); err == nil {
		t.Fatal("New accepted an origin with a path")
	}
	for _, path := range []string{"/api/v1/items", "/api/v1/events", "/api/v1/openapi.json", "/api/v1/%69tems"} {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer ignored")
		checkProblem(t, serve(h, r), 401, "unauthenticated")
	}
	for _, peer := range []string{"127.0.0.1:50000", "[::1]:50000", "192.0.2.1:50000"} {
		r := httptest.NewRequest("GET", "/api/v1/items", nil)
		r.RemoteAddr = peer
		r.Header.Set("Remote-User", "owner")
		r.Header.Set("Remote-Groups", "owners")
		r.Header.Set("X-Forwarded-For", "127.0.0.1")
		checkProblem(t, serve(h, r), 401, "unauthenticated")
	}
	r := request("GET", "/api/v1/items", "")
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "other"})
	checkProblem(t, serve(h, r), 401, "unauthenticated")
	for _, headers := range []struct{ origin, fetch string }{
		{"", ""}, {"https://other.example", ""}, {"null", "same-origin"},
		{"https://other.example", "same-origin"}, {testOrigin, "same-site"},
	} {
		for _, path := range []string{"/api/v1/items", "/api/v1/auth/login", "/api/v1/auth/logout"} {
			r := request("POST", path, `{}`)
			r.Host = "other.example"
			r.Header.Del("Origin")
			if headers.origin != "" {
				r.Header.Set("Origin", headers.origin)
			}
			if headers.fetch != "" {
				r.Header.Set("Sec-Fetch-Site", headers.fetch)
			}
			r.Header.Set("X-Forwarded-Host", "other.example")
			checkProblem(t, serve(h, r), 403, "csrf_rejected")
		}
	}
	r = request("POST", "/api/v1/items", `{}`)
	r.Header.Del("Origin")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	checkProblem(t, serve(h, r), 400, "validation_failed")
	w := serve(h, httptest.NewRequest("GET", "/livez", nil))
	if w.Code != 204 || w.Body.Len() != 0 || w.Header().Get("X-Request-Id") == "" {
		t.Fatalf("liveness: %d %v %s", w.Code, w.Header(), w.Body)
	}
	checkProblem(t, serve(h, httptest.NewRequest("GET", "/readyz", nil)), 503, "internal_error")
	checkProblem(t, serve(h, request("GET", "/api/v1/missing", "")), 404, "not_found")
	checkProblem(t, serve(h, request("POST", "/api/v1/activity", "")), 405, "validation_failed")
	w = serve(h, request("GET", "/api/v1/openapi.json", ""))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"openapi":"3.1.0"`) ||
		!strings.Contains(w.Body.String(), `"operationId":"createSearch"`) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("OpenAPI: %d %v", w.Code, w.Header())
	}
}

func TestQueryCredentialsRejectedAcrossHTTPEntryPoints(t *testing.T) {
	h := handlerFor(t, newObserved())
	for _, path := range []string{"/api/v1/meta", "/api/v1/items", "/api/v1/events", "/api/v1/openapi.json", "/metrics", "/metrics/cluster"} {
		t.Run(path, func(t *testing.T) {
			for _, query := range []string{
				"apikey=fixture-secret", "%61pi_key=fixture-secret", "tOkEn=fixture-secret", "access_token=fixture-secret",
				"cursor=%62rd_fixture-secret", "topics=harmless&topics=brk_fixture-secret", "%62rk_fixture-secret=ignored",
			} {
				// A valid cookie cannot override the query rejection.
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				r := request("GET", path+"?"+query, "").WithContext(ctx)
				w := serve(h, r)
				cancel()
				checkProblem(t, w, 400, "query_credential_rejected")
				if strings.Contains(w.Body.String(), "fixture-secret") {
					t.Fatal("response included a query credential")
				}
			}
		})
	}
}

// TestLoginAndThrottle checks the session cookie and that a backend's
// Throttled error (the database-backed IAM-058 limiter) becomes 429
// login_throttled with Retry-After, while failures leak nothing.
func TestLoginAndThrottle(t *testing.T) {
	var attempts int
	h := handlerFor(t, &fakeBackend{login: func(_ context.Context, user, password string) (identity.LoginSession, error) {
		attempts++
		if attempts > 30 {
			return identity.LoginSession{}, Throttled(1500 * time.Millisecond)
		}
		if user != "owner" || password != "correct" {
			return identity.LoginSession{}, &Problem{Status: 401, Code: "invalid_credentials", Detail: "private login detail"}
		}
		return identity.LoginSession{Token: "session-token", ExpiresAt: time.Now().Add(time.Hour)}, nil
	}})
	login := func(password string) *httptest.ResponseRecorder {
		r := request("POST", "/api/v1/auth/login", `{"username":"owner","password":"`+password+`"}`)
		r.Header.Del("Cookie")
		r.Header.Set("Origin", "https://BONNYREAD.example:443")
		return serve(h, r)
	}
	w := login("correct")
	cookies := w.Result().Cookies()
	if w.Code != 204 || len(cookies) != 1 {
		t.Fatalf("login response: %d %s", w.Code, w.Body)
	}
	c := cookies[0]
	if c.Name != sessionCookie || c.Value != "session-token" || !c.HttpOnly || !c.Secure ||
		c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" || !c.Expires.After(time.Now()) ||
		w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("incorrect cookie attributes or cache policy")
	}
	for i := 0; i < 29; i++ {
		w := login("incorrect")
		checkProblem(t, w, 401, "invalid_credentials")
		if w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), "private login detail") {
			t.Fatal("failed login leaked cookie or backend detail")
		}
	}
	w = login("correct")
	checkProblem(t, w, 429, "login_throttled")
	if attempts != 31 || w.Header().Get("Retry-After") != "2" || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("throttled response: %d %v", attempts, w.Header())
	}
}

func TestGeneratedOperations(t *testing.T) {
	for _, tc := range []struct {
		method, path, body string
		want               Call
		status             int
		job                bool
	}{
		{"GET", "/api/v1/meta", "", Call{Operation: "getMeta"}, 200, false},
		{"GET", "/api/v1/items", "", Call{Operation: "listItems", Limit: 50}, 200, false},
		{"POST", "/api/v1/items", `{"metadataId":"movie"}`, Call{Operation: "monitorMovie", MetadataID: "movie"}, 201, false},
		{"POST", "/api/v1/searches", `{"itemId":"movie"}`, Call{Operation: "createSearch", ItemID: "movie", IdempotencyKey: "search"}, 202, false},
		{"GET", "/api/v1/searches/" + searchID + "/results?cursor=next&limit=4&indexerId=idx", "", Call{Operation: "listSearchResults", SearchID: searchID, IndexerID: "idx", Cursor: "next", Limit: 4}, 200, false},
		{"POST", "/api/v1/searches/" + searchID + "/results/one%2Ftwo/grab", "", Call{Operation: "grabRelease", SearchID: searchID, ResultID: "one/two", IdempotencyKey: "grab"}, 202, true},
		{"POST", "/api/v1/library/reindex", "", Call{Operation: "reindexLibrary", IdempotencyKey: "reindex"}, 202, true},
		{"GET", "/api/v1/jobs/job", "", Call{Operation: "getJob", JobID: "job"}, 200, false},
		{"GET", "/api/v1/activity?cursor=next", "", Call{Operation: "listDownloads", Limit: 50, Cursor: "next"}, 200, false},
	} {
		t.Run(tc.want.Operation, func(t *testing.T) {
			reply := Reply{Status: tc.status, Body: json.RawMessage(`{"extendable":true}`), Replayed: tc.want.IdempotencyKey != ""}
			if tc.job {
				reply.Location = "/api/v1/jobs/job"
			}
			h := handlerFor(t, &fakeBackend{execute: func(ctx context.Context, got Call) (Reply, error) {
				if (len(got.RequestHash) == 64) != (tc.want.IdempotencyKey != "") || logging.RequestID(ctx) == "" {
					t.Fatalf("unexpected hash or missing request ID: %+v", got)
				}
				got.RequestHash = ""
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("got %+v, want %+v", got, tc.want)
				}
				return reply, nil
			}})
			r := request(tc.method, tc.path, tc.body)
			if tc.want.Operation == "getMeta" {
				r.Header.Del("Cookie")
			}
			if tc.want.IdempotencyKey != "" {
				r.Header.Set("Idempotency-Key", tc.want.IdempotencyKey)
			}
			w := serve(h, r)
			if w.Code != tc.status || w.Body.String() != string(reply.Body) ||
				w.Header().Get("Location") != reply.Location || (w.Header().Get("Idempotent-Replayed") == "true") != reply.Replayed {
				t.Fatalf("unexpected wire response %d %v %s", w.Code, w.Header(), w.Body)
			}
		})
	}
}

func TestKeyedRequestHash(t *testing.T) {
	var hashes []string
	h := handlerFor(t, &fakeBackend{execute: func(_ context.Context, call Call) (Reply, error) {
		hashes = append(hashes, call.RequestHash)
		return Reply{}, &Problem{Status: 422, Code: "idempotency_key_reused", Detail: "The key was already used."}
	}})
	for _, tc := range []struct{ path, body, key string }{
		{"/api/v1/searches", `{"itemId":"movie"}`, "key1"},
		{"/api/v1/%73earches", `{ "itemId" : "\u006dovie" }`, "key2"},
		{"/api/v1/searches", `{"itemId":"other"}`, "key1"},
		{"/api/v1/searches/" + searchID + "/results/a/grab", "", "key1"},
		{"/api/v1/searches/" + searchID + "/results/b/grab", "", "key1"},
	} {
		r := request("POST", tc.path, tc.body)
		r.Header.Set("Idempotency-Key", tc.key)
		checkProblem(t, serve(h, r), 422, "idempotency_key_reused")
	}
	if len(hashes) != 5 || hashes[0] != hashes[1] || hashes[0] == hashes[2] || hashes[3] == hashes[4] {
		t.Fatalf("unexpected request hashes: %v", hashes)
	}
}

func TestEventStream(t *testing.T) {
	b := &fakeBackend{events: []Event{
		{ID: 4, Topic: "items", Type: "resource.changed", Data: json.RawMessage(`{"type":"resource.changed","resource":"item","id":"4","action":"created","version":1}`)},
		jobEvent(5, "queued"),
		{ID: 6, Topic: "items", Type: "resource.changed", Data: json.RawMessage(`{"type":"resource.changed","resource":"item","id":"6","action":"created","version":1}`)},
		jobEvent(7, "running"),
	}}
	h, err := newHandler(b, testOrigin, 10*time.Millisecond, 75*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{}, 8)
	root := http.NewServeMux()
	root.Handle("/api/v1/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { done <- struct{}{} }()
		h.ServeHTTP(w, r)
	}))
	ts := httptest.NewServer(root)
	defer ts.Close()
	open := func(cursor string) (*http.Response, *bufio.Reader, context.CancelFunc) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		t.Cleanup(cancel)
		r, err := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/v1/events?topics=jobs,searches", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session-token"})
		if cursor != "" {
			r.Header.Set("Last-Event-ID", cursor)
		}
		resp, err := ts.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" ||
			resp.Header.Get("Cache-Control") != "no-cache" || resp.Header.Get("X-Accel-Buffering") != "no" {
			t.Fatalf("unexpected stream response: %d %v", resp.StatusCode, resp.Header)
		}
		return resp, bufio.NewReader(resp.Body), cancel
	}
	frame := func(reader *bufio.Reader) string {
		t.Helper()
		var result strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if line == "\n" {
				return result.String()
			}
			result.WriteString(line)
		}
	}
	awaitDone := func() {
		t.Helper()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("stream handler stayed open")
		}
	}
	_, reader, cancel := open("3")
	if got := frame(reader); got != "retry: 3000\n" {
		t.Fatalf("initial frame %q", got)
	}
	for _, want := range []string{"id: 5\nevent: job", "id: 7\nevent: job"} {
		if got := frame(reader); !strings.HasPrefix(got, want) {
			t.Fatalf("replay %q, want %q", got, want)
		}
	}
	b.mu.Lock()
	b.events = append(b.events, jobEvent(8, "succeeded"))
	b.mu.Unlock()
	for {
		if got := frame(reader); got == ": heartbeat\n" {
			continue
		} else if !strings.HasPrefix(got, "id: 8\nevent: job\ndata: {") {
			t.Fatalf("live event %q", got)
		}
		break
	}
	if got := frame(reader); got != ": heartbeat\n" {
		t.Fatalf("heartbeat %q", got)
	}
	cancel()
	awaitDone()

	for _, cursor := range []string{"1", "99"} {
		_, reader, cancel := open(cursor)
		frame(reader)
		if got := frame(reader); got != "id: 8\nevent: reset\ndata: {\"type\":\"reset\"}\n" {
			t.Fatalf("reset frame %q", got)
		}
		cancel()
		awaitDone()
	}
	_, reader, _ = open("")
	frame(reader)
	if got := frame(reader); got != ": heartbeat\n" {
		t.Fatalf("fresh stream first frame %q", got)
	}
	b.revoked.Store(true)
	awaitDone()
}

func jobEvent(id int64, state string) Event {
	return Event{ID: id, Topic: "jobs", Type: "job", Data: json.RawMessage("{\n\"type\":\"job\",\"id\":\"job\",\"state\":\"" + state + "\"\n}")}
}
