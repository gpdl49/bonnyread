package deluge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	hash      = "0123456789abcdef0123456789abcdef01234567"
	password  = "fixture-password"
	sessionID = "fixture-cookie"
)

type step struct {
	method    string
	params    string
	result    string
	fault     string
	status    int
	dropReply bool
}

var login = step{method: "auth.login", params: `["fixture-password"]`, result: "true"}
var lookup = step{method: "core.get_torrents_status", params: `[{"id":["` + hash + `"]},["name","state"]]`, result: "{}"}
var add = step{method: "core.add_torrent_magnet", params: `["magnet:?xt=urn:btih:` + hash + `",{"add_paused":true}]`, result: `"` + hash + `"`}

func fixture(t *testing.T, steps ...step) *Client {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(steps) {
			t.Error("unexpected request")
			return
		}
		s := steps[i]
		if r.URL.RequestURI() != "/mount/json" || r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("incorrect request target or headers")
		}
		var req struct {
			Method string
			Params []any
			ID     uint64
		}
		var want []any
		if json.NewDecoder(r.Body).Decode(&req) != nil || json.Unmarshal([]byte(s.params), &want) != nil || req.Method != s.method || !reflect.DeepEqual(req.Params, want) || req.ID != uint64(i+1) {
			t.Error("incorrect RPC request")
		}
		if s.method == "auth.login" {
			if len(r.Cookies()) != 0 {
				t.Error("cookie on login")
			}
			if s.result == "true" {
				http.SetCookie(w, &http.Cookie{Name: "_session_id", Value: sessionID, Path: "/mount/json"})
			}
		} else if c, err := r.Cookie("_session_id"); err != nil || c.Value != sessionID {
			t.Error("missing session")
		}
		if s.dropReply {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error("could not drop fixture connection")
				return
			}
			conn.Close()
			return
		}
		if s.status != 0 {
			w.WriteHeader(s.status)
			fmt.Fprint(w, password)
			return
		}
		if s.fault == "" {
			s.fault = "null"
		}
		fmt.Fprintf(w, `{"id":%d,"error":%s,"result":%s}`, req.ID, s.fault, s.result)
	}))
	t.Cleanup(func() {
		server.Close()
		if int(calls.Load()) != len(steps) {
			t.Errorf("got %d requests, want %d", calls.Load(), len(steps))
		}
	})
	c, err := New(server.URL + "/mount/")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

func session(t *testing.T, steps ...step) *Session {
	t.Helper()
	s, err := fixture(t, append([]step{login}, steps...)...).Login(t.Context(), password)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAddListAndDuplicate(t *testing.T) {
	present := lookup
	present.result = `{"` + hash + `":{"name":"fixture","state":"Paused"}}`
	s := session(t, lookup, add, present, present)
	if err := s.AddPaused(t.Context(), strings.ToUpper(hash)); err != nil {
		t.Fatal(err)
	}
	rows, err := s.List(t.Context(), []string{hash, hash})
	if err != nil || rows[hash] != (Torrent{Name: "fixture", State: "Paused"}) {
		t.Fatalf("list = %v, %v", rows, err)
	}
	if err := s.AddPaused(t.Context(), hash); err != ErrDuplicate {
		t.Fatalf("duplicate = %v", err)
	}
}

func TestAddFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result string
		fault  string
		status int
		cause  error
	}{
		{"duplicate wording", "null", `{"code":4,"message":"duplicate fixture-password fixture-cookie"}`, 0, ErrRPC},
		{"proxy failure", "", "", 502, ErrRPC},
		{"wrong id result", `"other"`, "", 0, ErrResponse},
		{"null result", "null", "", 0, ErrResponse},
		{"truncated", "", "", 0, ErrResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := add
			response.result, response.fault, response.status = tc.result, tc.fault, tc.status
			err := session(t, lookup, response).AddPaused(t.Context(), hash)
			if !errors.Is(err, ErrUnknown) || !errors.Is(err, tc.cause) || errors.Is(err, ErrDuplicate) || strings.Contains(err.Error(), password) || strings.Contains(err.Error(), sessionID) {
				t.Error("incorrect classification or unsafe error")
			}
		})
	}
}

