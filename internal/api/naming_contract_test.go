package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/logging"
)

func TestNamingStubsAnswerNotImplemented(t *testing.T) {
	h := handlerFor(t, &fakeBackend{})
	for _, r := range []*http.Request{
		request(http.MethodGet, "/api/v1/naming/schemes", ""),
		request(http.MethodGet, "/api/v1/naming/rename-plan", ""),
		request(http.MethodPost, "/api/v1/naming/rename-plan/apply", "{}"),
		request(http.MethodGet, "/api/v1/naming/assignment", ""),
	} {
		checkProblem(t, serve(h, r), 501, "not_implemented")
	}
}

func TestNamingProblemExtensions(t *testing.T) {
	severity := gen.NamingIssueSeverity("error")
	ctx := logging.WithRequestID(context.Background(), "req-1")
	w := httptest.NewRecorder()
	writeError(w, ctx, &Problem{
		Status: 422, Code: "invalid_naming_scheme", Detail: "The scheme is invalid.",
		Issues: []gen.NamingIssue{{Code: "missing_title", Severity: severity}},
	})
	var body struct {
		Code   string            `json:"code"`
		Issues []gen.NamingIssue `json:"issues"`
		Fields []json.RawMessage `json:"fields"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 422 || body.Code != "invalid_naming_scheme" ||
		len(body.Issues) != 1 || body.Issues[0].Code != "missing_title" || body.Fields != nil {
		t.Fatalf("status %d body %s (%v)", w.Code, w.Body, err)
	}
	for _, code := range []string{"naming_fields_manual", "naming_scheme_assigned", "precondition_failed", "method_not_allowed"} {
		w := httptest.NewRecorder()
		writeError(w, ctx, &Problem{Status: 409, Code: code, Detail: "x"})
		if w.Code != 409 || !strings.Contains(w.Body.String(), code) {
			t.Fatalf("%s became %d %s", code, w.Code, w.Body)
		}
	}
}

func TestEventStreamDeliversNamingEvents(t *testing.T) {
	b := &fakeBackend{events: []Event{
		{ID: 4, Topic: "naming", Type: "scheme.created", Data: json.RawMessage(`{"type":"scheme.created","schemeId":"ns_1","version":1}`)},
		{ID: 5, Topic: "naming", Type: "assignment.updated", Data: json.RawMessage(`{"type":"assignment.updated","schemeId":"builtin:movie","version":1}`)},
	}}
	h, err := newHandler(b, testOrigin, 10*time.Millisecond, 75*time.Millisecond, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/api/v1/events?topics=naming", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: "session-token"})
	r.Header.Set("Last-Event-ID", "3")
	resp, err := ts.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	var seen []string
	for len(seen) < 2 {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("stream ended after %v: %v", seen, err)
		}
		if strings.HasPrefix(line, "event: ") {
			seen = append(seen, strings.TrimSpace(strings.TrimPrefix(line, "event: ")))
		}
	}
	if seen[0] != "scheme.created" || seen[1] != "assignment.updated" {
		t.Fatalf("events %v", seen)
	}
}
