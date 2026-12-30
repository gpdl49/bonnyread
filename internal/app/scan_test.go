package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	scanrow "github.com/gpdl49/bonnyread/internal/platform/store/ent/libraryscan"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// diskState records every entry under root with its size, mtime and inode.
func diskState(t *testing.T, root string) map[string]string {
	t.Helper()
	state := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		state[rel] = fmt.Sprintf("%v %d %d %s", info.Mode(), info.Size(), info.ModTime().UnixNano(), libraryscanKey(info))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func libraryscanKey(info fs.FileInfo) string {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
	}
	return ""
}

func scanEvents(t *testing.T, core *App, after int) []*ent.Event {
	t.Helper()
	events, err := core.store.Catalog.Event.Query().Where(event.IDGT(after), event.TopicEQ("library")).Order(ent.Asc(event.FieldID)).All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return events
}

type deletedNotice struct {
	source contract.Source
	data   gen.NotificationFileDeletedData
}

func fileDeletedNotices(t *testing.T, core *App, after int) []deletedNotice {
	t.Helper()
	events, err := core.store.Catalog.Event.Query().Where(event.IDGT(after), event.TopicEQ("notifications"),
		event.TypeEQ(contract.FileDeleted)).Order(ent.Asc(event.FieldID)).All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	notices := make([]deletedNotice, len(events))
	for i, row := range events {
		eventData(t, row, &notices[i].source)
		if err := json.Unmarshal(notices[i].source.Data, &notices[i].data); err != nil {
			t.Fatal(err)
		}
	}
	return notices
}

func lastEventID(t *testing.T, core *App) int {
	t.Helper()
	id, err := core.store.Catalog.Event.Query().Aggregate(ent.Max(event.FieldID)).Int(t.Context())
	if err != nil {
		return 0
	}
	return id
}

func eventTypes(events []*ent.Event) []string {
	var types []string
	for _, e := range events {
		types = append(types, e.Type)
	}
	return types
}

