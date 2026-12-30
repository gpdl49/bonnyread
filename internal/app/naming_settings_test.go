package app

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

func TestNamingRadarrSettingsImport(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/settings-preview/radarr.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	const apiKey = "synthetic-radarr-key-withhold-this-value"
	const fieldKey = "synthetic-indexer-key-withhold-this-value"
	const namingKey = "synthetic-naming-key-withhold-this-value"
	var mu sync.Mutex
	var namingResponse []byte
	var visits int
	setResponse := func(format any, replace bool, folder, file string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		namingResponse, err = json.Marshal(map[string]any{
			"colonReplacementFormat": format, "replaceIllegalCharacters": replace, "renameMovies": false,
			"movieFolderFormat": folder, "standardMovieFormat": file, "apiKey": namingKey,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("X-Api-Key") != apiKey || r.URL.RawQuery != "" {
			t.Error("settings import request did not use the configured read-only API-key header")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v3/config/naming" {
			mu.Lock()
			defer mu.Unlock()
			visits++
			_, _ = w.Write(namingResponse)
			return
		}
		body, ok := fixture[r.URL.Path]
		if !ok {
			t.Errorf("unexpected Radarr resource %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(strings.ReplaceAll(string(body), "REDACTED", fieldKey)))
	}))
	defer server.Close()

	var logs bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(logger)
	core, config := openNamingTestApp(t, SettingsPreviewSource{Origin: server.URL, Key: apiKey}, false)
	send := namingRequest(t, core, config)
	const route = "naming/schemes/from-settings-preview"
	const folder = "{Movie CleanTitle} ({Release Year}) {tmdb-{TmdbId}}"
	const file = "{Movie Title:JP|FR} ({Release Year}) {Quality Full}"
	checkSecrets := func(data string) {
		t.Helper()
		for _, secret := range []string{apiKey, fieldKey, namingKey} {
			if strings.Contains(strings.ToLower(data), strings.ToLower(secret)) {
				t.Fatal("naming settings import leaked a source credential")
			}
		}
	}

	setResponse("unrecognized", true, folder+" "+fieldKey, file+" "+apiKey+" "+namingKey)
	denied := send("POST", route, gen.NamingSchemeFromPreview{Name: "Requires review"}, "", 422)
	checkSecrets(denied.Body.String())
	p := checkNamingProblem(t, denied, "naming_fields_manual")
	if p.Fields == nil || len(*p.Fields) != 5 {
		t.Fatalf("manual response = %+v", p)
	}
	for _, i := range []int{0, 1, 4} {
		if (*p.Fields)[i].Status != gen.NamingFieldManual {
			t.Fatalf("expected manual field at index %d in %+v", i, *p.Fields)
		}
	}
	assertNoNamingWrites(t, t.Context(), core)

	accept := true
	fallback := send("POST", route, gen.NamingSchemeFromPreview{Name: "Accepted defaults", AcceptDefaults: &accept}, "", 201)
	checkSecrets(fallback.Body.String())
	defaulted := namingBody[gen.NamingSchemeImport](t, fallback)
	for _, i := range []int{0, 1, 4} {
		if defaulted.Fields[i].Status != gen.NamingFieldDefaulted {
			t.Fatalf("expected defaulted field at index %d in %+v", i, defaulted.Fields)
		}
	}
	if defaulted.Scheme.Templates != httpapi.NamingSchemeToWire(namingsvc.BuiltinMovieScheme()).Templates || defaulted.Scheme.Options.Rename {
		t.Fatalf("defaulted scheme = %+v", defaulted.Scheme)
	}

	for _, tc := range []struct {
		name, value string
		replacement any
		replace     bool
	}{
		{"Delete", "delete", 0, true},
		{"Dash", "dash", "dash", true},
		{"Space dash", "space_dash", "spaceDash", true},
		{"Space dash space", "space_dash_space", "spaceDashSpace", true},
		{"Smart", "smart", 4, true},
		{"Disabled replacement", "delete", "smart", false},
	} {
		setResponse(tc.replacement, tc.replace, folder, file)
		response := send("POST", route, gen.NamingSchemeFromPreview{Name: tc.name}, "", 201)
		checkSecrets(response.Body.String())
		if response.Header().Get("ETag") != `"1"` {
			t.Fatalf("settings import ETag = %q", response.Header().Get("ETag"))
		}
		got := namingBody[gen.NamingSchemeImport](t, response)
		source := got.Scheme.SourcePreset
		if source == nil || source.OriginHost == nil || *source.OriginHost != "127.0.0.1" ||
			source.AppVersion == nil || *source.AppVersion != "6.4.4.10684" || source.CapturedAt == nil ||
			source.Source != gen.RadarrSettingsPreview || got.Scheme.Templates != (gen.NamingTemplates{ContainerFolder: folder, File: file}) {
			t.Fatalf("mapped scheme %s = %+v", tc.name, got.Scheme)
		}
		if string(got.Scheme.Options.ColonMode) != tc.value || got.Scheme.Options.Rename ||
			(got.Scheme.Options.IllegalMode == gen.NamingOptionsIllegalModeReplace) != tc.replace {
			t.Fatalf("mapped options %s = %+v", tc.name, got.Scheme.Options)
		}
		for _, field := range got.Fields {
			if field.Status != gen.NamingFieldMapped {
				t.Fatalf("unmapped supported input %s = %+v", tc.name, field)
			}
		}
		stored, err := core.GetNamingScheme(t.Context(), got.Scheme.Id)
		if err != nil || !reflect.DeepEqual(stored, got.Scheme) {
			t.Fatalf("stored preset %s differed from the response: %v", tc.name, err)
		}
	}
	mu.Lock()
	if visits != 8 {
		t.Errorf("naming endpoint visits = %d, want 8 fresh requests", visits)
	}
	mu.Unlock()
	rows, err := core.store.Catalog.NamingScheme.Query().All(t.Context())
	if err != nil || len(rows) != 7 {
		t.Fatalf("stored presets: %d, %v", len(rows), err)
	}
	persisted, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	checkSecrets(string(persisted))
	checkSecrets(logs.String())
}
