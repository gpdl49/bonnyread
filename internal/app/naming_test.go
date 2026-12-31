package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
)

const namingTestOrigin = "https://bonnyread.example"

func openNamingTestApp(t *testing.T, upstream SettingsPreviewSource, adoption bool) (*App, Config) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config := Config{
		StateDir: filepath.Join(root, "state"), DownloadDir: filepath.Join(root, "downloads"), LibraryDir: filepath.Join(root, "library"),
		IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture-indexer",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader",
		OwnerName: "fixture-owner", OwnerPasswordFile: filepath.Join(root, "owner"), RadarrPreview: upstream,
	}
	dirs := []string{config.DownloadDir, config.LibraryDir}
	if adoption {
		config.AdoptionRoots = []string{filepath.Join(root, "adoption")}
		dirs = append(dirs, config.AdoptionRoots...)
	}
	for _, dir := range dirs {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(config.OwnerPasswordFile, []byte("fixture testing password"), 0600); err != nil {
		t.Fatal(err)
	}
	core, err := Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := core.Close(); err != nil {
			t.Error(err)
		}
	})
	return core, config
}

func namingRequest(t *testing.T, core *App, config Config) func(string, string, any, string, int) *httptest.ResponseRecorder {
	t.Helper()
	handler, err := httpapi.New(core, namingTestOrigin)
	if err != nil {
		t.Fatal(err)
	}
	session, err := core.Login(t.Context(), config.OwnerName, "fixture testing password")
	if err != nil {
		t.Fatal(err)
	}
	return func(method, path string, body any, tag string, status int) *httptest.ResponseRecorder {
		t.Helper()
		var raw []byte
		if body != nil {
			var err error
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		request := httptest.NewRequest(method, "/api/v1/"+path, bytes.NewReader(raw))
		request.AddCookie(&http.Cookie{Name: "__Host-br_session", Value: session.Token})
		request.Header.Set("Origin", namingTestOrigin)
		if body != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		if tag != "" {
			request.Header.Set("If-Match", tag)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != status {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, recorder.Code, status, recorder.Body)
		}
		return recorder
	}
}

func namingBody[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var body T
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func namingInput(name string) gen.NamingSchemeInput {
	def := httpapi.NamingSchemeToWire(namingsvc.BuiltinMovieScheme())
	return gen.NamingSchemeInput{Name: name, Templates: def.Templates, Options: def.Options}
}

func checkNamingProblem(t *testing.T, response *httptest.ResponseRecorder, code gen.ProblemCode) gen.Problem {
	t.Helper()
	got := namingBody[gen.Problem](t, response)
	if got.Code != code || got.Status != response.Code || response.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("problem = %+v, want %s", got, code)
	}
	return got
}

func TestNamingSchemesHTTP(t *testing.T) {
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, false)
	send := namingRequest(t, core, config)
	const schemes = "naming/schemes"
	const assignment = "naming/assignment"

	initial := namingBody[gen.NamingAssignment](t, send("GET", assignment, nil, "", 200))
	if !initial.SchemeId.IsNull() || initial.EffectiveSchemeId != namingsvc.BuiltinMovieSchemeID {
		t.Fatalf("initial assignment = %+v", initial)
	}
	builtin := send("GET", schemes+"/"+namingsvc.BuiltinMovieSchemeID, nil, "", 200)
	if !namingBody[gen.NamingScheme](t, builtin).Builtin || builtin.Header().Get("ETag") != `"1"` {
		t.Fatalf("built-in = %s %v", builtin.Body, builtin.Header())
	}

	input := namingInput("Zeta")
	bad := input
	bad.Templates.ContainerFolder = "{Quality Full}"
	bad.Templates.File = "{Movie Title}"
	got := checkNamingProblem(t, send("POST", schemes, bad, "", 422), "invalid_naming_scheme")
	if got.Issues == nil || len(*got.Issues) != 3 {
		t.Fatalf("validation issues = %+v", got)
	}
	custom := "[|]"
	bad = input
	bad.Options.ColonMode, bad.Options.ColonCustom = gen.NamingOptionsColonModeCustom, &custom
	got = checkNamingProblem(t, send("POST", schemes, bad, "", 422), "invalid_naming_scheme")
	if got.Issues == nil || len(*got.Issues) != 1 || *(*got.Issues)[0].Field != gen.Options {
		t.Fatalf("options issues = %+v", got)
	}
	checkNamingProblem(t, send("POST", schemes+"/from-settings-preview", map[string]string{"name": "Preset"}, "", 503), "source_unavailable")

	created := send("POST", schemes, input, "", 201)
	scheme := namingBody[gen.NamingScheme](t, created)
	if scheme.Name != input.Name || !strings.HasPrefix(scheme.Id, "ns_") || scheme.Builtin ||
		scheme.Templates != input.Templates || created.Header().Get("ETag") != `"1"` {
		t.Fatalf("created = %+v, ETag %q", scheme, created.Header().Get("ETag"))
	}
	other := namingBody[gen.NamingScheme](t, send("POST", schemes, namingInput("Alpha"), "", 201))
	list := namingBody[gen.NamingSchemes](t, send("GET", schemes, nil, "", 200))
	if len(list.Schemes) != 3 || !list.Schemes[0].Builtin || list.Schemes[1].Id != other.Id || list.Schemes[2].Id != scheme.Id {
		t.Fatalf("list order = %+v", list.Schemes)
	}

	checkNamingProblem(t, send("POST", schemes, input, "", 409), "conflict")
	resource := schemes + "/" + scheme.Id
	checkNamingProblem(t, send("PUT", resource, namingInput("Alpha"), `"1"`, 409), "conflict")
	checkNamingProblem(t, send("PUT", resource, bad, `"1"`, 422), "invalid_naming_scheme")
	checkNamingProblem(t, send("PUT", resource, input, `W/"1"`, 412), "precondition_failed")
	checkNamingProblem(t, send("PUT", resource, input, "", 400), "validation_failed")
	checkNamingProblem(t, send("PUT", schemes+"/"+namingsvc.BuiltinMovieSchemeID, input, `"1"`, 405), "method_not_allowed")
	checkNamingProblem(t, send("DELETE", schemes+"/"+namingsvc.BuiltinMovieSchemeID, nil, "", 405), "method_not_allowed")
	checkNamingProblem(t, send("GET", schemes+"/unknown", nil, "", 404), "not_found")
	checkNamingProblem(t, send("PUT", schemes+"/unknown", input, `"1"`, 404), "not_found")
	checkNamingProblem(t, send("DELETE", schemes+"/unknown", nil, "", 404), "not_found")
	checkNamingProblem(t, send("PUT", assignment, map[string]string{"schemeId": "unknown"}, "", 422), "validation_failed")

	input.Templates.File = "{Movie Title} ({Release Year}) Remastered"
	replaced := send("PUT", resource, input, `"1"`, 200)
	if replaced.Header().Get("ETag") != `"2"` || namingBody[gen.NamingScheme](t, replaced).Version != 2 {
		t.Fatalf("replacement = %s %v", replaced.Body, replaced.Header())
	}
	checkNamingProblem(t, send("PUT", resource, input, `"1"`, 412), "precondition_failed")

	selected := namingBody[gen.NamingAssignment](t, send("PUT", assignment, map[string]string{"schemeId": scheme.Id}, "", 200))
	if id, err := selected.SchemeId.Get(); id != scheme.Id || err != nil || selected.EffectiveSchemeId != scheme.Id {
		t.Fatalf("selected = %+v, err %v", selected, err)
	}
	checkNamingProblem(t, send("DELETE", resource, nil, "", 409), "naming_scheme_assigned")
	plan := namingBody[gen.RenamePlan](t, send("GET", "naming/rename-plan", nil, "", 200))
	if plan.SchemeId != scheme.Id || plan.Entries == nil || len(plan.Entries) != 0 {
		t.Fatalf("new rename plan = %+v", plan)
	}
	reset := namingBody[gen.NamingAssignment](t, send("PUT", assignment, map[string]any{"schemeId": nil}, "", 200))
	if !reset.SchemeId.IsNull() || reset.EffectiveSchemeId != namingsvc.BuiltinMovieSchemeID {
		t.Fatalf("reset = %+v", reset)
	}
	if deleted := send("DELETE", resource, nil, "", 204); deleted.Body.Len() != 0 {
		t.Fatalf("delete body = %s", deleted.Body)
	}
	checkNamingProblem(t, send("GET", resource, nil, "", 404), "not_found")

	var wantEvents = []gen.NamingEvent{
		{Type: gen.SchemeCreated, SchemeId: scheme.Id, Version: 1},
		{Type: gen.SchemeCreated, SchemeId: other.Id, Version: 1},
		{Type: gen.SchemeUpdated, SchemeId: scheme.Id, Version: 2},
		{Type: gen.AssignmentUpdated, SchemeId: scheme.Id, Version: 2},
		{Type: gen.AssignmentUpdated, SchemeId: namingsvc.BuiltinMovieSchemeID, Version: 1},
		{Type: gen.SchemeDeleted, SchemeId: scheme.Id, Version: 2},
	}
	rows, err := core.EventsAfter(t.Context(), 0, 100)
	rows = slices.DeleteFunc(rows, func(row httpapi.Event) bool { return row.Topic == "root_folders" })
	if err != nil || len(rows) != len(wantEvents) {
		t.Fatalf("outbox count = %d, err %v", len(rows), err)
	}
	for i, row := range rows {
		want, _ := json.Marshal(wantEvents[i])
		// Decode to compare keys irrespective of SQLite JSON formatting.
		var got, expected map[string]any
		_ = json.Unmarshal(row.Data, &got)
		_ = json.Unmarshal(want, &expected)
		if row.Topic != "naming" || row.Type != string(wantEvents[i].Type) || !reflect.DeepEqual(got, expected) {
			t.Fatalf("outbox row = %s/%s %s, want %s", row.Topic, row.Type, row.Data, want)
		}
	}
}