func TestLibraryScanReconcilesRootWithoutTouchingFiles(t *testing.T) {
	ctx := t.Context()
	config := rootFolderTestConfig(t, false)
	core, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Close() })
	catalog := core.store.Catalog
	root, err := libraryroots.DefaultMovieRoot(ctx, catalog)
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, root.Path, map[string]string{
		"Alpha (2001)/Alpha (2001).mkv":    "alpha video",
		"Alpha (2001)/Alpha (2001).en.srt": "1\n",
		"Alpha (2001)/movie.nfo":           "<movie/>",
		"Beta (2002)/Beta (2002).mkv":      "beta video",
	})
	movies := map[string]int64{}
	for _, m := range []struct {
		title string
		year  int
		path  string
		size  int64
	}{{"Alpha", 2001, "Alpha (2001)/Alpha (2001).mkv", 11}, {"Beta", 2002, "Beta (2002)/Beta (2002).mkv", 10}} {
		row := newTestMovie(t, core.store, moviecatalog.MovieInput{Title: m.title, Year: m.year, ExternalIDs: []string{"tmdb:" + m.title},
			Placement: &moviecatalog.MoviePlacement{RootID: root.ID, Folder: filepath.ToSlash(filepath.Dir(m.path))}})
		movies[m.title] = row.ID
		addTestMovieFile(t, core.store, row.ID, root.ID, m.path, m.size, catalogfile.SourceImport)
	}
	scan := func(mode libraryscan.Mode, scope string) *ent.LibraryScan {
		t.Helper()
		if err := core.scanService().Run(ctx, scanning.Args{RootID: root.ID, Mode: string(mode), Scope: scope, Trigger: scanning.TriggerManual}); err != nil {
			t.Fatal(err)
		}
		row, err := catalog.LibraryScan.Get(ctx, root.ID)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	file := func(movieID int64) *ent.CatalogFile {
		t.Helper()
		files := testMovieFiles(t, core.store, movieID)
		if len(files) != 1 {
			t.Fatalf("movie %d files = %v", movieID, files)
		}
		return files[0].CatalogFile
	}
	counts := func(row *ent.LibraryScan) libraryscan.Counts {
		var counts libraryscan.Counts
		if err := json.Unmarshal(row.Counts, &counts); err != nil {
			t.Fatal(err)
		}
		return counts
	}

	// First scan: records mtimes and keys, links the extras.
	before := diskState(t, root.Path)
	mark := lastEventID(t, core)
	row := scan(libraryscan.ModeFull, "")
	if row.Status != scanrow.StatusCompleted || row.LastFullAtMs == nil || counts(row).ExtrasAdded != 2 {
		t.Fatalf("first scan = %+v %+v", row, counts(row))
	}
	if !maps(diskState(t, root.Path), before) {
		t.Fatal("the scan changed the root")
	}
	alpha := file(movies["Alpha"])
	if alpha.MtimeNs == 0 || alpha.FileKey == nil || alpha.State != catalogfile.StatePresent {
		t.Fatalf("alpha after first scan = %+v", alpha)
	}
	extras, err := catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(alpha.ID)).Order(ent.Asc(catalogfileextra.FieldPath)).All(ctx)
	if err != nil || len(extras) != 2 || extras[0].Path != "Alpha (2001)/Alpha (2001).en.srt" || !extras[0].Managed ||
		extras[0].Language != "en" || extras[1].Kind != catalogfileextra.KindNfo || extras[1].Managed {
		t.Fatalf("extras = %+v %v", extras, err)
	}
	if types := eventTypes(scanEvents(t, core, mark)); !slices.Equal(types, []string{"library.scan_completed"}) {
		t.Fatalf("events = %v", types)
	}

	// Rename, new folder: a move and an unmapped proposal.
	if err := os.Rename(filepath.Join(root.Path, "Beta (2002)/Beta (2002).mkv"), filepath.Join(root.Path, "Beta (2002)/Beta (2002) [1080p].mkv")); err != nil {
		t.Fatal(err)
	}
	writeTree(t, root.Path, map[string]string{"Gamma (2003)/Gamma (2003).mkv": "gamma"})
	mark = lastEventID(t, core)
	row = scan(libraryscan.ModeFull, "")
	if c := counts(row); c.Moved != 1 || c.Unmapped != 1 || c.Missing != 0 {
		t.Fatalf("rename scan counts = %+v", c)
	}
	if got := file(movies["Beta"]).Path; got != "Beta (2002)/Beta (2002) [1080p].mkv" {
		t.Fatalf("beta path = %s", got)
	}
	if types := eventTypes(scanEvents(t, core, mark)); !slices.Equal(types, []string{"file.moved", "library.unmapped_found", "library.scan_completed"}) {
		t.Fatalf("events = %v", types)
	}

	// Delete → missing; the row and its extras stay for the grace period and
	// ItemSlot monitoring is not touched (there is nothing to change here).
	if err := os.Remove(filepath.Join(root.Path, "Alpha (2001)/Alpha (2001).mkv")); err != nil {
		t.Fatal(err)
	}
	row = scan(libraryscan.ModeLight, "")
	alpha = file(movies["Alpha"])
	if counts(row).Missing != 1 || alpha.State != catalogfile.StateMissing || alpha.MissingSince == nil {
		t.Fatalf("missing = %+v %+v", counts(row), alpha)
	}
	if n, _ := catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(alpha.ID)).Count(ctx); n != 2 {
		t.Fatalf("extras of the missing file = %d", n)
	}
	owner := scanOwnerContext(t, core)
	missing, err := core.ListMissingFiles(owner, "")
	if err != nil || len(missing.Files) != 1 || missing.Files[0].Title != "Alpha" || missing.Files[0].Path != "Alpha (2001)/Alpha (2001).mkv" ||
		!missing.Files[0].DeleteAfter.Equal(missing.Files[0].MissingSince.Add(7*24*time.Hour)) {
		t.Fatalf("missing list = %+v %v", missing, err)
	}
	unmapped, err := core.ListUnmappedFiles(owner, root.ID)
	if err != nil || len(unmapped.Files) != 1 || unmapped.Files[0].Reason != gen.UnmappedNewFolder || unmapped.Files[0].Folder != "Gamma (2003)" {
		t.Fatalf("unmapped list = %+v %v", unmapped, err)
	}

	// After the grace period the row and its extras are removed from the
	// catalog; the sidecars on disk stay.
	if err := alpha.Update().SetMissingSince(time.Now().Add(-8 * 24 * time.Hour).UTC()).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	mark = lastEventID(t, core)
	row = scan(libraryscan.ModeLight, "")
	if counts(row).Deleted != 1 {
		t.Fatalf("expiry counts = %+v", counts(row))
	}
	if n := len(testMovieFiles(t, core.store, movies["Alpha"])); n != 0 {
		t.Fatal("expired row kept")
	}
	if n, _ := catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(alpha.ID)).Count(ctx); n != 0 {
		t.Fatal("expired extras kept")
	}
	deleted := scanEvents(t, core, mark)
	if len(deleted) != 2 || deleted[0].Type != "file.deleted" || !strings.Contains(string(deleted[0].Data), `"reason":"missing_from_disk"`) {
		t.Fatalf("expiry events = %v", eventTypes(deleted))
	}
	// The expiry also sends the file.deleted notification (PLT-074, IMP-095).
	notices := fileDeletedNotices(t, core, mark)
	if len(notices) != 1 || notices[0].data.Reason != gen.NotificationFileDeletedMissingFromDisk ||
		notices[0].data.File.Id != strconv.FormatInt(alpha.ID, 10) || notices[0].data.File.RootId != root.ID ||
		notices[0].source.Subject.Kind != "movie" || notices[0].data.ItemId == nil || *notices[0].data.ItemId != notices[0].source.Subject.ID {
		t.Fatalf("file.deleted notices = %+v", notices)
	}
	if _, err := os.Stat(filepath.Join(root.Path, "Alpha (2001)/movie.nfo")); err != nil {
		t.Fatal("the scan removed a sidecar from disk")
	}

	// A root that shows none of its files raises a health issue; its files
	// are marked missing but never deleted while it looks empty.
	for _, dir := range []string{"Beta (2002)", "Gamma (2003)"} {
		if err := os.Rename(filepath.Join(root.Path, dir), filepath.Join(filepath.Dir(root.Path), dir)); err != nil {
			t.Fatal(err)
		}
	}
	row = scan(libraryscan.ModeFull, "")
	if row.Status != scanrow.StatusRootEmpty || file(movies["Beta"]).State != catalogfile.StateMissing {
		t.Fatalf("empty root = %s, beta %s", row.Status, file(movies["Beta"]).State)
	}
	if err := file(movies["Beta"]).Update().SetMissingSince(time.Now().Add(-30 * 24 * time.Hour).UTC()).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if row = scan(libraryscan.ModeLight, ""); row.Status != scanrow.StatusRootEmpty || counts(row).Deleted != 0 {
		t.Fatalf("empty root after grace = %s %+v", row.Status, counts(row))
	}
	issues, err := scanning.HealthCheck{Store: core.store}.Run(ctx)
	if err != nil || len(issues) != 1 || issues[0].Code != "library.root_empty" || issues[0].Subject != "root_folder:"+root.ID {
		t.Fatalf("health = %+v %v", issues, err)
	}
	if err := os.Rename(filepath.Join(filepath.Dir(root.Path), "Beta (2002)"), filepath.Join(root.Path, "Beta (2002)")); err != nil {
		t.Fatal(err)
	}
	if row = scan(libraryscan.ModeFull, ""); row.Status != scanrow.StatusCompleted || counts(row).Reappeared != 1 {
		t.Fatalf("restored root = %s %+v", row.Status, counts(row))
	}
	if issues, _ := (scanning.HealthCheck{Store: core.store}).Run(ctx); len(issues) != 0 {
		t.Fatalf("health after restore = %+v", issues)
	}

	// A root whose marker does not match is unavailable: no changes.
	if err := os.WriteFile(filepath.Join(root.Path, placement.RootMarker), []byte("00000000-0000-4000-8000-000000000001\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root.Path, "Beta (2002)/Beta (2002) [1080p].mkv")); err != nil {
		t.Fatal(err)
	}
	row = scan(libraryscan.ModeFull, "")
	if row.Status != scanrow.StatusRootUnavailable || row.Error != "marker_mismatch" || file(movies["Beta"]).State != catalogfile.StatePresent {
		t.Fatalf("marker mismatch = %+v", row)
	}
}

