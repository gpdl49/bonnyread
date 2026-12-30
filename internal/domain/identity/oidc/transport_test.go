package oidc_test

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/oidc"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/testproxy"
)

func writeDiscovery(w http.ResponseWriter, issuer, tokenEndpoint string) {
	_ = json.NewEncoder(w).Encode(oidc.Metadata{
		Issuer: issuer, AuthorizationEndpoint: issuer + "/authorize",
		TokenEndpoint: tokenEndpoint, JWKSURI: issuer + "/jwks",
	})
}

func TestConfiguredEgress(t *testing.T) {
	target := testproxy.BlockedTarget(t)
	issuer := "http://" + target
	config := oidc.Config{Issuer: issuer, ClientID: "fixture"}
	check := func(t *testing.T) error {
		t.Helper()
		p, err := oidc.New(config, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer p.CloseIdleConnections()
		_, err = p.Discover(t.Context())
		return err
	}
	if err := check(t); !errors.Is(err, oidc.ErrUnavailable) {
		t.Fatalf("direct discovery: %v", err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			t.Error("unexpected discovery route")
		}
		writeDiscovery(w, issuer, issuer+"/token")
	}))
	t.Cleanup(upstream.Close)
	for _, kind := range []string{"http", "socks5"} {
		t.Run(kind, func(t *testing.T) {
			config.Proxy = &httpx.Proxy{Kind: kind, URL: testproxy.New(t, kind, target, upstream.Listener.Addr().String())}
			if err := check(t); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCustomCA(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		issuer := "https://" + r.Host
		writeDiscovery(w, issuer, issuer+"/token")
	}))
	t.Cleanup(upstream.Close)
	config := oidc.Config{Issuer: upstream.URL, ClientID: "fixture"}
	untrusted, err := oidc.New(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer untrusted.CloseIdleConnections()
	if _, err := untrusted.Discover(t.Context()); !errors.Is(err, oidc.ErrUnavailable) {
		t.Fatalf("discovery accepted an untrusted CA: %v", err)
	}
	config.CACertificates = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: upstream.Certificate().Raw}))
	trusted, err := oidc.New(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer trusted.CloseIdleConnections()
	if _, err := trusted.Discover(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestExchangeDoesNotReplayOrExposeCredentials(t *testing.T) {
	const secret, code, verifier, token = "OIDC-CLIENT-SECRET-2571", "OIDC-CODE-1580", "OIDC-PKCE-09132", "OIDC-TOKEN-179048"
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var exchanges atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			issuer := "http://" + r.Host
			writeDiscovery(w, issuer, issuer+"/token?access_token="+token)
		case "/token":
			exchanges.Add(1)
			_, password, ok := r.BasicAuth()
			if err := r.ParseForm(); err != nil || !ok || password != secret ||
				r.PostForm.Get("code") != code || r.PostForm.Get("code_verifier") != verifier {
				t.Error("incorrect token request")
			}
			// Invalid Location makes net/http return a wrapped URL error.
			w.Header().Set("Location", fmt.Sprintf("%%zz%s-%s-%s-%s", secret, code, verifier, token))
			w.WriteHeader(http.StatusSeeOther)
		default:
			t.Error("unexpected route")
		}
	}))
	t.Cleanup(upstream.Close)
	provider, err := oidc.New(oidc.Config{Issuer: upstream.URL, ClientID: "fixture", ClientSecret: secret}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer provider.CloseIdleConnections()
	_, err = provider.Exchange(t.Context(), code, oidc.PKCE{Verifier: verifier}, nil)
	if err == nil || exchanges.Load() != 1 || logs.Len() == 0 {
		t.Fatal("expected one failed exchange and outbound diagnostics")
	}
	for _, value := range []string{secret, code, verifier, token} {
		for cause := err; cause != nil; cause = errors.Unwrap(cause) {
			if strings.Contains(cause.Error(), value) {
				t.Fatal("exchange error contains a credential")
			}
		}
		if strings.Contains(logs.String(), value) {
			t.Fatal("exchange logs contain a credential")
		}
	}
}
