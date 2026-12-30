//go:build linux || darwin

package main

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupURLCommand(t *testing.T) {
	dir, err := os.MkdirTemp("", "br-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "br.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	status := http.StatusOK
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/local/setup-url" || r.URL.RawQuery != "" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"url":"https://media.example/setup#t=fixture"}`))
		} else {
			_, _ = w.Write([]byte(`{"code":"not_found","detail":"Owner setup is already complete."}`))
		}
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	t.Setenv("BONNYREAD_LOCAL_ENDPOINT", path)

	var out bytes.Buffer
	if err := runSetupURL(t.Context(), nil, &out); err != nil || out.String() != "https://media.example/setup#t=fixture\n" {
		t.Fatalf("setup-url printed %q, %v", out.String(), err)
	}
	status = http.StatusNotFound
	out.Reset()
	if err := runSetupURL(t.Context(), nil, &out); err == nil || !strings.Contains(err.Error(), "already complete") || out.Len() != 0 {
		t.Fatalf("setup-url after setup: %q, %v", out.String(), err)
	}
	if err := runSetupURL(t.Context(), []string{"extra"}, &out); err == nil {
		t.Fatal("accepted extra arguments")
	}
}
