package mediaserver_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/mediaserver"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/testproxy"
)

func TestConfiguredEgress(t *testing.T) {
	target := testproxy.BlockedTarget(t)
	config := mediaserver.Config{Kind: mediaserver.Jellyfin, URL: "http://" + target}
	check := func(t *testing.T) (mediaserver.Account, error) {
		t.Helper()
		client, err := mediaserver.New(config)
		if err != nil {
			t.Fatal(err)
		}
		defer client.CloseIdleConnections()
		return client.AuthenticateByName(t.Context(), "dana", "fixture-pw")
	}
	if _, err := check(t); !errors.Is(err, mediaserver.ErrUnavailable) {
		t.Fatalf("direct sign-in: %v", err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/Users/AuthenticateByName" {
			t.Error("unexpected sign-in route")
		}
		fmt.Fprint(w, `{"User":{"Id":"user","Name":"Dana","ServerId":"fixture-server"}}`)
	}))
	t.Cleanup(upstream.Close)
	for _, kind := range []string{"http", "socks5"} {
		t.Run(kind, func(t *testing.T) {
			config.Proxy = &httpx.Proxy{Kind: kind, URL: testproxy.New(t, kind, target, upstream.Listener.Addr().String())}
			if account, err := check(t); err != nil || account.ID != "user" || account.ServerID != "fixture-server" {
				t.Fatalf("sign-in via proxy failed: %v", err)
			}
		})
	}
}

func TestSignInDoesNotReplayOrExposeCredentials(t *testing.T) {
	const password, token = "MEDIA-PASSWORD-761283", "PLEX-TOKEN-819638"
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var post, get atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/AuthenticateByName":
			post.Add(1)
			w.Header().Set("Location", "%zz"+password)
		case "/api/v2/user":
			get.Add(1)
			w.Header().Set("Location", "%zz"+r.Header.Get("X-Plex-Token"))
		default:
			t.Error("unexpected sign-in route")
		}
		w.WriteHeader(http.StatusSeeOther)
	}))
	t.Cleanup(upstream.Close)
	server, err := mediaserver.New(mediaserver.Config{Kind: mediaserver.Jellyfin, URL: upstream.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer server.CloseIdleConnections()
	_, passwordErr := server.AuthenticateByName(t.Context(), "dana", password)
	plex, err := mediaserver.New(mediaserver.Config{
		Kind: mediaserver.Plex, URL: upstream.URL, PlexTVOrigin: upstream.URL, MachineIdentifier: "fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer plex.CloseIdleConnections()
	_, tokenErr := plex.VerifyPlex(t.Context(), token)
	if !errors.Is(passwordErr, mediaserver.ErrUnavailable) || !errors.Is(tokenErr, mediaserver.ErrUnavailable) ||
		post.Load() != 1 || get.Load() != 1 || logs.Len() == 0 {
		t.Fatal("expected one failed request per sign-in and outbound diagnostics")
	}
	for _, secret := range []string{password, token} {
		if strings.Contains(passwordErr.Error()+tokenErr.Error()+logs.String(), secret) {
			t.Fatal("sign-in errors or logs contain a credential")
		}
	}
}
