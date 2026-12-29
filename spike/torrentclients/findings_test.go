package torrentclients

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/httpx"
)

func TestAddAfterForwardedReplyFault(t *testing.T) {
	for _, p := range protocols()[:2] {
		t.Run(p.kind, func(t *testing.T) {
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if p.kind == "qbittorrent" {
					response(t, p.kind, w, r)
					return
				}
				var request struct {
					Method string
					Tag    int
				}
				decodeJSON(t, r.Body, &request)
				if request.Method != "torrent-add" {
					w.Header().Set("X-Transmission-Session-Id", "d40-session")
					if r.Header.Get("X-Transmission-Session-Id") == "" {
						w.WriteHeader(http.StatusConflict)
						return
					}
					responseBody := `{"rpc-version":17,"rpc-version-minimum":14,"version":"4.0.6"}`
					fmt.Fprintf(w, `{"tag":%d,"result":"success","arguments":%s}`, request.Tag, responseBody)
					return
				}
				fmt.Fprintf(w, `{"tag":%d,"result":"success","arguments":{"torrent-added":{"hashString":"%s"}}}`, request.Tag, synthetic(p.kind).hash)
			}))
			defer daemon.Close()
			for _, test := range []struct {
				name, fault string
				make        makeHTTPBackend
				want        int32
			}{
				{"native/disconnect", "disconnect", p.native, 1},
				{"library/disconnect", "disconnect", p.library, 1},
				{"native/auth", "auth", p.native, map[string]int32{"qbittorrent": 2, "transmission": 1}[p.kind]},
				{"library/auth", "auth", p.library, 2},
				{"library/one-attempt", "auth", func(endpoint string, h *http.Client, _ *log.Logger) (backend, error) {
					if p.kind == "qbittorrent" {
						return qLibrary(endpoint, h, nil, 1), nil
					}
					return tLibrary(endpoint, h)
				}, map[string]int32{"qbittorrent": 1, "transmission": 2}[p.kind]},
			} {
				t.Run(test.name, func(t *testing.T) {
					fault := interceptAdd(t, daemon.URL+p.path, p.kind, test.fault)
					h, _ := policyClient(t, httpx.Policy{})
					c, err := test.make(fault.server.URL+p.path, h, nil)
					requireCall(t, "constructor", err)
					requireCall(t, "probe", c.probe(t.Context()))
					err = c.add(t.Context(), synthetic(p.kind))
					if got := fault.dispatched.Load(); got != test.want {
						t.Errorf("observed %d add calls, expected %d", got, test.want)
					}
					if (err != nil) != (test.want == 1) {
						t.Error("caller outcome disagrees with the simulated reply")
					}
				})
			}
		})
	}
}

func TestDiagnostics(t *testing.T) {
	for _, p := range protocols() {
		t.Run(p.kind, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch p.kind {
				case "qbittorrent":
					if strings.HasSuffix(r.URL.Path, "/auth/login") {
						response(t, p.kind, w, r)
						return
					}
					http.Error(w, rawText, http.StatusBadGateway)
				case "transmission":
					var request struct{ Tag int }
					decodeJSON(t, r.Body, &request)
					fmt.Fprintf(w, `{"tag":%d,"result":%q}`, request.Tag, rawText)
				case "rtorrent":
					http.Error(w, rawText, http.StatusBadGateway)
				case "deluge":
					fmt.Fprintf(w, `{"id":1,"error":{"message":%q}}`, rawText)
				}
			}))
			defer s.Close()
			n, err := p.native(s.URL+p.path, nil, nil)
			requireCall(t, "native constructor", err)
			err = n.probe(t.Context())
			if err == nil || strings.Contains(err.Error(), rawText) {
				t.Error("native did not return a safe error")
			}
			if p.library == nil {
				return
			}
			var logs bytes.Buffer
			h, _ := policyClient(t, httpx.Policy{})
			endpoint := s.URL + p.path
			if p.kind == "qbittorrent" {
				endpoint += "/proxy/" + password
			}
			c, err := p.library(endpoint, h, log.New(&logs, "", 0))
			requireCall(t, "constructor", err)
			err = c.probe(t.Context())
			wantErrorText := p.kind != "qbittorrent"
			if err == nil || strings.Contains(err.Error(), rawText) != wantErrorText {
				t.Error("unexpected raw text exposure")
			}
			if strings.Contains(logs.String(), password) != (p.kind == "qbittorrent") {
				t.Error("unexpected secret exposure in logs")
			}
		})
	}
}

func TestQbitUnrecognizedAddBody(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/torrents/add") {
			fmt.Fprint(w, rawText)
			return
		}
		response(t, "qbittorrent", w, r)
	}))
	defer s.Close()
	n, err := qNative(s.URL)
	requireCall(t, "native constructor", err)
	h, _ := policyClient(t, httpx.Policy{})
	c := qLibrary(s.URL, h, nil, 1)
	f := synthetic(t.Name())
	if n.add(t.Context(), f) == nil {
		t.Error("native accepted unrecognized body")
	}
	if c.add(t.Context(), f) != nil {
		t.Error("candidate behavior changed for unrecognized 200 text")
	}
}

func TestQbitCookieLoginResponse(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/auth/login") {
			http.SetCookie(w, &http.Cookie{Name: "QBT_SID_fixture", Value: "d40", Path: "/"})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		response(t, "qbittorrent", w, r)
	}))
	defer s.Close()
	native, err := qNative(s.URL)
	requireCall(t, "native constructor", err)
	if native.probe(t.Context()) == nil {
		t.Error("native login handling for 204 changed")
	}
	h, _ := policyClient(t, httpx.Policy{})
	requireCall(t, "candidate 204 plus session cookie", qLibrary(s.URL, h, nil, 1).probe(t.Context()))
}
