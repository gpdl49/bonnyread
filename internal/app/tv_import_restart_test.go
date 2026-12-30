package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

const (
	tvRestartChildRoot = "BONNYREAD_TV_RESTART_TEST_CHILD_ROOT"
	tvRestartChildKill = "BONNYREAD_TV_RESTART_TEST_CHILD_KILL"
	tvRestartGrabKey   = "tv-restart-grab"
)

// TestHardRestartAfterTVImportPublication kills the process between the
// publication of the library file and the transaction that records it.
func TestHardRestartAfterTVImportPublication(t *testing.T) {
	h := newTVRestart(t, true)
	h.grab(true)
	h.waitKilled()
	row, published := h.checkPublished()

	h.launch(false)
	h.waitPhase(download.PhaseImported)
	h.checkGrabReplay()
	h.shutdown()
	h.checkImported(&row.LibraryPath)
	h.checkJobs(map[string]int{workflow.TVSubmitAction: 1, workflow.TVImportAction: 2})
	replayed, err := os.Stat(h.destination(row))
	if err != nil || !os.SameFile(published, replayed) || !published.ModTime().Equal(replayed.ModTime()) {
		t.Errorf("recovery changed the published file: %v", err)
	}
}

// TestHardRestartKeepsForeignTVFile replaces the published file while the
// process is down. Recovery must refuse the path and keep the new file.
func TestHardRestartKeepsForeignTVFile(t *testing.T) {
	h := newTVRestart(t, true)
	h.grab(true)
	h.waitKilled()
	row, _ := h.checkPublished()
	foreign := []byte("synthetic file from another program")
	destination := h.destination(row)
	h.must(os.Remove(destination))
	h.must(os.WriteFile(destination, foreign, 0600))
	before, err := os.Stat(destination)
	h.must(err)

	h.launch(false)
	h.waitPhase(download.PhaseImportBlocked)
	h.shutdown()
	after, err := os.Stat(destination)
	content, readErr := os.ReadFile(destination)
	if err != nil || readErr != nil || !os.SameFile(before, after) || !bytes.Equal(content, foreign) {
		t.Errorf("recovery overwrote a foreign file: %q, %v, %v", content, err, readErr)
	}
	h.checkLibrary(row.LibraryPath)
	h.checkJobs(map[string]int{workflow.TVSubmitAction: 1, workflow.TVImportAction: 2})
	h.inspect(func(catalog *ent.Client) {
		if row := catalog.Download.Query().OnlyX(h.ctx); row.Detail != "library_path_conflict" {
			t.Errorf("blocked import detail = %q", row.Detail)
		}
		h.wantUnrecorded(catalog)
	})
}

// TestHardRestartOnLastTVImportAttempt kills the process during the import's
// last attempt. River's rescuer then discards the job without running it, and
// the recovery job must block the download and leave the published file alone.
func TestHardRestartOnLastTVImportAttempt(t *testing.T) {
	h := newTVRestart(t, true)
	h.grab(true)
	h.waitKilled()
	row, published := h.checkPublished()
	h.inspectStore(func(s *store.Store) {
		_, err := s.State.DB.ExecContext(h.ctx, "UPDATE river_job SET attempt = max_attempts WHERE state = 'running' AND kind = 'first_live'")
		h.must(err)
	})

	h.launch(false)
	h.waitPhase(download.PhaseImportBlocked)
	h.shutdown()
	h.inspect(func(catalog *ent.Client) {
		blocked := catalog.Download.Query().OnlyX(h.ctx)
		if blocked.Detail != tv.ImportRetriesExhausted {
			t.Errorf("blocked import detail = %q", blocked.Detail)
		}
		wantFrozen(t, row, blocked)
		h.wantUnrecorded(catalog)
		if notified := catalog.Event.Query().Where(event.TopicEQ("notifications"), event.TypeEQ(contract.ManualInteraction)).CountX(h.ctx); notified != 1 {
			t.Errorf("%d notifications for one blocked import", notified)
		}
	})
	if after, err := os.Stat(h.destination(row)); err != nil || !os.SameFile(published, after) {
		t.Errorf("recovery changed the published file: %v", err)
	}
	h.checkLibrary(row.LibraryPath)
}