func maps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func scanOwnerContext(t *testing.T, core *App) context.Context {
	t.Helper()
	login, err := core.Login(t.Context(), "fixture-owner", "fixture testing password")
	if err != nil {
		t.Fatal(err)
	}
	principal, err := core.Authenticate(t.Context(), access.CredentialSession, login.Token)
	if err != nil {
		t.Fatal(err)
	}
	return httpapi.WithPrincipal(t.Context(), principal)
}

// Scan status, missing files, unmapped files, the rescan action and the
// library events are limited to the roots in the caller's scope (#35).
func TestLibraryScanScopes(t *testing.T) {
	f := openScopeFixture(t)
	ctx := t.Context()
	catalog := f.core.store.Catalog
	for _, id := range []string{"root-a", "root-b"} {
		row, err := catalog.RootFolder.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(row.Path, 0o755); err != nil {
			t.Fatal(err)
		}
		dir, err := placement.OpenLibrary(row.Path)
		if err != nil {
			t.Fatal(err)
		}
		if err := placement.CreateMarker(dir, row.Marker); err != nil {
			t.Fatal(err)
		}
		dir.Close()
		// "* One" stays on disk, "* Two" is gone.
		prefix := map[string]string{"root-a": "Alpha", "root-b": "Bravo"}[id]
		writeTree(t, row.Path, map[string]string{prefix + " One/movie.mkv": "x"})
	}
	_, manager := f.scopedUser("scan-manager", fmt.Sprintf(`{"role":"manager","libraryGroupIds":[%q]}`, f.groups["A"]))
	_, viewer := f.scopedUser("scan-viewer", fmt.Sprintf(`{"role":"viewer","libraryGroupIds":[%q]}`, f.groups["A"]))
	stream := openEventStream(t, f.handler, manager)

	// The rescan action: queued once, deduplicated while waiting.
	w := f.call("POST", "/api/v1/root-folders/root-a/scan", `{"mode":"full"}`, manager)
	f.expect(w, 202, "")
	first := decode[gen.LibraryScanAccepted](t, w)
	if first.RootId != "root-a" || first.State != gen.LibraryScanAcceptedQueued || first.Mode != gen.LibraryScanModeFull {
		t.Fatalf("accepted = %+v", first)
	}
	w = f.call("POST", "/api/v1/root-folders/root-a/scan", "", manager)
	f.expect(w, 202, "")
	again := decode[gen.LibraryScanAccepted](t, w)
	if again.JobId != first.JobId {
		t.Fatalf("duplicate scan queued: %s and %s", first.JobId, again.JobId)
	}
	// Out of scope: not visible. Without library:execute:import: forbidden.
	f.expect(f.call("POST", "/api/v1/root-folders/root-b/scan", "", manager), 404, "not_found")
	f.expect(f.call("POST", "/api/v1/root-folders/root-a/scan", "", viewer), 403, "forbidden")
	f.expect(f.call("POST", "/api/v1/root-folders/root-b/scan", "", f.owner), 202, "")

	for _, id := range []string{"root-a", "root-b"} {
		if err := f.core.scanService().Run(ctx, scanning.Args{RootID: id, Mode: "full", Trigger: scanning.TriggerManual}); err != nil {
			t.Fatal(err)
		}
	}
	missing := func(cookie *http.Cookie, query string) []string {
		w := f.call("GET", "/api/v1/library/missing-files"+query, "", cookie)
		f.expect(w, 200, "")
		var titles []string
		for _, file := range decode[gen.MissingFileList](t, w).Files {
			titles = append(titles, file.Title)
		}
		slices.Sort(titles)
		return titles
	}
	if got := missing(f.owner, ""); !slices.Equal(got, []string{"Alpha Two", "Bravo Two"}) {
		t.Fatalf("owner missing = %v", got)
	}
	if got := missing(f.owner, "?rootId=root-b"); !slices.Equal(got, []string{"Bravo Two"}) {
		t.Fatalf("owner missing in root-b = %v", got)
	}
	for _, cookie := range []*http.Cookie{manager, viewer} {
		if got := missing(cookie, ""); !slices.Equal(got, []string{"Alpha Two"}) {
			t.Fatalf("scoped missing = %v", got)
		}
		if got := missing(cookie, "?rootId=root-b"); len(got) != 0 {
			t.Fatalf("scoped missing in root-b = %v", got)
		}
	}
	roots := func(cookie *http.Cookie) map[string]gen.LibraryScanResource {
		w := f.call("GET", "/api/v1/library/scans", "", cookie)
		f.expect(w, 200, "")
		out := map[string]gen.LibraryScanResource{}
		for _, root := range decode[gen.LibraryScanList](t, w).Roots {
			out[root.RootId] = root
		}
		return out
	}
	all := roots(f.owner)
	if len(all) != 3 || all["root-a"].Status != gen.ScanCompleted || all["root-a"].MissingFiles != 1 || all["root-a"].Counts == nil ||
		all["root-a"].Counts.Missing != 1 || *all["root-a"].Trigger != scanning.TriggerManual {
		t.Fatalf("owner scans = %+v", all)
	}
	scoped := roots(viewer)
	if len(scoped) != 1 || scoped["root-a"].RootId != "root-a" {
		t.Fatalf("scoped scans = %+v", scoped)
	}

	// The scoped stream sees root-a's completion and not root-b's.
	var got []string
	timeout := time.After(10 * time.Second)
	for !slices.ContainsFunc(got, func(line string) bool { return strings.Contains(line, `"rootId":"root-a"`) }) {
		select {
		case line := <-stream:
			got = append(got, line)
		case <-timeout:
			t.Fatalf("no root-a event:\n%s", strings.Join(got, "\n"))
		}
	}
	// Give root-b's event (published after root-a's) time to be filtered.
	deadline := time.After(1500 * time.Millisecond)
	for done := false; !done; {
		select {
		case line := <-stream:
			got = append(got, line)
		case <-deadline:
			done = true
		}
	}
	if joined := strings.Join(got, "\n"); strings.Contains(joined, "root-b") || !strings.Contains(joined, "event: library.scan_completed") {
		t.Fatalf("scoped stream:\n%s", joined)
	}
}

