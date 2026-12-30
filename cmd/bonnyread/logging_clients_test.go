package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/rssfeed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/deluge"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/transmission"
	"github.com/gpdl49/bonnyread/internal/domain/identity/oidc"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/xem"
	"github.com/gpdl49/bonnyread/internal/platform/logging"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/notify"
)

func requireClient[T any](t *testing.T, create func() (T, error)) T {
	t.Helper()
	client, err := create()
	if err != nil {
		t.Fatalf("could not construct fixture client (%T)", err)
	}
	return client
}

func TestClientErrors(t *testing.T) {
	const credential = "fixture-client-secret"
	metrics.Secrets.Add(credential, "fixture-registered-secret")
	var body strings.Builder
	var secrets []string
	for _, shape := range shapes {
		fmt.Fprintln(&body, shape.value)
		secrets = append(secrets, shape.hide...)
	}
	secrets = append(secrets, credential)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, body.String(), http.StatusBadRequest)
	}))
	defer upstream.Close()
	ctx := t.Context()

	clients := []struct {
		name string
		fail func(*testing.T) error
	}{
		{"Deluge", func(t *testing.T) error {
			c := requireClient(t, func() (*deluge.Client, error) { return deluge.New(upstream.URL) })
			defer c.CloseIdleConnections()
			_, err := c.Login(ctx, credential)
			return err
		}},
		{"NZBFast", func(t *testing.T) error {
			c := requireClient(t, func() (*nzbfast.Client, error) { return nzbfast.New(upstream.URL, credential) })
			return c.CheckVersion(ctx)
		}},
		{"qBittorrent", func(t *testing.T) error {
			c := requireClient(t, func() (*qbittorrent.Client, error) {
				return qbittorrent.New(qbittorrent.Config{URL: upstream.URL, Mode: qbittorrent.Bearer, Secret: credential})
			})
			defer c.CloseIdleConnections()
			_, err := c.Version(ctx)
			return err
		}},
		{"rTorrent", func(t *testing.T) error {
			c := requireClient(t, func() (*rtorrent.Client, error) {
				return rtorrent.New(upstream.URL+"/RPC2", "fixture", credential)
			})
			defer c.CloseIdleConnections()
			return c.Negotiate(ctx)
		}},
		{"Transmission", func(t *testing.T) error {
			c := requireClient(t, func() (*transmission.Client, error) {
				return transmission.New(transmission.Config{URL: upstream.URL, User: "fixture", Secret: credential})
			})
			defer c.CloseIdleConnections()
			_, err := c.Version(ctx)
			return err
		}},
		{"Newznab", func(t *testing.T) error {
			c := requireClient(t, func() (*acquisition.IndexerClient, error) {
				return acquisition.NewIndexer(upstream.URL, credential)
			})
			defer c.CloseIdleConnections()
			_, err := c.Capabilities(ctx)
			return err
		}},
		{"RSS", func(t *testing.T) error {
			c := requireClient(t, func() (*rssfeed.Client, error) {
				base, _ := url.Parse(upstream.URL)
				return rssfeed.New(rssfeed.Config{Base: base, HTTP: upstream.Client(),
					Settings: map[string]string{rssfeed.SettingURL: upstream.URL + "/feed?passkey=" + credential}})
			})
			return c.Test(ctx)
		}},
		{"TMDb", func(t *testing.T) error {
			c := requireClient(t, func() (*tmdb.Client, error) {
				return tmdb.New(tmdb.Config{Origin: upstream.URL, Credentials: func(context.Context) (string, error) {
					return credential, nil
				}})
			})
			_, err := c.SearchMovies(ctx, "Fixture", 2026, 1)
			return err
		}},
		{"TVDB", func(t *testing.T) error {
			c := requireClient(t, func() (*tvdb.Client, error) {
				return tvdb.New(tvdb.Config{Origin: upstream.URL, Tokens: &tvdb.MemoryTokenStore{}, Credentials: func(context.Context) (tvdb.Credentials, error) {
					return tvdb.Credentials{APIKey: credential}, nil
				}})
			})
			return c.Validate(ctx, tvdb.Credentials{APIKey: credential})
		}},
		{"TheXEM", func(t *testing.T) error {
			c := requireClient(t, func() (*xem.Client, error) { return xem.New(xem.Config{Origin: upstream.URL}) })
			defer c.CloseIdleConnections()
			_, err := c.EpisodeMappings(ctx, 42)
			return err
		}},
		{"notification", func(t *testing.T) error {
			// A closed local endpoint produces a real notification HTTP
			// transport error without relying on external DNS or credentials.
			closed := httptest.NewServer(http.NotFoundHandler())
			closed.Close()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, closed.URL+"/notify?token="+credential, nil)
			if err != nil {
				t.Fatal("could not create fixture webhook request")
			}
			c := notify.NewOutboundClient()
			defer c.CloseIdleConnections()
			resp, err := c.Do(req)
			if resp != nil {
				resp.Body.Close()
			}
			return err
		}},
		{"OIDC", func(t *testing.T) error {
			c := requireClient(t, func() (*oidc.Provider, error) {
				return oidc.New(oidc.Config{Issuer: upstream.URL, ClientID: "fixture", ClientSecret: credential,
					RedirectURL: "http://127.0.0.1/callback"}, nil)
			})
			_, err := c.Discover(ctx)
			return err
		}},
	}
	for _, client := range clients {
		t.Run(client.name, func(t *testing.T) {
			err := client.fail(t)
			if err == nil {
				t.Fatal("fixture client did not return an error")
			}
			for _, terminal := range []bool{false, true} {
				var out bytes.Buffer
				logger := logging.New(&out, terminal, "test-node", nil)
				logger.Error("client failure", "error", fmt.Errorf("request failed: %w", err),
					slog.Group("upstream", "result", err))
				assertScrubbed(t, out.String(), secrets)
			}
		})
	}
}