// TestHardRestartAfterTVSubmission kills the process after NZBFast accepted
// the NZB and before it replied.
func TestHardRestartAfterTVSubmission(t *testing.T) {
	h := newTVRestart(t, false)
	h.grab(false)
	select {
	case <-h.services.added:
	case <-h.ctx.Done():
		t.Fatalf("NZBFast received no submission: %s", h.output.String())
	}
	h.must(h.process.Process.Signal(syscall.SIGKILL))
	h.waitKilled()
	h.inspectStore(func(s *store.Store) {
		row := s.Catalog.Download.Query().OnlyX(h.ctx)
		if !row.AddIntent || row.Phase != download.PhaseSubmitting || row.ClientID != "" {
			t.Errorf("interrupted submission = %s/%s, client %q", row.Phase, row.Detail, row.ClientID)
		}
		h.wantUnrecorded(s.Catalog)
		h.abandoned(s, workflow.TVSubmitAction)
	})
	h.checkLibrary()

	h.launch(false)
	h.waitPhase(download.PhaseImported)
	h.checkGrabReplay()
	h.shutdown()
	h.checkImported(nil)
	h.checkJobs(map[string]int{workflow.TVSubmitAction: 2, workflow.TVImportAction: 1})
}

// TestTVRestartProcess is the Bonnyread process of the tests above. It serves
// the HTTP API over the same constructors as cmd/bonnyread.
func TestTVRestartProcess(t *testing.T) {
	root := os.Getenv(tvRestartChildRoot)
	if root == "" {
		t.Skip("runs only as a subprocess of the TV hard-restart tests")
	}
	// The limit ends a process that lost its parent.
	limit, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	ctx, stop := signal.NotifyContext(limit, syscall.SIGTERM)
	defer stop()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(root, "config.json"))
	must(err)
	var config Config
	must(json.Unmarshal(raw, &config))
	config.Database, err = store.ParseDatabaseConfig(os.Getenv(tvShutdownDSN))
	must(err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	defer listener.Close()
	config.ListenAddress = listener.Addr().String()
	config.PublicOrigin = "http://" + config.ListenAddress
	core, err := Open(ctx, config)
	must(err)
	mode := os.Getenv(tvShutdownMode)
	if mode == "" {
		defer core.Close()
	}
	if os.Getenv(tvRestartChildKill) != "" {
		core.files = interruptedPlacement{mediaRoots: core.files, afterPublication: true}
	}
	if mode != "" {
		core.files = shutdownPlacement{mediaRoots: core.files, dir: root, mode: mode}
	}
	api, err := httpapi.New(core, config.PublicOrigin)
	must(err)
	if mode != "" {
		must(core.Start(context.WithoutCancel(ctx)))
		must(seedShutdownNode(ctx, core))
	} else {
		must(core.Start(ctx))
	}
	server := &http.Server{Handler: tvShutdownHandler(core, api), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	ready := filepath.Join(root, "origin")
	must(os.WriteFile(ready+".new", []byte(config.PublicOrigin), 0600))
	must(os.Rename(ready+".new", ready))
	<-ctx.Done()
	if mode != "" {
		now := time.Now()
		shutdown, cancelShutdown := context.WithDeadline(context.Background(), now.Add(tvShutdownBudget))
		defer cancelShutdown()
		must(core.Shutdown(shutdown, now.Add(tvShutdownDrain), now.Add(tvShutdownDrain+tvShutdownGrace),
			func(context.Context) error { return server.Close() }))
		return
	}
	shutdown, cancelShutdown := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancelShutdown()
	must(errors.Join(server.Close(), core.Stop(shutdown)))
	must(limit.Err())
}

// tvRestart owns the synthetic services and the Bonnyread subprocesses that
// share one temporary installation.
type tvRestart struct {
	*testing.T
	ctx          context.Context
	root         string
	config       Config
	services     *tvFlowServices
	process      *exec.Cmd
	output       *bytes.Buffer
	origin       string
	cookie       *http.Cookie
	grabPath     string
	jobPath      string
	id           string
	shutdownMode string
	dsn          string
}

// newTVRestart prepares an installation. NZBFast replies to a submission only
// if reply is set; otherwise it holds the accepted request open.
func newTVRestart(t *testing.T, reply bool) *tvRestart {
	t.Helper()
	if os.Getenv("BONNYREAD_TEST_PROCESS_REPLAY") == "" {
		t.Skip("set BONNYREAD_TEST_PROCESS_REPLAY=1 to exercise River's real rescue interval")
	}
	t.Parallel()
	return newTVRestartFixture(t, reply)
}

func newTVRestartFixture(t *testing.T, reply bool) *tvRestart {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	t.Cleanup(cancel)
	root, err := filepath.EvalSymlinks(t.TempDir())
	h := &tvRestart{T: t, ctx: ctx, root: root}
	h.must(err)
	h.services = &tvFlowServices{t: t, added: make(chan struct{}), downloads: filepath.Join(root, "downloads"),
		payload: bytes.Repeat([]byte("synthetic episode \x00\xff\n"), 20_000)}
	serve := func(handler http.HandlerFunc) string {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		return server.URL
	}
	h.config = Config{
		StateDir: filepath.Join(root, "state"), DownloadDir: h.services.downloads,
		LibraryDir: filepath.Join(root, "library"), TVLibraryDir: filepath.Join(root, "television"),
		IndexerOrigin: "http://127.0.0.1:1", IndexerKey: "fixture-indexer",
		TVDBOrigin: serve(h.services.serveTVDB),
		NZBFastOrigin: serve(func(w http.ResponseWriter, r *http.Request) {
			if reply && r.URL.Query().Get("mode") == "addfile" {
				h.services.accept(r)
				fmt.Fprint(w, `{"status":true,"nzo_ids":["NZB-tv"],"held":[]}`)
				return
			}
			h.services.serveNZBFast(w, r)
		}),
		NZBFastKey: "fixture-downloader",
		OwnerName:  "fixture-owner", OwnerPasswordFile: filepath.Join(root, "owner"),
	}
	for _, dir := range []string{h.config.DownloadDir, h.config.LibraryDir, h.config.TVLibraryDir} {
		h.must(os.Mkdir(dir, 0700))
	}
	h.must(os.WriteFile(h.config.OwnerPasswordFile, []byte(identityPassword), 0600))
	h.writeConfig()
	return h
}

func (h *tvRestart) writeConfig() {
	h.Helper()
	raw, err := json.Marshal(h.config)
	h.must(err)
	h.must(os.WriteFile(filepath.Join(h.root, "config.json"), raw, 0600))
}

func (h *tvRestart) must(err error) {
	h.Helper()
	if err != nil {
		h.Fatal(err)
	}
}

// launch starts a Bonnyread process and waits until it serves requests. With
// kill set, the process kills itself once placement has published the file.
func (h *tvRestart) launch(kill bool) {
	h.Helper()
	ready := filepath.Join(h.root, "origin")
	h.must(os.RemoveAll(ready))
	command := exec.CommandContext(h.ctx, os.Args[0], "-test.run=^TestTVRestartProcess$")
	command.Env = append(os.Environ(), tvRestartChildRoot+"="+h.root,
		tvShutdownMode+"="+h.shutdownMode, tvShutdownDSN+"="+h.dsn)
	if h.shutdownMode != "" {
		command.Env = append(command.Env, "GORACE=atexit_sleep_ms=0")
	}
	if kill {
		command.Env = append(command.Env, tvRestartChildKill+"=1")
	}
	h.output = &bytes.Buffer{}
	command.Stdout, command.Stderr = h.output, h.output
	h.must(command.Start())
	h.process = command
	h.Cleanup(func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
		if h.Failed() {
			h.Logf("process %d output:\n%s", command.Process.Pid, command.Stdout)
		}
	})
	waitUntil(h.T, h.ctx, func() bool {
		origin, err := os.ReadFile(ready)
		h.origin = string(origin)
		return err == nil
	})
}