// Two nodes share the app's migrated database: only the lease holder
// watches a root; after it stops, the other node takes the lease, queues
// the takeover light scan, and writes fenced by the old token fail.
func TestLibraryWatchLeaseHandoverOnOneDatabase(t *testing.T) {
	checkPlatformEngines(t, checkLibraryWatchLeaseHandover)
}

func checkLibraryWatchLeaseHandover(t *testing.T, database store.DatabaseConfig) {
	ctx := t.Context()
	oldTTL, oldFollow := scanLeaseTTL, scanLeaseFollow
	// Two seconds leaves renewals (every TTL/3) headroom on a loaded -race runner.
	scanLeaseTTL, scanLeaseFollow = 2*time.Second, 50*time.Millisecond
	t.Cleanup(func() { scanLeaseTTL, scanLeaseFollow = oldTTL, oldFollow })
	config := rootFolderTestConfig(t, false)
	config.NodeID = "node-a"
	config.Database = database
	core, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Close() })
	root, err := libraryroots.DefaultMovieRoot(ctx, core.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	lease := libraryscan.LeaseName(root.ID)
	takeovers := func() int {
		jobs, err := core.store.Queue.JobList(ctx, river.NewJobListParams().Kinds("library_scan").States(pendingJobStates...).First(100))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, job := range jobs.Jobs {
			var args scanning.Args
			if json.Unmarshal(job.EncodedArgs, &args) == nil && args.Trigger == scanning.TriggerTakeover {
				n++
			}
		}
		return n
	}
	core.startScans(ctx)
	waitUntil(t, ctx, func() bool {
		node, live, _ := core.scans.LeaseHolder(ctx, lease)
		return node == "node-a" && live && takeovers() == 1
	})
	held, ok, err := core.scans.AcquireLease(ctx, lease)
	if err != nil || !ok {
		t.Fatalf("holder re-acquire = %v %v", ok, err)
	}

	peer := core
	if database.IsPostgres() {
		config.StateDir = t.TempDir()
		config.NodeID = "node-b"
		peer, err = Open(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = peer.Close() })
	}
	acquired := make(chan libraryscan.Lease, 4)
	other := &libraryscan.Supervisor{
		Leases: &libraryscan.Leases{
			DB: peer.store.State.DB, Node: "node-b", TTL: scanLeaseTTL, Pool: libraryscan.LeasePool,
		},
		Follow: scanLeaseFollow,
		Acquired: func(ctx context.Context, root libraryscan.WatchRoot, lease libraryscan.Lease) {
			peer.scanService().WatcherAcquired(ctx, root, lease)
			acquired <- lease
		},
		Schedule: peer.scanService().WatcherSchedule,
	}
	other.Sync(ctx, []libraryscan.WatchRoot{{ID: root.ID, Path: root.Path}})
	t.Cleanup(other.Stop)
	select {
	case got := <-acquired:
		t.Fatalf("node-b took a held lease: %+v", got)
	case <-time.After(3 * scanLeaseTTL):
	}

	// Drain the queued takeover scan so node-b's takeover queues a new one.
	if err := core.scanService().Run(ctx, scanning.Args{RootID: root.ID, Mode: "light", Trigger: scanning.TriggerTakeover}); err != nil {
		t.Fatal(err)
	}
	if _, err := core.store.Catalog.LibraryScan.Delete().Exec(ctx); err != nil {
		t.Fatal(err)
	}
	jobs, err := core.store.Queue.JobList(ctx, river.NewJobListParams().Kinds("library_scan").States(pendingJobStates...))
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs.Jobs {
		if _, err := core.store.Queue.JobCancel(ctx, job.ID); err != nil {
			t.Fatal(err)
		}
	}

	core.stopScans()
	var next libraryscan.Lease
	select {
	case next = <-acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("node-b never took the lease")
	}
	if next.Token <= held.Token {
		t.Fatalf("token did not advance: %d → %d", held.Token, next.Token)
	}
	waitUntil(t, ctx, func() bool {
		node, live, _ := other.Leases.Holder(ctx, lease)
		return node == "node-b" && live && takeovers() == 1
	})
	// node-a's stale lease no longer fences writes: its watcher scans are dropped.
	core.scanService().WatcherSchedule(ctx, libraryscan.WatchRoot{ID: root.ID, Path: root.Path}, held, []string{"Stale (2000)"})
	jobs, err = core.store.Queue.JobList(ctx, river.NewJobListParams().Kinds("library_scan").States(pendingJobStates...).First(100))
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs.Jobs {
		if strings.Contains(string(job.EncodedArgs), "Stale (2000)") {
			t.Fatal("a stale lease holder queued a scan")
		}
	}
	peer.scanService().WatcherSchedule(ctx, libraryscan.WatchRoot{ID: root.ID, Path: root.Path}, next, []string{"Fresh (2001)"})
	jobs, err = core.store.Queue.JobList(ctx, river.NewJobListParams().Kinds("library_scan").States(pendingJobStates...).First(100))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(jobs.Jobs, func(job *rivertype.JobRow) bool { return strings.Contains(string(job.EncodedArgs), "Fresh (2001)") }) {
		t.Fatal("the current holder could not queue a scan")
	}
}

var pendingJobStates = []rivertype.JobState{
	rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateScheduled,
}
