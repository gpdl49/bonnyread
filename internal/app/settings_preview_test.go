package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func TestSettingsPreviewDispatch(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/settings-preview/radarr.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	const secret = "fixture-preview-key-do-not-return"
	const connectionSecret = "fixture-connection-key-do-not-return"
	var unauthorized atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-Api-Key") != secret || r.URL.RawQuery != "" {
			t.Error("preview request did not use the configured read-only header contract")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if unauthorized.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(secret))
			return
		}
		body, ok := fixture[r.URL.Path]
		if !ok {
			t.Errorf("unexpected settings resource %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.ReplaceAll(string(body), "REDACTED", connectionSecret)))
	}))
	defer server.Close()

	app := &App{}
	if err := app.setupSettingsPreview(Config{RadarrPreview: SettingsPreviewSource{Origin: server.URL, Key: secret}}); err != nil {
		t.Fatal(err)
	}
	call := httpapi.Call{Operation: "previewSettings", SettingsSource: gen.Radarr}
	first, err := app.Execute(context.Background(), call)
	if err != nil || first.Status != http.StatusOK {
		t.Fatalf("preview status=%d err=%v", first.Status, err)
	}
	var preview gen.SettingsPreview
	if err := json.Unmarshal(first.Body, &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Source != gen.Radarr || preview.Version != "6.4.4.10684" || len(preview.Fields) == 0 || len(preview.Issues) != 0 {
		t.Fatal("preview did not contain the mapped Radarr fixture")
	}
	second, err := app.Execute(context.Background(), call)
	if err != nil || string(first.Body) != string(second.Body) {
		t.Fatal("preview changed between identical upstream responses")
	}
	if strings.Contains(string(first.Body), secret) || strings.Contains(string(first.Body), connectionSecret) {
		t.Fatal("preview exposed a credential field's input value")
	}

	for _, tc := range []struct {
		source gen.SettingsSource
		status int
		code   string
	}{
		{gen.Radarr, http.StatusBadGateway, "upstream_auth_failed"},
		{gen.Sonarr, http.StatusServiceUnavailable, "source_unavailable"},
	} {
		unauthorized.Store(true)
		call.SettingsSource = tc.source
		reply, err := app.Execute(context.Background(), call)
		p, ok := err.(*httpapi.Problem)
		if !ok || p.Status != tc.status || p.Code != tc.code || len(reply.Body) != 0 || strings.Contains(p.Detail, secret) {
			t.Fatalf("unexpected preview problem for %s", tc.source)
		}
	}
}