func (h *tvRestart) waitKilled() {
	h.Helper()
	err := h.process.Wait()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || h.ctx.Err() != nil || exited.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		h.Fatalf("subprocess result: %v, %v", err, h.ctx.Err())
	}
}

func (h *tvRestart) shutdown() {
	h.Helper()
	h.must(h.process.Process.Signal(syscall.SIGTERM))
	h.must(h.process.Wait())
}

// call sends one request to the running process.
func (h *tvRestart) call(method, path, body string, status int, headers ...string) *httptest.ResponseRecorder {
	h.Helper()
	r, err := http.NewRequestWithContext(h.ctx, method, h.origin+path, strings.NewReader(body))
	h.must(err)
	if method != http.MethodGet {
		r.Header.Set("Origin", h.origin)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	if h.cookie != nil {
		r.AddCookie(h.cookie)
	}
	response, err := http.DefaultClient.Do(r)
	h.must(err)
	defer response.Body.Close()
	w := httptest.NewRecorder()
	w.Code = response.StatusCode
	for name, values := range response.Header {
		w.Header()[name] = values
	}
	_, err = io.Copy(w.Body, response.Body)
	h.must(err)
	if w.Code != status {
		h.Fatalf("%s %s: got %d %s, want %d", method, path, w.Code, w.Body, status)
	}
	return w
}

// grab starts the first process and takes one episode from metadata to an
// accepted grab through the API.
func (h *tvRestart) grab(kill bool) {
	h.Helper()
	h.grabEpisode(h.prepareEpisode(kill))
}

func (h *tvRestart) prepareEpisode(kill bool) string {
	h.Helper()
	indexer := httptest.NewServer(http.HandlerFunc(h.services.serveIndexer))
	h.Cleanup(indexer.Close)
	h.launch(kill)
	login := h.call(http.MethodPost, "/api/v1/auth/login", loginBody(h.config.OwnerName, identityPassword), http.StatusNoContent)
	h.cookie = login.Result().Cookies()[0]
	h.call(http.MethodPut, "/api/v1/metadata/credentials/tvdb/api-key", `{"secret":"synthetic-tvdb-key"}`, http.StatusOK)
	added := h.call(http.MethodPost, "/api/v1/tv/series", `{"metadataId":"tvdb:101"}`, http.StatusOK, "Idempotency-Key", "tv-restart-series")
	seriesPath := "/api/v1/tv/series/" + decode[struct{ ID string }](h.T, added).ID
	details := decode[gen.TVSeriesDetails](h.T, h.call(http.MethodGet, seriesPath, "", http.StatusOK))
	episodePath := seriesPath + "/episodes/" + details.Seasons[0].Episodes[0].Id
	h.call(http.MethodPut, episodePath+"/monitoring", `{"monitored":true}`, http.StatusOK)
	h.call(http.MethodPost, "/api/v1/indexers", fmt.Sprintf(`{"name":"Synthetic TV","driver":"newznab","baseUrl":%q,"apiKey":%q}`,
		indexer.URL, syntheticIndexerKey), http.StatusCreated, "Idempotency-Key", "tv-restart-indexer")
	return episodePath
}

func (h *tvRestart) grabEpisode(episodePath string) {
	h.Helper()
	search := h.call(http.MethodPost, episodePath+"/searches", "", http.StatusAccepted, "Idempotency-Key", "tv-restart-search")
	resultsPath := "/api/v1/tv/searches/" + decode[gen.SearchAccepted](h.T, search).SearchId.String() + "/results"
	var results gen.TVSearchResults
	waitUntil(h.T, h.ctx, func() bool {
		results = decode[gen.TVSearchResults](h.T, h.call(http.MethodGet, resultsPath, "", http.StatusOK))
		return valueOf(results.State) == "succeeded"
	})
	if len(results.Items) != 1 || !results.Items[0].Accepted {
		h.Fatalf("unexpected search results %+v", results.Items)
	}
	h.grabPath = resultsPath + "/" + results.Items[0].Id + "/grab"
	grab := h.call(http.MethodPost, h.grabPath, "", http.StatusAccepted, "Idempotency-Key", tvRestartGrabKey)
	h.jobPath, h.id = grab.Header().Get("Location"), decode[gen.Job](h.T, grab).Target.Id
}

// checkGrabReplay repeats the interrupted client's grab request.
func (h *tvRestart) checkGrabReplay() {
	h.Helper()
	replay := h.call(http.MethodPost, h.grabPath, "", http.StatusAccepted, "Idempotency-Key", tvRestartGrabKey)
	if replay.Header().Get("Idempotent-Replayed") != "true" || replay.Header().Get("Location") != h.jobPath {
		h.Errorf("grab replay changed: %v", replay.Header())
	}
}

func (h *tvRestart) waitPhase(phase download.Phase) {
	h.Helper()
	started := time.Now()
	var last string
	defer func() { h.Logf("recovery observed %s after %s", last, time.Since(started).Round(time.Second)) }()
	waitUntil(h.T, h.ctx, func() bool {
		downloads := decode[gen.TVDownloads](h.T, h.call(http.MethodGet, "/api/v1/tv/downloads", "", http.StatusOK))
		if len(downloads.Items) != 1 || downloads.Items[0].Id.String() != h.id {
			h.Fatalf("unexpected TV downloads %+v", downloads.Items)
		}
		last = fmt.Sprintf("%s/%s", downloads.Items[0].Phase, downloads.Items[0].Detail)
		return downloads.Items[0].Phase == gen.TVDownloadPhase(phase)
	})
}

// inspect opens the stopped installation without starting its workers.
func (h *tvRestart) inspect(check func(*ent.Client)) {
	h.Helper()
	h.inspectStore(func(s *store.Store) { check(s.Catalog) })
}

func (h *tvRestart) inspectStore(check func(*store.Store)) {
	h.Helper()
	app, err := Open(h.ctx, h.config)
	h.must(err)
	defer func() {
		if err := app.Close(); err != nil {
			h.Error(err)
		}
	}()
	check(app.store)
}

func (h *tvRestart) destination(row *ent.Download) string {
	return filepath.Join(h.config.TVLibraryDir, filepath.FromSlash(row.LibraryPath))
}

func (h *tvRestart) wantUnrecorded(catalog *ent.Client) {
	h.Helper()
	files, links := catalog.CatalogFile.Query().CountX(h.ctx), catalog.CatalogFileLink.Query().CountX(h.ctx)
	complete := catalog.ItemSlot.Query().Where(itemslot.CoverageEQ(itemslot.CoverageComplete)).CountX(h.ctx)
	if files != 0 || links != 0 || complete != 0 {
		h.Errorf("%d files, %d links and %d complete slots were recorded, want none", files, links, complete)
	}
}

// checkPublished proves that the process died inside the window: the file is
// in the library, its journal is open, its job is running and the catalog does
// not know it.
func (h *tvRestart) checkPublished() (*ent.Download, fs.FileInfo) {
	h.Helper()
	var row *ent.Download
	h.inspectStore(func(s *store.Store) {
		row = s.Catalog.Download.Query().OnlyX(h.ctx)
		if row.Phase != download.PhaseImporting || row.LibraryPath == "" {
			h.Fatalf("interrupted import = %s/%s", row.Phase, row.Detail)
		}
		h.wantUnrecorded(s.Catalog)
		h.abandoned(s, workflow.TVImportAction)
	})
	published, err := os.Stat(h.destination(row))
	h.must(err)
	h.checkPayload(row)
	h.checkLibrary(row.LibraryPath)
	return row, published
}

func (h *tvRestart) checkPayload(row *ent.Download) {
	h.Helper()
	if content, err := os.ReadFile(h.destination(row)); err != nil || !bytes.Equal(content, h.services.payload) {
		h.Errorf("the library file differs from the payload: %d bytes, %v", len(content), err)
	}
}

// checkLibrary lists every file in the TV library, including staging files.
func (h *tvRestart) checkLibrary(want ...string) {
	h.Helper()
	var files []string
	h.must(filepath.WalkDir(h.config.TVLibraryDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Name() == placement.RootMarker {
			return err
		}
		relative, err := filepath.Rel(h.config.TVLibraryDir, path)
		files = append(files, filepath.ToSlash(relative))
		return err
	}))
	if !slices.Equal(files, want) {
		h.Errorf("library files = %q, want %q", files, want)
	}
}

