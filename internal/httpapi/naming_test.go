package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type namingHandlerBackend struct {
	*fakeBackend
	NamingBackend
	replace func(string, string, gen.NamingSchemeInput) (gen.NamingScheme, error)
}

func (b namingHandlerBackend) ReplaceNamingScheme(_ context.Context, id, tag string, input gen.NamingSchemeInput) (gen.NamingScheme, error) {
	return b.replace(id, tag, input)
}

func TestNamingHandlerBindingAndAuthentication(t *testing.T) {
	const path = "/api/v1/naming/schemes/ns_test"
	const body = `{"name":"Movie Scheme","templates":{"containerFolder":"{Movie Title}","file":"{Original Filename}"},"options":{"rename":false,"colonMode":"dash","illegalMode":"replace"}}`
	calls := 0
	handler := handlerFor(t, namingHandlerBackend{
		fakeBackend: &fakeBackend{},
		replace: func(id, tag string, input gen.NamingSchemeInput) (gen.NamingScheme, error) {
			calls++
			if id != "ns_test" || tag != `"2"` || input.Name != "Movie Scheme" || input.Options.Rename {
				t.Fatalf("bound naming request = %q %q %+v", id, tag, input)
			}
			return gen.NamingScheme{Id: id, Kind: gen.Movie, Version: 3, Name: input.Name, Options: input.Options, Templates: input.Templates}, nil
		},
	})

	send := func(origin, tag string, authenticated bool) *httptest.ResponseRecorder {
		req := request(http.MethodPut, path, body)
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		if tag != "" {
			req.Header.Set("If-Match", tag)
		}
		if !authenticated {
			req.Header.Del("Cookie")
		}
		return serve(handler, req)
	}
	checkProblem(t, send(testOrigin, `"2"`, false), 401, "unauthenticated")
	checkProblem(t, send("https://other.example", `"2"`, true), 403, "csrf_rejected")
	checkProblem(t, send(testOrigin, "", true), 400, "validation_failed")
	if calls != 0 {
		t.Fatal("an invalid request reached the naming backend")
	}

	w := send(testOrigin, `"2"`, true)
	if calls != 1 || w.Code != 200 || w.Header().Get("ETag") != `"3"` {
		t.Fatalf("response = %d, ETag %q, calls %d", w.Code, w.Header().Get("ETag"), calls)
	}
}

func TestNamingOutboxReplay(t *testing.T) {
	backend := &fakeBackend{}
	kinds := []gen.NamingEventType{gen.SchemeCreated, gen.SchemeUpdated, gen.AssignmentUpdated, gen.SchemeDeleted}
	for i, kind := range kinds {
		if i == 1 {
			data := json.RawMessage(`{"type":"job","id":"job-test","state":"succeeded"}`)
			backend.events = append(backend.events, Event{ID: 2, Topic: "jobs", Type: "job", Data: data})
		}
		data, err := json.Marshal(gen.NamingEvent{Type: kind, SchemeId: "ns_test", Version: 1})
		if err != nil {
			t.Fatal(err)
		}
		backend.events = append(backend.events, Event{ID: int64(len(backend.events) + 1), Topic: "naming", Type: string(kind), Data: data})
	}
	server := httptest.NewServer(handlerFor(t, backend))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v1/events?topics=naming", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Last-Event-ID", "0")
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session-token"})
	response, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("SSE status = %d", response.StatusCode)
	}
	scanner := bufio.NewScanner(response.Body)
	index := 0
	for index < len(kinds) && scanner.Scan() {
		kind, found := strings.CutPrefix(scanner.Text(), "event: ")
		if !found {
			continue
		}
		if kind != string(kinds[index]) {
			t.Fatalf("event %d = %s, want %s", index, kind, kinds[index])
		}
		if !scanner.Scan() {
			t.Fatal("event frame omitted data")
		}
		raw, found := strings.CutPrefix(scanner.Text(), "data: ")
		var event gen.NamingEvent
		if !found || json.Unmarshal([]byte(raw), &event) != nil ||
			event.Type != kinds[index] || event.SchemeId != "ns_test" || event.Version != 1 {
			t.Fatalf("event data = %q", raw)
		}
		index++
	}
	if index != len(kinds) {
		t.Fatalf("replayed %d naming events: %v", index, scanner.Err())
	}
}
