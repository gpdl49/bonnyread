package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

func TestRootFolderHTTP(t *testing.T) {
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, false)
	send := namingRequest(t, core, config)
	ctx := t.Context()
	const collection = "root-folders"
	handler, err := httpapi.New(core, namingTestOrigin)
	if err != nil {
		t.Fatal(err)
	}
	anonymous := httptest.NewRecorder()
	handler.ServeHTTP(anonymous, httptest.NewRequest("GET", "/api/v1/"+collection, nil))
	if anonymous.Code != 401 {
		t.Fatalf("anonymous list status = %d", anonymous.Code)
	}

	roots := namingBody[gen.RootFolders](t, send("GET", collection, nil, "", 200))
	if len(roots.Roots) != 1 || !roots.Roots[0].DefaultImport || roots.Roots[0].AddDefaults.AutoAdd ||
		!roots.Roots[0].SlotDefinitionId.IsNull() || !roots.Roots[0].ImportOptions.VerifyHash || roots.Roots[0].FreeBytes == nil {
		t.Fatalf("initial roots = %+v", roots)
	}
	if !roots.Roots[0].DefaultNamingSchemeId.IsNull() || len(roots.Roots[0].Issues) != 0 {
		t.Fatalf("initial root scheme and issues = %+v", roots.Roots[0])
	}
	path := filepath.Join(filepath.Dir(config.LibraryDir), "additional")
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatal(err)
	}
	input := gen.RootFolderCreateInput{Path: path, Kind: gen.RootFolderCreateMovie}
	created := send("POST", collection, input, "", 201)
	root := namingBody[gen.RootFolderResource](t, created)
	if root.Path != path || root.Marker == uuid.Nil || created.Header().Get("ETag") != `"1"` {
		t.Fatalf("created root = %+v, headers = %v", root, created.Header())
	}
	resource := collection + "/" + root.Id
	if marker, err := os.ReadFile(filepath.Join(path, placement.RootMarker)); err != nil || string(marker) != root.Marker.String()+"\n" {
		t.Fatalf("created marker = %q, %v", marker, err)
	}
	checkNamingProblem(t, send("POST", collection, input, "", 409), "conflict")
	checkNamingProblem(t, send("GET", collection+"/unknown", nil, "", 404), "not_found")
	checkNamingProblem(t, send("PUT", resource, map[string]string{"path": "relative"}, `"1"`, 422), "validation_failed")
	checkNamingProblem(t, send("PUT", resource, map[string]string{"path": path}, `"2"`, 412), "precondition_failed")

	moved := path + "-moved"
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	updated := send("PUT", resource, map[string]string{"path": moved}, `"1"`, 200)
	row := namingBody[gen.RootFolderResource](t, updated)
	tag := updated.Header().Get("ETag")
	if row.Id != root.Id || row.Path != moved || row.Marker != root.Marker || tag != `"2"` {
		t.Fatalf("updated root = %+v, ETag = %s", row, tag)
	}
	checkNamingProblem(t, send("DELETE", resource, nil, `"1"`, 412), "precondition_failed")
	send("DELETE", resource, nil, tag, 204)
	send("GET", resource, nil, "", 404)
	checkNamingProblem(t, send("POST", collection, gen.RootFolderCreateInput{Path: moved, Kind: gen.RootFolderCreateMovie}, "", 409), "root_marker_exists")
	if marker, err := os.ReadFile(filepath.Join(moved, placement.RootMarker)); err != nil || string(marker) != root.Marker.String()+"\n" {
		t.Fatalf("original marker was changed: %q, %v", marker, err)
	}

	first, _, err := core.EventBounds(ctx)
	if err != nil {
		t.Fatal(err)
	}
	session, err := core.Login(ctx, config.OwnerName, "fixture testing password")
	if err != nil {
		t.Fatal(err)
	}
	stream := httptest.NewServer(handler)
	defer stream.Close()
	streamCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(streamCtx, "GET", stream.URL+"/api/v1/events?topics=root_folders", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Last-Event-ID", strconv.FormatInt(first-1, 10))
	request.AddCookie(&http.Cookie{Name: "__Host-br_session", Value: session.Token})
	response, err := stream.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("root SSE response = %s, %v", response.Status, response.Header)
	}
	scanner := bufio.NewScanner(response.Body)
	for _, action := range []gen.RootFolderEventAction{gen.RootFolderCreated, gen.RootFolderUpdated, gen.RootFolderDeleted} {
		var body gen.RootFolderEvent
		seenType := false
		for scanner.Scan() {
			line := scanner.Text()
			if line == "event: root_folder" {
				seenType = true
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				if err := json.Unmarshal([]byte(data), &body); err != nil {
					t.Fatal(err)
				}
				break
			}
		}
		if !seenType || body.Type != gen.RootFolderEventChange || body.Action != action ||
			body.Id != root.Id || body.Kind != gen.RootFolderEventMovie {
			t.Fatalf("root SSE event = %+v, scanner error = %v", body, scanner.Err())
		}
	}
}