// checkImported verifies the one library file and its one catalog link. A
// journaled path must survive the restart.
func (h *tvRestart) checkImported(journaled *string) {
	h.Helper()
	h.inspect(func(catalog *ent.Client) {
		row := catalog.Download.Query().OnlyX(h.ctx)
		if row.ID != h.id || row.Phase != download.PhaseImported || !downloadrow.DownloadTerminal(row.Phase) || row.LibraryPath == "" ||
			journaled != nil && row.LibraryPath != *journaled {
			h.Fatalf("unexpected recovered download %+v", row)
		}
		link := catalog.CatalogFileLink.Query().WithFile().WithItemSlot().OnlyX(h.ctx)
		if file := link.Edges.File; file.Path != row.LibraryPath || file.RootFolderID != tv.MonitoringRootID ||
			file.SizeBytes != int64(len(h.services.payload)) || link.ItemSlotID != tvDownloadSlotID(h.T, catalog, row.ID) ||
			link.Edges.ItemSlot.Coverage != itemslot.CoverageComplete {
			h.Errorf("unexpected file link %+v to %+v", link, file)
		}
		movieFiles, err := catalogrow.MovieFiles(h.ctx, catalog)
		if err != nil {
			h.Fatal(err)
		}
		if files, movies := catalog.CatalogFile.Query().CountX(h.ctx), len(movieFiles); files != 1 || movies != 0 {
			h.Errorf("%d catalog files and %d movie files, want one and none", files, movies)
		}
		h.checkPayload(row)
		h.checkLibrary(row.LibraryPath)
	})
}