func TestPreflightFailurePreventsAdd(t *testing.T) {
	for _, tc := range []struct {
		name, result, fault string
		want                error
	}{
		{"expired", "null", `{"code":1}`, ErrAuth},
		{"unavailable", "null", `{"code":2}`, ErrMethod},
		{"outside selection", `{"unexpected":{"name":"other","state":"Paused"}}`, "", ErrResponse},
		{"missing fields", `{"` + hash + `":{}}`, "", ErrResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := lookup
			response.result, response.fault = tc.result, tc.fault
			if err := session(t, response).AddPaused(t.Context(), hash); err != tc.want {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestLoginAndEnvelope(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       error
	}{
		{"denied", `{"id":1,"error":null,"result":false}`, ErrAuth},
		{"missing cookie", `{"id":1,"error":null,"result":true}`, ErrResponse},
		{"wrong id", `{"id":2,"error":null,"result":false}`, ErrResponse},
		{"missing error", `{"id":1,"result":false}`, ErrResponse},
		{"wrong type", `{"id":1,"error":null,"result":"fixture-password"}`, ErrResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.body) }))
			defer server.Close()
			c, err := New(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer c.CloseIdleConnections()
			if _, err := c.Login(t.Context(), password); err != tc.want {
				t.Errorf("got %v", err)
			}
		})
	}
}

func TestInputBounds(t *testing.T) {
	for _, base := range []string{"file:///tmp", "https://u:fixture-password@example.org", "http://example.org?q=key", "http://example.org/a/../b", "http://example.org/#frag"} {
		if _, err := New(base); err != ErrConfig {
			t.Error("accepted invalid endpoint")
		}
	}
	s := session(t)
	for _, ids := range [][]string{nil, {"magnet:?xt=invalid"}, make([]string, 257)} {
		if _, err := s.List(t.Context(), ids); err != ErrConfig {
			t.Error("accepted invalid selection")
		}
	}
}

func TestLoginRedirectAndDiagnostics(t *testing.T) {
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", target.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
		fmt.Fprint(w, password)
	}))
	defer server.Close()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)
	c, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseIdleConnections()
	_, err = c.Login(t.Context(), password)
	if err != ErrRPC || redirected.Load() {
		t.Fatal("login redirect mishandled")
	}
	response := lookup
	response.result = "null"
	response.fault = `{"code":4,"message":"fixture-cookie fixture-password"}`
	s := session(t, response)
	_, err = s.List(t.Context(), []string{hash})
	if err != ErrRPC || logs.Len() == 0 || strings.Contains(logs.String(), password) || strings.Contains(logs.String(), sessionID) {
		t.Fatal("unsafe or missing HTTP diagnostics")
	}
}

func TestAmbiguousReplies(t *testing.T) {
	for _, body := range []string{
		`{"id":1,"error":null,"result":true,"result":false}`,
		`{"id":1,"error":null,"result":true,"Result":false}`,
		`{"id":1,"ID":1,"error":null,"result":true}`,
		`{"id":1,"error":null,"result":true,"reſult":false}`,
		`{"id":1,"error":null,"result":true}x`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "_session_id", Value: sessionID})
			fmt.Fprint(w, body)
		}))
		c, err := New(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Login(t.Context(), password); err != ErrResponse {
			t.Errorf("%s: got %v", body, err)
		}
		c.CloseIdleConnections()
		server.Close()
	}
	for _, rows := range []string{
		`{"` + hash + `":{"name":"x","state":"Downloading","state":"Paused","download_location":"/fixture/movie","is_finished":false}}`,
		`{"` + hash + `":{"name":"x","state":"Downloading","State":"Paused","download_location":"/fixture/movie","is_finished":false}}`,
		`{"` + hash + `":null,"` + strings.ToUpper(hash) + `":{"name":"x","state":"Paused","download_location":"/fixture/movie","is_finished":false}}`,
	} {
		probe := observeStep(pausedRow)
		probe.result = rows
		if err := session(t, probe).ResumePaused(t.Context(), hash, "/fixture/movie"); err != ErrResponse {
			t.Errorf("%s: got %v", rows, err)
		}
	}
}

func TestEndpointWithoutPath(t *testing.T) {
	for _, base := range []string{"http://deluge.invalid:8112", "http://deluge.invalid:8112/", "https://proxy.invalid/deluge/"} {
		c, err := New(base)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.endpoint.String(); !strings.HasSuffix(got, "/json") || !strings.HasPrefix(c.endpoint.Path, "/") || strings.Contains(c.endpoint.Path, "//") {
			t.Errorf("endpoint for %s = %s", base, got)
		}
	}
}
