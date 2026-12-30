package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/search"
)

type fakeDownloader struct {
	mu       sync.Mutex
	root     string
	marker   string
	adds     int
	received chan struct{}
	removed  []string // the markers removed with their data
}

func (fake *fakeDownloader) Remove(_ context.Context, marker, _ string, deleteData bool) (bool, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if deleteData {
		fake.removed = append(fake.removed, marker)
	}
	return true, nil
}

func (*fakeDownloader) Verify(context.Context, string) error { return nil }

func (fake *fakeDownloader) Add(ctx context.Context, marker string, data []byte) (nzbfast.AddReceipt, error) {
	fake.mu.Lock()
	fake.adds++
	fake.marker = marker
	fake.mu.Unlock()
	if len(data) == 0 {
		return nzbfast.AddReceipt{}, errors.New("no fixture bytes")
	}
	output := filepath.Join(fake.root, nzbfast.Category, marker)
	if err := os.MkdirAll(output, 0755); err != nil {
		return nzbfast.AddReceipt{}, err
	}
	media, err := os.ReadFile("../platform/fixture/lantern-harbor.mp4")
	if err != nil {
		return nzbfast.AddReceipt{}, err
	}
	if err := os.WriteFile(filepath.Join(output, fixture.MediaName), media, 0644); err != nil {
		return nzbfast.AddReceipt{}, err
	}
	close(fake.received)
	<-ctx.Done()
	return nzbfast.AddReceipt{}, nzbfast.ErrUncertain
}

func (fake *fakeDownloader) Observe(_ context.Context, marker, _ string) (nzbfast.Observation, error) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if marker != fake.marker {
		return nzbfast.Observation{Phase: "submission_unknown", Detail: "marker_absent"}, nil
	}
	return nzbfast.Observation{Phase: "importing", Detail: "history_settled", ClientID: "NZB-fixture", Storage: filepath.Join(fake.root, nzbfast.Category, marker)}, nil
}

func TestFirstLiveMovieReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	fixtureServer := httptest.NewUnstartedServer(nil)
	base := &url.URL{Scheme: "http", Host: fixtureServer.Listener.Addr().String()}
	fixtureServer.Config.Handler = fixture.HTTP(base, "fixture-indexer-key")
	fixtureServer.Start()
	defer fixtureServer.Close()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := func(name string) string { return filepath.Join(root, name) }
	if err := os.WriteFile(path("owner"), []byte("fixture testing password"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{"download", "library", "library/pre-existing"} {
		if err := os.Mkdir(path(directory), 0755); err != nil {
			t.Fatal(err)
		}
	}
	existing := path("library/pre-existing/" + fixture.MediaName)
	sidecar := path("library/pre-existing/Lantern Harbor.nfo")
	if err := os.WriteFile(existing, []byte("synthetic existing file"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sidecar, []byte("pre-existing sidecar"), 0644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(existing)
	if err != nil {
		t.Fatal(err)
	}
	config := Config{
		StateDir: path("state"), DownloadDir: path("download"), LibraryDir: path("library"),
		IndexerOrigin: base.String(), IndexerKey: "fixture-indexer-key",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader-key",
		OwnerName: "fixture-owner", OwnerPasswordFile: path("owner"),
	}
	daemon := &fakeDownloader{root: path("download"), received: make(chan struct{})}
	start := func() *App {
		t.Helper()
		app, err := Open(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		app.downloader = daemon
		if err := app.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return app
	}
	stop := func(app *App) {
		t.Helper()
		if err := app.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		if err := app.Close(); err != nil {
			t.Fatal(err)
		}
	}
	app := start()
	defer func() {
		if app != nil {
			stop(app)
		}
	}()
	exec := func(call httpapi.Call, status int) httpapi.Reply {
		t.Helper()
		call.RequestHash = call.Operation
		r, err := app.Execute(ctx, call)
		if err != nil || r.Status != status {
			t.Fatalf("%s: status %d = %s (%v)", call.Operation, r.Status, r.Body, err)
		}
		return r
	}

	login, err := app.Login(ctx, "fixture-owner", "fixture testing password")
	if err != nil {
		t.Fatal(err)
	}
	principal, err := app.Authenticate(ctx, access.CredentialSession, login.Token)
	if err != nil || !principal.Authenticated() {
		t.Fatalf("session=%+v, %v", principal, err)
	}
	// Operations run as the Owner's request principal (IAM-060).
	ctx = httpapi.WithPrincipal(ctx, principal)
	grabbed := exec(httpapi.Call{Operation: "monitorMovie", MetadataID: "fixture:lantern-harbor"}, 201)
	var movie struct{ ID string }
	if err := json.Unmarshal(grabbed.Body, &movie); err != nil {
		t.Fatal(err)
	}
	reply := exec(httpapi.Call{Operation: "createSearch", ItemID: movie.ID, IdempotencyKey: "search-1"}, 202)
	var searchID struct{ SearchID string }
	if err := json.Unmarshal(reply.Body, &searchID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, ctx, func() bool {
		result, err := app.store.Catalog.Search.Get(ctx, searchID.SearchID)
		return err == nil && result.State == search.StateSucceeded
	})
	results := exec(httpapi.Call{Operation: "listSearchResults", SearchID: searchID.SearchID}, 200)
	var releases struct {
		Items []struct {
			ID       string
			Accepted bool
			Reasons  []string
		}
	}
	if err := json.Unmarshal(results.Body, &releases); err != nil {
		t.Fatal(err)
	}
	if len(releases.Items) != 2 || !releases.Items[0].Accepted || releases.Items[1].Accepted || len(releases.Items[1].Reasons) == 0 {
		t.Fatalf("incorrect evaluations: %s", results.Body)
	}
	grab := httpapi.Call{Operation: "grabRelease", SearchID: searchID.SearchID, ResultID: fixture.AcceptedGUID, IdempotencyKey: "grab-1"}
	accepted := exec(grab, 202)
	select {
	case <-daemon.received:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Keep the same SQLite state while the first process abandons the reply.
	stop(app)
	app = start()
	again := exec(grab, 202)
	if !again.Replayed || string(accepted.Body) != string(again.Body) || accepted.Location != again.Location {
		t.Fatal("grab response changed across replay")
	}
	waitUntil(t, ctx, func() bool {
		count, err := app.store.Catalog.Download.Query().Where(download.PhaseEQ(download.PhaseImported)).Count(ctx)
		return err == nil && count == 1
	})
	// The grab's one target is the movie in its slot; the import resolves it
	// to the placed file, which records its Download (D20, DLD-047).
	row := app.store.Catalog.Download.Query().OnlyX(ctx)
	target := app.store.Catalog.DownloadTarget.Query().OnlyX(ctx)
	if target.DownloadID != row.ID || target.Outcome != downloadtarget.OutcomeImported || target.MediaFileID == nil {
		t.Fatalf("download target = %+v", target)
	}
	if file := app.store.Catalog.CatalogFile.GetX(ctx, *target.MediaFileID); file.DownloadID == nil || *file.DownloadID != row.ID ||
		file.Path != row.LibraryPath {
		t.Fatalf("imported file = %+v", file)
	}
	exec(httpapi.Call{Operation: "reindexLibrary", IdempotencyKey: "scan-1"}, 202)
	waitUntil(t, ctx, func() bool {
		files, err := catalogrow.MovieFiles(ctx, app.store.Catalog)
		return err == nil && len(files) == 2
	})
	imported, err := os.ReadFile(path("library/Lantern Harbor (2024)/" + fixture.MediaName))
	expected, expectedErr := os.ReadFile("../platform/fixture/lantern-harbor.mp4")
	if err != nil || expectedErr != nil || string(imported) != string(expected) {
		t.Fatalf("placed movie differs from fixture: %v %v", err, expectedErr)
	}
	after, err := os.Stat(existing)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("reindex rewrote existing movie: %v", err)
	}
	if content, err := os.ReadFile(sidecar); err != nil || string(content) != "pre-existing sidecar" {
		t.Fatalf("reindex changed sidecar: %v", err)
	}
	// The imported item leaves NZBFast (DLD-104).
	waitUntil(t, ctx, func() bool {
		current, err := app.store.Catalog.Download.Get(ctx, row.ID)
		return err == nil && current.Retention == download.RetentionRemoved && current.DataDeleted
	})
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	if len(daemon.removed) != 1 || daemon.removed[0] != row.ID {
		t.Fatalf("NZBFast removals = %v", daemon.removed)
	}
	if daemon.adds != 1 {
		t.Fatalf("add attempts = %d", daemon.adds)
	}
}

func TestNZBFastPackCleanupVerifiesPlacements(t *testing.T) {
	for _, scenario := range []string{"verified", "missing", "changed"} {
		t.Run(scenario, func(t *testing.T) {
			f, ctx := readyPackFixture(t, store.DatabaseConfig{}, 4)
			f.finish(packShared)
			f.finish(packLast)
			s := f.app.store
			jobID := queueImportPack(t, f.app, ctx, f.pack.ID)
			f.must((tv.NewPackImportWorker(f.app.tvPacks)).Work(f.workCtx, startPackImport(t, s, jobID, f.pack.ID)))
			f.row = s.Catalog.Download.GetX(ctx, f.pack.ID)
			f.want(download.PhaseImported, "library_files_recorded")
			deleteData := 1
			if scenario != "verified" {
				journal, err := tv.ReadPackJournal(ctx, s.Catalog, f.pack.ID)
				f.must(err)
				if len(journal) != 2 {
					t.Fatalf("import recorded %d placements, want two", len(journal))
				}
				path := filepath.Join(f.library, filepath.FromSlash(journal[1].LibraryPath))
				if scenario == "missing" {
					f.must(os.Remove(path))
				} else {
					f.must(os.WriteFile(path, []byte(strings.Repeat("x", len(tvImportContent))), 0600))
					// Also force a different mtime on filesystems with coarse
					// timestamp granularity.
					f.must(os.Chtimes(path, time.Unix(2, 0), time.Unix(2, 0)))
				}
				deleteData = 0
			}
			f.run(downloads.ClientCleanupAction)
			f.wantDeletes(fmt.Sprintf("delete:history:NZB-tv:%d", deleteData))
			row := s.Catalog.Download.GetX(ctx, f.pack.ID)
			if row.Retention != download.RetentionRemoved || row.DataDeleted != (scenario == "verified") {
				t.Fatalf("retention %s, data deleted %t", row.Retention, row.DataDeleted)
			}
			if scenario != "verified" && row.RetentionDetail != downloads.RetentionKeptUnverified {
				t.Fatalf("retention detail %q, want %q", row.RetentionDetail, downloads.RetentionKeptUnverified)
			}
		})
	}
}

func TestNZBFastCleanupKeepsSourceIfExtraPlacementMissing(t *testing.T) {
	f, _, row := journaledTVFixture(t, store.DatabaseConfig{})
	extra := f.attachTVSlot(row, "shows/tvdb-101 UHD")

	// A premature cleanup job has no authority to remove the source.
	f.run(downloads.ClientCleanupAction)
	f.wantDeletes()
	f.run(workflow.TVImportAction)
	f.want(download.PhaseImported, "library_file_recorded")
	placement := f.target(row, extra.ID)
	wantTarget(t, placement, downloadtarget.OutcomeImported, "")
	if placement.LibraryPath == nil {
		t.Fatal("import did not journal the extra placement")
	}
	f.must(os.Remove(filepath.Join(f.library, filepath.FromSlash(*placement.LibraryPath))))

	f.run(downloads.ClientCleanupAction)
	f.wantDeletes("delete:history:NZB-tv:0")
	if _, err := os.Stat(filepath.Join(f.app.downloadDir, filepath.FromSlash(row.SourcePath))); err != nil {
		t.Fatalf("source of the missing placement: %v", err)
	}
}

func waitUntil(t *testing.T, ctx context.Context, condition func() bool) {
	t.Helper()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for !condition() {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
}