type tvRestartJob struct {
	*rivertype.JobRow
	action string
}

func (h *tvRestart) jobs(s *store.Store) []tvRestartJob {
	h.Helper()
	list, err := s.Queue.JobList(h.ctx, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).First(1000))
	h.must(err)
	var jobs []tvRestartJob
	for _, job := range list.Jobs {
		var args workflow.Args
		h.must(json.Unmarshal(job.EncodedArgs, &args))
		if args.Target == h.id {
			jobs = append(jobs, tvRestartJob{job, args.Action})
		}
	}
	return jobs
}

// abandoned confirms that the killed process left exactly one running job, for
// action. River rescues it once it is older than both the global threshold and
// its worker's timeout. A worker timeout can be far longer than this test, so
// the job is then aged by that timeout, which also puts it past the global
// threshold. The restarted process still finds, rescues and retries the job.
func (h *tvRestart) abandoned(s *store.Store, action string) {
	h.Helper()
	running := slices.DeleteFunc(h.jobs(s), func(job tvRestartJob) bool { return job.State != rivertype.JobStateRunning })
	if len(running) != 1 || running[0].action != action || running[0].Attempt != 1 || running[0].AttemptedAt == nil {
		h.Fatalf("jobs in flight at the kill = %+v, want the first attempt of one %s", running, action)
	}
	job := running[0]
	timeout := (&worker{}).Timeout(&river.Job[workflow.Args]{JobRow: job.JobRow, Args: workflow.Args{Action: action}})
	if timeout <= 0 {
		h.Logf("%s uses the default job timeout; its rescue is not accelerated", action)
		return
	}
	_, err := riversqlite.New(s.State.DB).GetExecutor().JobUpdateFull(h.ctx, &riverdriver.JobUpdateFullParams{
		ID: job.ID, AttemptedAtDoUpdate: true, AttemptedAt: new(job.AttemptedAt.Add(-timeout)),
	})
	h.must(err)
	h.Logf("aged the abandoned %s job by its %s worker timeout", action, timeout)
}

