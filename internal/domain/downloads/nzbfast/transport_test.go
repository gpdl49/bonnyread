package nzbfast

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/testproxy"
)

func TestEgressChange(t *testing.T) {
	target := testproxy.BlockedTarget(t)
	const key = "NZBFAST-API-KEY-58274"
	var proxy *httpx.Proxy
	var revision string
	client, err := NewWithEgress("http://"+target, key, func(context.Context) (*httpx.Proxy, string, error) {
		return proxy, revision, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CheckVersion(t.Context()); err == nil {
		t.Fatal("direct access unexpectedly succeeded")
	}
	for _, kind := range []string{"http", "socks5"} {
		t.Run(kind, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Api-Key") != key || r.URL.Query().Get("mode") != "version" {
					t.Error("unexpected NZBFast request")
				}
				fmt.Fprintf(w, `{"nzbfast":%q}`, Version)
			}))
			t.Cleanup(upstream.Close)
			proxy = &httpx.Proxy{Kind: kind, URL: testproxy.New(t, kind, target, upstream.Listener.Addr().String())}
			revision = kind
			if err := client.CheckVersion(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.http.CloseIdleConnections)
		})
	}
	proxy, revision = nil, "direct"
	if err := client.CheckVersion(t.Context()); err == nil {
		t.Fatal("client kept using the previous proxy")
	}
}

func TestAddFailureClassesAndRedaction(t *testing.T) {
	const marker = "018f29b0-7a50-7afe-aada-7a1bee152001"
	const key, user, password = "NZBFAST-API-KEY-125872", "PROXY-USER-59132", "PROXY-PASS-825902"
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	for _, tc := range []struct {
		name string
		body string
		code int
		want error
	}{
		{"refused", `{"status":false,"error":"` + key + `"}`, http.StatusOK, ErrRejected},
		{"missing receipt", `{"status":true}`, http.StatusOK, ErrUncertain},
		{"malformed", key, http.StatusOK, ErrUncertain},
		{"HTTP refusal", key, http.StatusForbidden, ErrUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(upstream.Close)
			client, err := New(upstream.URL, key)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Add(t.Context(), marker, []byte("<nzb/>")); !errors.Is(err, tc.want) {
				t.Fatalf("add error was not classified as %v", tc.want)
			} else if strings.Contains(err.Error(), key) {
				t.Fatal("add error contains the API key")
			}
		})
	}

	proxyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Header.Get("Proxy-Authorization") == "" {
			t.Error("expected an authenticated CONNECT")
		}
		w.WriteHeader(http.StatusProxyAuthRequired)
		fmt.Fprint(w, user+":"+password)
	}))
	t.Cleanup(proxyServer.Close)
	client, err := NewWithEgress("http://127.0.0.1:0", key, func(context.Context) (*httpx.Proxy, string, error) {
		return &httpx.Proxy{Kind: "http", URL: proxyServer.URL, Username: user, Password: password}, "proxy", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Add(t.Context(), marker, []byte("<nzb/>"))
	if !errors.Is(err, ErrUncertain) || logs.Len() == 0 {
		t.Fatal("expected an uncertain add and outbound diagnostics")
	}
	for _, secret := range []string{key, user, password} {
		if strings.Contains(err.Error()+logs.String(), secret) {
			t.Fatal("add error or logs contain a credential")
		}
	}
}

func TestSystemTLSRoots(t *testing.T) {
	// Go loads system roots once per process. Use a fresh process to exercise
	// Linux's SSL_CERT_FILE without altering the parent or system trust store.
	const fixtureOrigin = "BONNYREAD_TEST_NZBFAST_TLS_ORIGIN"
	if origin := os.Getenv(fixtureOrigin); origin != "" {
		client, err := New(origin, "fixture-key")
		if err != nil {
			t.Fatal(err)
		}
		if err := client.CheckVersion(t.Context()); err != nil {
			t.Fatal(err)
		}
		return
	}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"nzbfast":%q}`, Version)
	}))
	t.Cleanup(upstream.Close)
	client, err := New(upstream.URL, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.CheckVersion(t.Context()); err == nil {
		t.Fatal("untrusted TLS certificate accepted")
	}
	if runtime.GOOS != "linux" {
		return // SSL_CERT_FILE is the system trust mechanism exercised in Linux CI.
	}
	dir := t.TempDir()
	bundle := filepath.Join(dir, "roots.pem")
	if err := os.WriteFile(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: upstream.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestSystemTLSRoots$")
	cmd.Env = append(cmd.Environ(), fixtureOrigin+"="+upstream.URL, "SSL_CERT_FILE="+bundle, "SSL_CERT_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("TLS with the fixture in system trust: %v\n%s", err, out)
	}
}
