package xem

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func fixtureClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := New(Config{Origin: server.URL + "/"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func TestEpisodeMappings(t *testing.T) {
	client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/map/all" || r.URL.RawQuery != "id=400001&origin=tvdb" ||
			r.Header.Get("Accept") != "application/json" || r.Header.Get("Authorization") != "" ||
			r.Header.Get("Cookie") != "" || r.ContentLength != 0 {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		io.WriteString(w, `{"result":"success","data":[
			{"tvdb":{"season":1,"episode":14,"absolute":14},"scene":{"season":2,"episode":1,"absolute":1}},
			{"tvdb":{"season":1,"episode":14,"absolute":14},"scene":{"season":"2","episode":"2","absolute":"2"}},
			{"tvdb":{"season":1,"episode":15,"absolute":15},"scene":{"season":2,"episode":2,"absolute":2}},
			{"tvdb":{"season":0,"episode":7},"scene":{"season":0,"episode":3,"absolute":0}},
			{"tvdb":{"season":1,"episode":16,"absolute":16},"scene":{"season":2,"episode":3}},
			{"tvdb":{"season":1,"episode":17,"absolute":17},"scene":{"season":0,"episode":0,"absolute":4}},
			{"tvdb":{"season":1,"episode":18,"absolute":18},"scene":null}
		]}`)
	})
	mappings, err := client.EpisodeMappings(t.Context(), 400001)
	if err != nil {
		t.Fatal(err)
	}
	want := Mappings{
		{Numbering{1, 14, 14}, Numbering{2, 1, 1}},
		{Numbering{1, 14, 14}, Numbering{2, 2, 2}},
		{Numbering{1, 15, 15}, Numbering{2, 2, 2}},
		{Numbering{0, 7, 0}, Numbering{0, 3, 0}},
		{Numbering{1, 16, 16}, Numbering{2, 3, 0}},
		{Numbering{1, 17, 17}, Numbering{0, 0, 4}},
	}
	if !reflect.DeepEqual(mappings, want) {
		t.Fatalf("mappings = %+v, want %+v", mappings, want)
	}
	for _, test := range []struct {
		name      string
		canonical Numbering
		want      []Numbering
	}{
		{"split episode", Numbering{1, 14, 14}, []Numbering{{2, 1, 1}, {2, 2, 2}}},
		{"combined episode", Numbering{1, 15, 15}, []Numbering{{2, 2, 2}}},
		{"special", Numbering{0, 7, 0}, []Numbering{{0, 3, 0}}},
		{"canonical absolute fallback", Numbering{1, 16, 116}, []Numbering{{2, 3, 116}}},
		{"canonical season and episode fallback", Numbering{1, 17, 17}, []Numbering{{1, 17, 4}}},
		{"unmapped episode", Numbering{1, 18, 18}, []Numbering{{1, 18, 18}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := mappings.ReleaseNumbers(test.canonical)
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("release numbers for %+v = %+v, want %+v", test.canonical, got, test.want)
			}
		})
	}
	if !reflect.DeepEqual(mappings, want) {
		t.Fatal("release number lookup changed mapping data")
	}
}

func TestEpisodeMappingsErrors(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"unknown series", 200, `{"result":"failure","message":"No show with the tvdb_id 400001","data":[]}`, ErrNoMapping},
		{"no connection", 200, `{"result":"failure","message":"No single connection","data":[]}`, ErrNoMapping},
		{"empty series map", 200, `{"result":"success","data":[]}`, ErrNoMapping},
		{"no scene links", 200, `{"result":"success","data":[{"tvdb":{"season":1,"episode":1}}]}`, ErrNoMapping},
		{"upstream failure", 200, `{"result":"failure","message":"try again later"}`, ErrUnavailable},
		{"service unavailable", 503, "", ErrUnavailable},
		{"rate limited", 429, "", ErrUnavailable},
		{"access denied", 403, "<html>Access denied</html>", ErrUnavailable},
		{"HTML response", 200, "<html>Try again</html>", ErrInvalidResponse},
		{"missing result", 200, `{"data":[]}`, ErrInvalidResponse},
		{"unknown result", 200, `{"result":"partial","data":[]}`, ErrInvalidResponse},
		{"null data", 200, `{"result":"success","data":null}`, ErrInvalidResponse},
		{"missing data", 200, `{"result":"success"}`, ErrInvalidResponse},
		{"wrong data type", 200, `{"result":"success","data":{}}`, ErrInvalidResponse},
		{"trailing document", 200, `{"result":"success","data":[]} {}`, ErrInvalidResponse},
		{"missing TVDB numbering", 200, `{"result":"success","data":[{"scene":{"season":1,"episode":1}}]}`, ErrInvalidResponse},
		{"missing season", 200, `{"result":"success","data":[{"tvdb":{"season":1,"episode":1},"scene":{"episode":1}}]}`, ErrInvalidResponse},
		{"all-zero scene", 200, `{"result":"success","data":[{"tvdb":{"season":1,"episode":1},"scene":{"season":0,"episode":0,"absolute":0}}]}`, ErrInvalidResponse},
		{"negative absolute", 200, `{"result":"success","data":[{"tvdb":{"season":1,"episode":1},"scene":{"season":1,"episode":1,"absolute":-1}}]}`, ErrInvalidResponse},
		{"fractional episode", 200, `{"result":"success","data":[{"tvdb":{"season":1,"episode":1},"scene":{"season":1,"episode":1.5}}]}`, ErrInvalidResponse},
		{"no partial results", 200, `{"result":"success","data":[{"tvdb":{"season":1,"episode":1},"scene":{"season":1,"episode":2}},null]}`, ErrInvalidResponse},
		{"oversized body", 200, strings.Repeat(" ", 8<<20) + "{}", ErrInvalidResponse},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := fixtureClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				io.WriteString(w, test.body)
			})
			mappings, err := client.EpisodeMappings(t.Context(), 400001)
			if mappings != nil || !errors.Is(err, test.want) {
				t.Fatalf("mappings = %+v, error = %v, want nil and %v", mappings, err, test.want)
			}
		})
	}
}

func TestEpisodeMappingsCanceled(t *testing.T) {
	client := fixtureClient(t, func(http.ResponseWriter, *http.Request) {
		t.Error("a canceled request reached the server")
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if mappings, err := client.EpisodeMappings(ctx, 400001); mappings != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("mappings = %+v, error = %v, want nil and context.Canceled", mappings, err)
	}
}

func TestEpisodeMappingsRejectsInvalidID(t *testing.T) {
	client := fixtureClient(t, func(http.ResponseWriter, *http.Request) {
		t.Error("an invalid ID reached the server")
	})
	for _, id := range []int64{0, -1} {
		if mappings, err := client.EpisodeMappings(t.Context(), id); mappings != nil || err == nil {
			t.Fatalf("mappings = %+v, error = %v for ID %d", mappings, err, id)
		}
	}
}

func TestNewRejectsInvalidOrigins(t *testing.T) {
	for _, origin := range []string{"/local", "ftp://example.test", "https://user@example.test", "https://example.test/map", "https://example.test/?token=value", "http://example.test/#fragment"} {
		if _, err := New(Config{Origin: origin}); err == nil {
			t.Errorf("accepted invalid origin %q", origin)
		}
	}
}