// checkJobs verifies that each action ran as one job with the given number of
// attempts, and that the download was fetched and submitted once.
func (h *tvRestart) checkJobs(attempts map[string]int) {
	h.Helper()
	h.checkJobAttemptsAndSubmission(attempts)
	if entries, err := os.ReadDir(filepath.Join(h.config.DownloadDir, nzbfast.TVCategory)); err != nil || len(entries) != 1 {
		h.Errorf("download folders = %v, %v", entries, err)
	}
}

func (h *tvRestart) checkJobAttemptsAndSubmission(attempts map[string]int) {
	h.Helper()
	h.inspectStore(func(s *store.Store) {
		for action, want := range attempts {
			var got []int
			for _, job := range h.jobs(s) {
				if job.action == action {
					got = append(got, job.Attempt)
					if job.State != rivertype.JobStateCompleted {
						h.Errorf("%s job ended as %s", action, job.State)
					}
				}
			}
			if !slices.Equal(got, []int{want}) {
				h.Errorf("%s job attempts = %v, want [%d]", action, got, want)
			}
		}
	})
	h.services.mu.Lock()
	defer h.services.mu.Unlock()
	if len(h.services.submitted) != 1 || string(h.services.submitted[0]) != tvFlowNZB || h.services.fetches != 1 || h.services.marker != h.id {
		h.Errorf("%d submissions and %d NZB fetches, want one of each with the indexer's bytes", len(h.services.submitted), h.services.fetches)
	}
}