func TestRootFolderRemapPreservesReferencedPathsAndSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	config := rootFolderTestConfig(t, false)
	core, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = core.Close() }()
	send := namingRequest(t, core, config)
	movie := newTestMovie(t, core.store, moviecatalog.MovieInput{Title: "Harbor", Year: 2024})
	root, err := libraryroots.DefaultMovieRoot(ctx, core.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	file := addTestMovieFile(t, core.store, movie.ID, root.ID, "Harbor.mkv", 4, catalogfile.SourceReindex)
	resource := "root-folders/" + root.ID
	checkNamingProblem(t, send("DELETE", resource, nil, `"1"`, 409), "root_folder_in_use")
	if err := os.WriteFile(filepath.Join(config.LibraryDir, file.Path), []byte("test"), 0644); err != nil {
		t.Fatal(err)
	}
	moved := config.LibraryDir + "-remapped"
	if err := os.Mkdir(moved, 0755); err != nil {
		t.Fatal(err)
	}
	checkNamingProblem(t, send("PUT", resource, gen.RootFolderUpdateInput{Path: &moved}, `"1"`, 422), "validation_failed")
	if err := os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(config.LibraryDir, moved); err != nil {
		t.Fatal(err)
	}
	send("PUT", resource, gen.RootFolderUpdateInput{Path: &moved}, `"1"`, 200)
	if err := core.Close(); err != nil {
		t.Fatal(err)
	}
	core, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	current, err := core.GetRootFolder(ctx, root.ID)
	if err != nil || current.Path != moved || len(current.Issues) != 0 {
		t.Fatalf("persisted remap = %+v, %v", current, err)
	}
	saved, err := core.store.Catalog.CatalogFile.Get(ctx, file.ID)
	if err != nil || saved.RootFolderID != root.ID || saved.Path != file.Path {
		t.Fatalf("relative placement after remap = %v, %v", saved, err)
	}
	if value, err := os.ReadFile(filepath.Join(current.Path, saved.Path)); err != nil || string(value) != "test" {
		t.Fatalf("remapped media content = %q, %v", value, err)
	}
}

