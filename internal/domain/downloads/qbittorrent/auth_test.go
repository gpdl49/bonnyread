package qbittorrent_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
)

func cookieClient(t *testing.T, handler http.HandlerFunc) *qbittorrent.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := qbittorrent.New(qbittorrent.Config{URL: server.URL, Mode: qbittorrent.Cookie, User: "fixture", Secret: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func TestCookieLoginNoContent(t *testing.T) {
	for _, name := range []string{"QBT_SID_fixture", "SID", "", "irrelevant"} {
		t.Run("cookie="+name, func(t *testing.T) {
			client := cookieClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/auth/login":
					if name != "" {
						http.SetCookie(w, &http.Cookie{Name: name, Value: "synthetic"})
					}
					w.WriteHeader(http.StatusNoContent)
				case "/api/v2/app/webapiVersion":
					if cookie, err := r.Cookie(name); err != nil || cookie.Value != "synthetic" {
						t.Error("version request did not use the login cookie")
					}
					io.WriteString(w, "2.14.0")
				default:
					t.Error("unexpected endpoint")
				}
			})
			_, err := client.Version(t.Context())
			if name == "SID" || name == "QBT_SID_fixture" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, qbittorrent.ErrAuth) {
				t.Fatalf("login without a session cookie: %v", err)
			}
		})
	}
}

func TestCookieAuthFailureAfterWrite(t *testing.T) {
	for _, test := range []struct {
		name     string
		endpoint string
		invoke   func(context.Context, *qbittorrent.Client) error
		replay   bool
	}{
		{"add", "add", func(ctx context.Context, c *qbittorrent.Client) error {
			return c.Add(ctx, qbittorrent.AddRequest{File: []byte("synthetic"), Category: "fixture", SavePath: "/fixture"})
		}, false},
		{"delete", "delete", func(ctx context.Context, c *qbittorrent.Client) error { return c.Remove(ctx, qbtest.Hash, true) }, false},
		{"reannounce", "reannounce", func(ctx context.Context, c *qbittorrent.Client) error { return c.Reannounce(ctx, qbtest.Hash) }, false},
		{"stop", "stop", func(ctx context.Context, c *qbittorrent.Client) error { return c.Stop(ctx, qbtest.Hash) }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logins, writes atomic.Int32
			c := cookieClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/auth/login":
					value := "first"
					if logins.Add(1) > 1 {
						value = "fresh"
					}
					http.SetCookie(w, &http.Cookie{Name: "SID", Value: value})
					io.WriteString(w, "Ok.")
				case "/api/v2/torrents/" + test.endpoint:
					if writes.Add(1) == 1 {
						// The daemon applied the request. The proxy substituted
						// this response for the successful daemon reply.
						w.WriteHeader(http.StatusForbidden)
						return
					}
					io.WriteString(w, "Ok.")
				case "/api/v2/app/webapiVersion":
					cookie, err := r.Cookie("SID")
					if err != nil || cookie.Value != "fresh" {
						t.Error("reconciliation used the stale session")
					}
					io.WriteString(w, "2.8.3")
				default:
					t.Error("unexpected endpoint")
				}
			})
			err := test.invoke(t.Context(), c)
			if test.replay {
				if err != nil || writes.Load() != 2 || logins.Load() != 2 {
					t.Fatalf("safe write did not refresh and retry: %v", err)
				}
			} else if !errors.Is(err, qbittorrent.ErrUnknown) || writes.Load() != 1 || logins.Load() != 1 {
				t.Fatalf("outcome = %v, writes = %d, logins = %d", err, writes.Load(), logins.Load())
			}
			if _, err := c.Version(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
