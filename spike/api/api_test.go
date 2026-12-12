package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func startTestServer(t *testing.T, interval time.Duration) (*httptest.Server, *eventLog) {
	t.Helper()
	events := newEventLog()
	handler, err := newHandler(&server{events: events, heartbeat: interval})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server, events
}

func TestRequestValidation(t *testing.T) {
	server, events := startTestServer(t, heartbeat)
	client, err := NewClientWithResponses(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := client.GetMetaWithResponse(t.Context())
	if err != nil || meta.JSON200 == nil || meta.JSON200.ApiVersion != "0.1.0" {
		t.Fatalf("typed meta: %v, %v", meta, err)
	}

	for _, test := range []struct{ name, method, path, key, body string }{
		{"missing header", "POST", "/searches", "", `{"query":"Earthsea"}`},
		{"oversized header", "POST", "/searches", strings.Repeat("a", 256), `{"query":"Earthsea"}`},
		{"missing body", "POST", "/searches", "test", ""},
		{"malformed JSON", "POST", "/searches", "test", `{"query":`},
		{"missing field", "POST", "/searches", "test", `{}`},
		{"short query", "POST", "/searches", "test", `{"query":"a"}`},
		{"extra field", "POST", "/searches", "test", `{"query":"Earthsea","extra":true}`},
		{"invalid union type", "POST", "/searches", "test", `{"query":"Earthsea","indexerId":42}`},
		{"invalid union length", "POST", "/searches", "test", `{"query":"Earthsea","indexerId":""}`},
		{"missing topics", "GET", "/events", "", ""},
		{"invalid topic", "GET", "/events?topics=health", "", ""},
		{"negative cursor", "GET", "/events?topics=searches", "-1", ""},
		{"non-numeric cursor", "GET", "/events?topics=searches", "nope", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), test.method, server.URL+"/api/v1"+test.path, strings.NewReader(test.body))
			if err != nil {
				t.Fatal(err)
			}
			if test.method == "POST" {
				req.Header.Set("Content-Type", "application/json")
				if test.key != "" {
					req.Header.Set("Idempotency-Key", test.key)
				}
			} else if test.key != "" {
				req.Header.Set("Last-Event-ID", test.key)
			}
			resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var problem Problem
			if err := json.NewDecoder(resp.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != 400 || problem.Status != 400 || problem.Code != "validation_failed" ||
				resp.Header.Get("Content-Type") != "application/problem+json" {
				t.Fatalf("expected validation problem, got response %d and %+v", resp.StatusCode, problem)
			}
		})
	}
	if events.tail() != 0 {
		t.Fatal("invalid requests reached the search handler")
	}
}

type streamClient struct {
	response *http.Response
	scanner  *bufio.Scanner
	cancel   context.CancelFunc
}

func openStream(t *testing.T, client *http.Client, base, cursor string, proto int) *streamClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 22*time.Second)
	t.Cleanup(cancel)
	params := StreamEventsParams{Topics: Searches}
	if cursor != "" {
		id, err := strconv.ParseInt(cursor, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		params.LastEventID = &id
	}
	generated, err := NewClient(base, WithHTTPClient(client))
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	resp, err := generated.StreamEvents(ctx, &params)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != 200 || resp.ProtoMajor != proto || resp.Header.Get("Content-Type") != "text/event-stream" ||
		resp.Header.Get("Cache-Control") != "no-cache" || resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("unexpected stream response: %s %s %v", resp.Proto, resp.Status, resp.Header)
	}
	s := &streamClient{resp, bufio.NewScanner(resp.Body), cancel}
	if got := s.frame(t); got != "retry: 3000" {
		t.Fatalf("initial frame = %q", got)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("initial retry frame took %s to arrive", elapsed)
	}
	return s
}

func (s *streamClient) frame(t *testing.T) string {
	t.Helper()
	var lines []string
	for s.scanner.Scan() {
		if s.scanner.Text() == "" {
			return strings.Join(lines, "\n")
		}
		lines = append(lines, s.scanner.Text())
	}
	t.Fatalf("stream closed before complete frame: %v", s.scanner.Err())
	return ""
}

func (s *streamClient) nextEvent(t *testing.T, id, indexer string) {
	t.Helper()
	started := time.Now()
	for {
		frame := s.frame(t)
		if frame == ": heartbeat" {
			continue
		}
		prefix := "id: " + id + "\nevent: search.indexer_completed\ndata: "
		var union Event
		data, found := strings.CutPrefix(frame, prefix)
		if !found || json.Unmarshal([]byte(data), &union) != nil {
			t.Fatalf("unexpected event frame: %q", frame)
		}
		payload, err := union.ValueByDiscriminator()
		event, ok := payload.(SearchIndexerCompleted)
		if err != nil || !ok || event.SearchId != id || event.IndexerId != indexer || event.Count != 1 {
			t.Fatalf("event payload = %+v, %v", payload, err)
		}
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Fatalf("event %s took %s to arrive", id, elapsed)
		}
		return
	}
}

func (s *streamClient) close(t *testing.T, events *eventLog) {
	t.Helper()
	s.cancel()
	_ = s.response.Body.Close()
	deadline := time.Now().Add(2 * time.Second)
	for events.active.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if events.active.Load() != 0 {
		t.Fatal("downstream disconnect did not release the upstream handler")
	}
}

func qualifyStream(t *testing.T, client *http.Client, base string, events *eventLog, proto int) {
	t.Helper()
	post := func(indexerJSON string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, "POST", base+"/api/v1/searches",
			strings.NewReader(`{"query":"Earthsea"`+indexerJSON+`}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", fmt.Sprintf("test-%d", events.tail()))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var search SearchAccepted
		if err := json.NewDecoder(resp.Body).Decode(&search); err != nil || resp.StatusCode != 202 || search.SearchId == "" {
			t.Fatalf("search response = %s, %+v, %v", resp.Status, search, err)
		}
		return search.SearchId
	}

	opened := time.Now()
	stream := openStream(t, client, base, "", proto)
	first := post("")
	stream.nextEvent(t, first, "fixture-indexer")
	if got := stream.frame(t); got != ": heartbeat" {
		t.Fatalf("heartbeat = %q", got)
	}
	t.Logf("heartbeat received %s after opening the stream", time.Since(opened).Round(time.Millisecond))
	stream.close(t, events)
	second := post(`,"indexerId":null`)
	third := post(`,"indexerId":"another-indexer"`)
	resumed := openStream(t, client, base, first, proto)
	resumed.nextEvent(t, second, "fixture-indexer")
	resumed.nextEvent(t, third, "another-indexer")
	fourth := post("")
	resumed.nextEvent(t, fourth, "fixture-indexer")
	resumed.close(t, events)

	for range replayCapacity {
		events.publish("fixture-indexer")
	}
	for _, cursor := range []string{first, "1000"} {
		stale := openStream(t, client, base, cursor, proto)
		want := "id: " + strconv.FormatInt(events.tail(), 10) + "\nevent: reset\ndata: {\"type\":\"reset\"}"
		if got := stale.frame(t); got != want {
			t.Fatalf("reset frame = %q, want %q", got, want)
		}
		stale.close(t, events)
	}
}

func TestSSEDirect(t *testing.T) {
	const interval = 40 * time.Millisecond
	server, events := startTestServer(t, interval)
	qualifyStream(t, server.Client(), server.URL, events, 1)
}