func TestRootFolderMarkerMismatchBlocksImportAndAdoption(t *testing.T) {
	ctx := t.Context()
	config := rootFolderTestConfig(t, false)
	core, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = core.Close() }()
	adoptPath := filepath.Join(filepath.Dir(config.LibraryDir), "adopt")
	if err := os.Mkdir(adoptPath, 0755); err != nil {
		t.Fatal(err)
	}
	readOnly := true
	adopt, err := core.CreateRootFolder(ctx, gen.RootFolderCreateInput{Path: adoptPath, Kind: gen.RootFolderCreateMovie, ReadOnly: &readOnly})
	if err != nil {
		t.Fatal(err)
	}
	root, err := libraryroots.DefaultMovieRoot(ctx, core.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{config.LibraryDir, adopt.Path} {
		if err := os.WriteFile(filepath.Join(dir, placement.RootMarker), []byte(uuid.NewString()+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := core.Close(); err != nil {
		t.Fatal(err)
	}
	core, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	send := namingRequest(t, core, config)
	updated := namingBody[gen.RootFolderResource](t, send("GET", "root-folders/"+root.ID, nil, "", 200))
	if len(updated.Issues) != 1 || updated.Issues[0].Code != gen.PlatformRootUnavailable || updated.Issues[0].Reason != gen.MarkerMismatch {
		t.Fatalf("root issues = %+v", updated.Issues)
	}
	effect := placement.Effect{ID: uuid.NewString(), Source: "source.mkv", Destination: "new/movie.mkv"}
	if _, err := (attempt{app: core}).tvAttempt().PlaceImport(ctx, root, core.rootMu.Adoption(), effect); !errors.Is(err, placement.ErrRootMarkerMismatch) {
		t.Fatalf("import on mismatched root = %v", err)
	}
	if _, err := os.Stat(filepath.Join(config.LibraryDir, "new")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("blocked import created a directory: %v", err)
	}
	scan, err := core.rootMu.Adoption().Scan(ctx)
	if err != nil || len(scan.Issues) != 1 || scan.Issues[0].RootID != adopt.Id || scan.Issues[0].Code != "platform.root_unavailable" {
		t.Fatalf("adoption mismatch = %+v, %v", scan, err)
	}
}

func TestRootFolderAssignedImportAfterRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	config := rootFolderTestConfig(t, false)
	core, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = core.Close() }()
	root, err := libraryroots.DefaultMovieRoot(ctx, core.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	input := namingInput("Root import scheme")
	input.Templates.ContainerFolder = "Root Assigned {Movie Title}"
	scheme, err := core.CreateNamingScheme(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := core.ReplaceRootFolder(ctx, root.ID, `"1"`, gen.RootFolderUpdateInput{
		DefaultNamingSchemeId: nullable.NewNullableWithValue(scheme.Id),
	}); err != nil {
		t.Fatal(err)
	}
	selected, err := core.GetNamingAssignment(ctx, "")
	if err != nil || selected.EffectiveSchemeId != scheme.Id {
		t.Fatalf("compatibility assignment = %+v, %v", selected, err)
	}
	marker := uuid.NewString()
	output := filepath.Join(config.DownloadDir, nzbfast.Category, marker)
	if err := os.MkdirAll(output, 0755); err != nil {
		t.Fatal(err)
	}
	const payload = "synthetic root restart"
	if err := os.WriteFile(filepath.Join(output, "source.mkv"), []byte(payload), 0644); err != nil {
		t.Fatal(err)
	}
	if err := core.store.Transact(ctx, func(tx *store.Tx) error {
		movie, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: "Movie", Year: 2024, Slot: Slot})
		if err != nil {
			return err
		}
		if err := tx.Catalog.Download.Create().SetID(marker).SetPhase(download.PhaseDownloading).
			SetReleaseTitle("Movie Release").SetReleaseID("fixture:download").SetNzbURL("http://127.0.0.1:1/example").
			SetAddIntent(true).SetClientID("NZB-fixture").Exec(ctx); err != nil {
			return err
		}
		if err := targetMovie(ctx, tx, marker, movie); err != nil {
			return err
		}
		_, err = core.enqueue(ctx, tx, workflow.Args{Action: "observe", ItemID: movie.ID, Target: marker, Owner: config.OwnerName}, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := core.Close(); err != nil {
		t.Fatal(err)
	}
	core, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	core.downloader = &fakeDownloader{root: config.DownloadDir, marker: marker}
	if err := core.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := core.Stop(shutdown); err != nil {
			t.Error(err)
		}
	}()
	waitUntil(t, ctx, func() bool {
		row, err := core.store.Catalog.Download.Get(ctx, marker)
		return err == nil && row.Phase == download.PhaseImported
	})
	files := testMovieFiles(t, core.store, 0)
	want := filepath.Join("Root Assigned Movie", "Movie (2024).mkv")
	if len(files) != 1 || files[0].RootFolderID != root.ID || files[0].Path != want {
		t.Fatalf("imported files = %v, want %s in %s", files, want, root.ID)
	}
	file := files[0]
	got, err := os.ReadFile(filepath.Join(config.LibraryDir, file.Path))
	if err != nil || string(got) != payload {
		t.Fatalf("imported payload = %q, %v", got, err)
	}
}

func rootFolderTestConfig(t *testing.T, adoption bool) Config {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config := Config{
		StateDir: filepath.Join(dir, "state"), DownloadDir: filepath.Join(dir, "downloads"), LibraryDir: filepath.Join(dir, "library"),
		IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture-indexer",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader",
		OwnerName: "fixture-owner", OwnerPasswordFile: filepath.Join(dir, "password"),
	}
	if err := os.WriteFile(config.OwnerPasswordFile, []byte("fixture testing password"), 0600); err != nil {
		t.Fatal(err)
	}
	paths := []string{config.DownloadDir, config.LibraryDir}
	if adoption {
		config.AdoptionRoots = []string{filepath.Join(dir, "existing")}
		paths = append(paths, config.AdoptionRoots...)
	}
	for _, path := range paths {
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	return config
}