func TestNamingConcurrentWrites(t *testing.T) {
	core, _ := openNamingTestApp(t, SettingsPreviewSource{}, false)
	ctx := t.Context()
	input := namingInput("Concurrent")
	scheme, err := core.CreateNamingScheme(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	race := func(first, second func() error) [2]error {
		start := make(chan struct{})
		var errors [2]error
		var workers sync.WaitGroup
		for index, run := range []func() error{first, second} {
			workers.Go(func() {
				<-start
				errors[index] = run()
			})
		}
		close(start)
		workers.Wait()
		return errors
	}
	replace := func() error {
		_, err := core.ReplaceNamingScheme(ctx, scheme.Id, `"1"`, input)
		return err
	}
	results := race(replace, replace)
	if results[0] != nil {
		results[0], results[1] = results[1], results[0]
	}
	assertNamingFailure(t, results[1], 412, "precondition_failed")
	if results[0] != nil {
		t.Fatalf("replace race had no winner: %v", results)
	}
	current, err := core.GetNamingScheme(ctx, scheme.Id)
	if err != nil || current.Version != 2 {
		t.Fatalf("version = %d, err %v", current.Version, err)
	}

	for range 8 {
		candidate, err := core.CreateNamingScheme(ctx, namingInput("Assignment race"))
		if err != nil {
			t.Fatal(err)
		}
		results := race(func() error {
			_, err := core.SetNamingAssignment(ctx, "", gen.NamingAssignmentInput{SchemeId: nullable.NewNullableWithValue(candidate.Id)})
			return err
		}, func() error {
			return core.DeleteNamingScheme(ctx, candidate.Id)
		})
		selected, err := core.GetNamingAssignment(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		if results[0] == nil {
			assertNamingFailure(t, results[1], 409, "naming_scheme_assigned")
			if selected.EffectiveSchemeId != candidate.Id {
				t.Fatal("assignment winner was not persisted")
			}
			if _, err := core.SetNamingAssignment(ctx, "", gen.NamingAssignmentInput{SchemeId: nullable.NewNullNullable[string]()}); err != nil {
				t.Fatal(err)
			}
			if err := core.DeleteNamingScheme(ctx, candidate.Id); err != nil {
				t.Fatal(err)
			}
		} else {
			assertNamingFailure(t, results[0], 422, "validation_failed")
			if results[1] != nil || !selected.SchemeId.IsNull() {
				t.Fatalf("delete winner left an assignment: %v %+v", results, selected)
			}
		}
	}
}

func assertNamingFailure(t *testing.T, err error, status int, code string) {
	t.Helper()
	var p *httpapi.Problem
	if !errors.As(err, &p) || p.Status != status || p.Code != code {
		t.Fatalf("error = %v, want %d %s", err, status, code)
	}
}

func TestPublishedNamingPresetsRoundTrip(t *testing.T) {
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, false)
	send := namingRequest(t, core, config)
	raw, err := os.ReadFile("../domain/naming/testdata/presets.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Presets []struct{ Name, Slot, Template string }
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Presets) == 0 {
		t.Fatalf("could not load published presets: %v", err)
	}
	for _, preset := range fixture.Presets {
		t.Run(preset.Name, func(t *testing.T) {
			input := namingInput(preset.Name)
			if preset.Slot == "container_folder" {
				input.Templates.ContainerFolder = preset.Template
			} else {
				input.Templates.File = preset.Template
			}
			scheme := namingBody[gen.NamingScheme](t, send("POST", "naming/schemes", input, "", 201))
			scheme = namingBody[gen.NamingScheme](t, send("GET", "naming/schemes/"+scheme.Id, nil, "", 200))
			if scheme.Name != input.Name || scheme.Templates != input.Templates || !reflect.DeepEqual(scheme.Options, input.Options) {
				t.Fatalf("changed preset %s: %+v", preset.Name, scheme)
			}
		})
	}
}

func TestNamingPreviewReadOnly(t *testing.T) {
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, false)
	send := namingRequest(t, core, config)
	ctx := t.Context()
	library, err := libraryroots.DefaultMovieRoot(ctx, core.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 22 {
		title := "Catalog Movie " + strconv.Itoa(i)
		newTestMovie(t, core.store, moviecatalog.MovieInput{Title: title, Year: 2024,
			Placement: &moviecatalog.MoviePlacement{RootID: library.ID, Folder: title}})
	}
	input := namingInput("Preview")
	body := gen.NamingPreviewRequest{Templates: input.Templates, Options: input.Options}
	preview := namingBody[gen.NamingPreview](t, send("POST", "naming/preview", body, "", 200))
	if len(preview.Issues) != 0 || len(preview.Samples) != 22 || preview.Samples[0].Source != gen.Sample ||
		!strings.HasSuffix(preview.Samples[0].Path, ".mkv") || preview.Samples[2].Source != gen.Catalog ||
		preview.Samples[21].Title != "Catalog Movie 19" {
		t.Fatalf("preview = %+v", preview)
	}
	body.Templates.File = "{Bad Token}"
	invalid := namingBody[gen.NamingPreview](t, send("POST", "naming/preview", body, "", 200))
	if len(invalid.Issues) != 2 || len(invalid.Samples[0].Warnings) == 0 {
		t.Fatalf("invalid preview = %+v", invalid)
	}
	assertNoNamingWrites(t, ctx, core)
}

func assertNoNamingWrites(t *testing.T, ctx context.Context, core *App) {
	t.Helper()
	for name, count := range map[string]func(context.Context) (int, error){
		"schemes": core.store.Catalog.NamingScheme.Query().Count,
		"events":  core.store.Catalog.Event.Query().Count,
	} {
		if n, err := count(ctx); err != nil || n != 0 {
			t.Fatalf("unexpected %s after read-only operation: %d, err %v", name, n, err)
		}
	}
}

func TestNamingWritesRollBackWhenOutboxFails(t *testing.T) {
	core, _ := openNamingTestApp(t, SettingsPreviewSource{}, false)
	ctx := t.Context()
	scheme, err := core.CreateNamingScheme(ctx, namingInput("Keep this scheme"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.store.State.DB.ExecContext(ctx, `CREATE TRIGGER fail_naming_events BEFORE INSERT ON events
		WHEN NEW.topic = 'naming' BEGIN SELECT RAISE(ABORT, 'fixture event failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := core.CreateNamingScheme(ctx, namingInput("Do not save")); err == nil {
		t.Error("create succeeded after an outbox error")
	}
	if _, err := core.ReplaceNamingScheme(ctx, scheme.Id, `"1"`, namingInput("Do not replace")); err == nil {
		t.Error("replace succeeded after an outbox error")
	}
	if _, err := core.SetNamingAssignment(ctx, "", gen.NamingAssignmentInput{SchemeId: nullable.NewNullableWithValue(scheme.Id)}); err == nil {
		t.Error("assignment succeeded after an outbox error")
	}
	if err := core.DeleteNamingScheme(ctx, scheme.Id); err == nil {
		t.Error("delete succeeded after an outbox error")
	}
	if n, err := core.store.Catalog.NamingScheme.Query().Count(ctx); err != nil || n != 1 {
		t.Fatalf("scheme count = %d, err %v", n, err)
	}
	kept, err := core.GetNamingScheme(ctx, scheme.Id)
	if err != nil || kept.Name != scheme.Name || kept.Version != scheme.Version {
		t.Fatalf("outbox failure changed stored scheme: %+v, %v", kept, err)
	}
	assignment, err := core.GetNamingAssignment(ctx, "")
	if err != nil || !assignment.SchemeId.IsNull() {
		t.Fatalf("outbox failure changed assignment: %+v, %v", assignment, err)
	}
}

// TV schemes are listed, created, previewed and assigned through the kind
// parameter; movie requests are unchanged (IMP-067, IMP-097).
func TestTVNamingSchemesHTTP(t *testing.T) {
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, false)
	send := namingRequest(t, core, config)
	listed := namingBody[gen.NamingSchemes](t, send("GET", "naming/schemes?kind=tv", nil, "", 200))
	if len(listed.Schemes) != 1 || listed.Schemes[0].Id != namingsvc.BuiltinTVSchemeID || listed.Schemes[0].Kind != gen.NamingSchemeKindTV {
		t.Fatalf("TV schemes = %+v", listed)
	}
	builtin := namingBody[gen.NamingScheme](t, send("GET", "naming/schemes/"+namingsvc.BuiltinTVSchemeID, nil, "", 200))
	send("DELETE", "naming/schemes/"+namingsvc.BuiltinTVSchemeID, nil, "", 405)

	tv := gen.NamingPreviewTV
	preview := namingBody[gen.NamingPreview](t, send("POST", "naming/preview",
		gen.NamingPreviewRequest{Kind: &tv, Templates: builtin.Templates, Options: builtin.Options}, "", 200))
	want := []string{
		"Lantern Harbor/Season 1/Lantern Harbor - S01E02 - The Pier.mkv",
		"Lantern Harbor/Season 1/Lantern Harbor - S01E03-E04 - Low Tide.mkv",
		"Evening Ledger/Season 2025/Evening Ledger - 2025-03-14 - Guest - A. Reader.mkv",
		"Star Courier/Season 2/Star Courier - S02E01 - Departure.mkv",
		"Lantern Harbor/Specials/Lantern Harbor - S00E01 - Behind the Lighthouse.mkv",
	}
	if len(preview.Issues) != 0 || len(preview.Samples) != len(want) {
		t.Fatalf("TV preview = %+v", preview)
	}
	for i, sample := range preview.Samples {
		if sample.Path != want[i] {
			t.Errorf("TV sample %d = %q, want %q", i, sample.Path, want[i])
		}
	}
	movieTemplates := namingInput("x").Templates
	invalid := namingBody[gen.NamingPreview](t, send("POST", "naming/preview",
		gen.NamingPreviewRequest{Kind: &tv, Templates: movieTemplates, Options: builtin.Options}, "", 200))
	if !slices.ContainsFunc(invalid.Issues, func(issue gen.NamingIssue) bool { return issue.Severity == gen.Error }) {
		t.Errorf("movie templates validated as TV: %+v", invalid.Issues)
	}

	kind := gen.NamingSchemeInputTV
	anime := "{Series Title} - {absolute:000}"
	input := gen.NamingSchemeInput{Name: "Anime", Kind: &kind, Options: builtin.Options,
		Templates: gen.NamingTemplates{ContainerFolder: "{Series Title}", File: builtin.Templates.File, FileAnime: &anime}}
	created := namingBody[gen.NamingScheme](t, send("POST", "naming/schemes", input, "", 201))
	if created.Kind != gen.NamingSchemeKindTV || valueOf(created.Templates.FileAnime) != anime {
		t.Fatalf("created = %+v", created)
	}
	// A TV scheme may share a movie scheme's name.
	send("POST", "naming/schemes", namingInput("Anime"), "", 201)
	if movies := namingBody[gen.NamingSchemes](t, send("GET", "naming/schemes", nil, "", 200)); len(movies.Schemes) != 2 {
		t.Errorf("movie schemes = %+v", movies)
	}
	// The TV root is not configured in this fixture.
	send("PUT", "naming/assignment?kind=tv", map[string]any{"schemeId": created.Id}, "", 404)
	if got := namingBody[gen.NamingAssignment](t, send("GET", "naming/assignment?kind=tv", nil, "", 200)); got.EffectiveSchemeId != namingsvc.BuiltinTVSchemeID {
		t.Errorf("TV assignment = %+v", got)
	}
	send("PUT", "naming/assignment", map[string]any{"schemeId": created.Id}, "", 422)
}
