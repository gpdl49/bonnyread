package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestLivezURL(t *testing.T) {
	for listen, want := range map[string]string{
		"127.0.0.1:7979": "http://127.0.0.1:7979/livez",
		"0.0.0.0:7979":   "http://127.0.0.1:7979/livez",
		":7979":          "http://127.0.0.1:7979/livez",
		"[::]:7979":      "http://[::1]:7979/livez",
		"[::1]:8080":     "http://[::1]:8080/livez",
	} {
		got, err := livezURL(listen)
		if err != nil || got != want {
			t.Errorf("livezURL(%q) = %q, %v; want %q", listen, got, err, want)
		}
	}
	for _, listen := range []string{"", "7979", "host"} {
		if _, err := livezURL(listen); err == nil {
			t.Errorf("livezURL(%q) succeeded", listen)
		}
	}
}

func TestHealthcheckCommand(t *testing.T) {
	status := http.StatusNoContent
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/livez" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
	}))
	defer server.Close()
	t.Setenv("BONNYREAD_HTTP_ADDR", server.Listener.Addr().String())
	ctx := context.Background()
	if err := run(ctx, []string{"healthcheck"}); err != nil {
		t.Fatalf("healthy server: %v", err)
	}
	if err := run(ctx, []string{"healthcheck", "extra"}); err == nil {
		t.Fatal("extra argument accepted")
	}
	status = http.StatusServiceUnavailable
	if err := run(ctx, []string{"healthcheck"}); err == nil {
		t.Fatal("unhealthy server reported healthy")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := listener.Addr().String()
	listener.Close()
	t.Setenv("BONNYREAD_HTTP_ADDR", closed)
	if err := run(ctx, []string{"healthcheck"}); err == nil {
		t.Fatal("closed port reported healthy")
	}
}

func TestStateDirectoryFromDataDir(t *testing.T) {
	data := t.TempDir()
	t.Setenv("BONNYREAD_STATE_DIR", "")
	t.Setenv("BONNYREAD_DATA_DIR", data)
	if got, want := stateDirectory(), filepath.Join(data, "state"); got != want {
		t.Fatalf("stateDirectory() = %q, want %q", got, want)
	}
	t.Setenv("BONNYREAD_STATE_DIR", "/explicit")
	if got := stateDirectory(); got != "/explicit" {
		t.Fatalf("explicit state directory ignored: %q", got)
	}
	t.Setenv("BONNYREAD_DATA_DIR", "")
	t.Setenv("BONNYREAD_STATE_DIR", "")
	if got := stateDirectory(); got != "./state" {
		t.Fatalf("default state directory = %q", got)
	}
}
