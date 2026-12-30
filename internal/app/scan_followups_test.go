package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	scanrow "github.com/gpdl49/bonnyread/internal/platform/store/ent/libraryscan"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Follow-ups to the library scan (#43) and automatic grab (#44) packages.
// Every title and path is invented for Bonnyread.

// scanFixture is an opened app with its default movie root.
type scanFixture struct {
	t    *testing.T
	ctx  context.Context
	core *App
	root *ent.RootFolder
}

func newScanFixture(t *testing.T) *scanFixture {
	t.Helper()
	ctx := t.Context()
	core, err := Open(ctx, rootFolderTestConfig(t, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Close() })
	root, err := libraryroots.DefaultMovieRoot(ctx, core.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	return &scanFixture{t: t, ctx: ctx, core: core, root: root}
}

func (f *scanFixture) scan(mode libraryscan.Mode) libraryscan.Counts {
	f.t.Helper()
	if err := f.core.scanService().Run(f.ctx, scanning.Args{RootID: f.root.ID, Mode: string(mode), Trigger: scanning.TriggerManual}); err != nil {
		f.t.Fatal(err)
	}
	row, err := f.core.store.Catalog.LibraryScan.Get(f.ctx, f.root.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	var counts libraryscan.Counts
	if err := json.Unmarshal(row.Counts, &counts); err != nil {
		f.t.Fatal(err)
	}
	return counts
}

// movie catalogues a movie with one file, adopted at its folder unless
// slotPath is false.
func (f *scanFixture) movie(title string, year int, rel string, slotPath bool) (*catalogrow.Movie, *ent.CatalogFile) {
	f.t.Helper()
	info, err := os.Stat(filepath.Join(f.root.Path, filepath.FromSlash(rel)))
	if err != nil {
		f.t.Fatal(err)
	}
	in := moviecatalog.MovieInput{Title: title, Year: year}
	if slotPath {
		in.Placement = &moviecatalog.MoviePlacement{RootID: f.root.ID, Folder: path.Dir(rel)}
	}
	m := newTestMovie(f.t, f.core.store, in)
	return m, addTestMovieFile(f.t, f.core.store, m.ID, f.root.ID, rel, info.Size(), catalogfile.SourceImport)
}

func eventData(t *testing.T, e *ent.Event, into any) {
	t.Helper()
	if err := json.Unmarshal(e.Data, into); err != nil {
		t.Fatal(err)
	}
}

// Item 2: a move to another folder carries the adopted slot path along,
// fenced on the slot path the scan saw, audited and published as slot.moved.
func TestScanMovesAdoptedSlotPathWithItsFile(t *testing.T) {
	f := newScanFixture(t)
	writeTree(t, f.root.Path, map[string]string{
		"Alpha (2001)/Alpha (2001).mkv":        "alpha video",
		"Beta (2002)/Beta (2002).mkv":          "beta video",
		"Beta (2002)/Beta (2002) Extended.mkv": "beta extended",
	})
	alpha, alphaFile := f.movie("Alpha", 2001, "Alpha (2001)/Alpha (2001).mkv", true)
	beta, _ := f.movie("Beta", 2002, "Beta (2002)/Beta (2002).mkv", true)
	addTestMovieFile(t, f.core.store, beta.ID, f.root.ID, "Beta (2002)/Beta (2002) Extended.mkv", 13, catalogfile.SourceImport)
	f.scan(libraryscan.ModeFull) // records mtimes and keys for move detection

	// Alpha's folder is renamed; one of Beta's two files moves out.
	if err := os.Rename(filepath.Join(f.root.Path, "Alpha (2001)"), filepath.Join(f.root.Path, "Alpha (2001) Remastered")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root.Path, "Beta Extras"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(f.root.Path, "Beta (2002)/Beta (2002) Extended.mkv"),
		filepath.Join(f.root.Path, "Beta Extras/Beta (2002) Extended.mkv")); err != nil {
		t.Fatal(err)
	}
	mark := lastEventID(t, f.core)
	if counts := f.scan(libraryscan.ModeFull); counts.Moved != 2 {
		t.Fatalf("counts = %+v", counts)
	}
	got := testMovie(t, f.core.store.Catalog, alpha.ID)
	want := filepath.Join(f.root.Path, "Alpha (2001) Remastered")
	if got.SlotPath != want {
		t.Fatalf("alpha slot path = %q, want %q", got.SlotPath, want)
	}
	// Beta keeps a file in its folder, so its slot stays.
	if got := testMovie(t, f.core.store.Catalog, beta.ID); got.SlotPath != beta.SlotPath {
		t.Fatalf("beta slot path moved to %q", got.SlotPath)
	}
	var moved []gen.LibraryEvent
	for _, e := range scanEvents(t, f.core, mark) {
		if e.Type == string(gen.SlotMovedEvent) {
			var body gen.LibraryEvent
			eventData(t, e, &body)
			moved = append(moved, body)
		}
	}
	if len(moved) != 1 || *moved[0].ItemId != alpha.APIID() || *moved[0].MediaFileId != strconv.FormatInt(alphaFile.ID, 10) ||
		*moved[0].From != alpha.SlotPath || *moved[0].To != want || moved[0].RootId != f.root.ID {
		t.Fatalf("slot.moved events = %+v", moved)
	}
	audits, err := f.core.store.Catalog.AuditEvent.Query().Where(auditevent.ActionEQ("movie.slot_path_moved")).All(f.ctx)
	if err != nil || len(audits) != 1 || audits[0].TargetID != alpha.APIID() || audits[0].ActorSystem != "job:library_scan" ||
		audits[0].Outcome != auditevent.OutcomeOk {
		t.Fatalf("audit = %+v (%v)", audits, err)
	}
	if !isScanEvent(string(gen.SlotMovedEvent)) {
		t.Fatal("slot.moved is not filtered by root scope")
	}

	// Fenced: a slot path changed since the scan read it is left alone.
	view := testMovie(t, f.core.store.Catalog, alpha.ID)
	if err := f.core.store.Catalog.TitleSlot.UpdateOneID(view.TitleSlotID).SetPath("Elsewhere Alpha").Exec(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(f.root.Path, "Alpha (2001) Remastered"), filepath.Join(f.root.Path, "Alpha Again")); err != nil {
		t.Fatal(err)
	}
	if counts := f.scan(libraryscan.ModeFull); counts.Moved != 1 {
		t.Fatalf("second move counts = %+v", counts)
	}
	if got := testMovie(t, f.core.store.Catalog, alpha.ID); got.Folder != "Elsewhere Alpha" {
		t.Fatalf("fenced slot path overwritten: %q", got.SlotPath)
	}
}

type fakeProber struct {
	mu    sync.Mutex
	info  *libraryscan.MediaInfo
	paths []string
}

func (p *fakeProber) Probe(_ context.Context, path string) (libraryscan.MediaInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paths = append(p.paths, path)
	if p.info == nil {
		return libraryscan.MediaInfo{}, errors.New("probe failed")
	}
	return *p.info, nil
}

// Item 3: a changed file is examined again. The probe decides the
// resolution, the stored quality replaces the name parse in evaluation, and
// the movie becomes an upgrade candidate.
func TestScanReexaminesChangedFileQuality(t *testing.T) {
	f := newScanFixture(t)
	const rel = "Lantern Harbor (2024)/Lantern.Harbor.2024.1080p.BluRay.x264-Beta.mkv"
	writeTree(t, f.root.Path, map[string]string{rel: "bluray 1080p"})
	m, file := f.movie("Lantern Harbor", 2024, rel, false)
	profile, err := f.core.store.Catalog.QualityProfile.Create().SetName("Rescan HD").SetItems([]model.QualityProfileItem{
		{Name: "Bluray-720p", Qualities: []string{"Bluray-720p"}, Allowed: true},
		{Name: "Bluray-1080p", Qualities: []string{"Bluray-1080p"}, Allowed: true},
	}).SetCutoff("Bluray-1080p").SetUpgradesAllowed(true).Save(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.core.store.Catalog.SlotProfile.Update().Where(slotprofile.SlotEQ(Slot)).SetQualityProfileID(profile.ID).Exec(f.ctx); err != nil {
		t.Fatal(err)
	}
	wanted := func() bool {
		t.Helper()
		ok, err := moviework.AutomaticWanted(f.ctx, arr.Engine{}, f.core.store.Catalog, testMovie(t, f.core.store.Catalog, m.ID))
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	quality := func() string {
		t.Helper()
		row, err := f.core.store.Catalog.CatalogFile.Get(f.ctx, file.ID)
		if err != nil {
			t.Fatal(err)
		}
		return row.Quality
	}
	prober := &fakeProber{}
	f.core.scans.SetProber(prober)

	// The shared subtitle pass may probe the file (RDM-006); quality is
	// only re-derived for a changed file.
	f.scan(libraryscan.ModeFull)
	if quality() != "" || wanted() {
		t.Fatalf("first scan examined an unchanged file: quality=%q probes=%v", quality(), prober.paths)
	}

	// Without a usable probe the name decides.
	writeTree(t, f.root.Path, map[string]string{rel: "bluray 1080p, rewritten"})
	if counts := f.scan(libraryscan.ModeLight); counts.Changed != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	if quality() != "Bluray-1080p" || wanted() {
		t.Fatalf("name-only quality = %q wanted=%t", quality(), wanted())
	}

	// The file is replaced by a 720p encode under the same name.
	prober.info = &libraryscan.MediaInfo{Width: 1280, Height: 720, Codec: "h264"}
	writeTree(t, f.root.Path, map[string]string{rel: "a smaller 720p encode"})
	if counts := f.scan(libraryscan.ModeFull); counts.Changed != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	if quality() != "Bluray-720p" {
		t.Fatalf("probed quality = %q", quality())
	}
	if want := filepath.Join(f.root.Path, filepath.FromSlash(rel)); prober.paths[len(prober.paths)-1] != want {
		t.Fatalf("probed %v, want %s", prober.paths, want)
	}
	if !wanted() {
		t.Fatal("a file below the cutoff is not an upgrade candidate")
	}
	eval, err := moviework.LoadEvaluation(f.ctx, arr.Engine{}, f.core.store.Catalog, testMovie(t, f.core.store.Catalog, m.ID), evaluate.Automatic)
	if err != nil || len(eval.Target.Incumbents) != 1 || eval.Target.Incumbents[0].Quality.Quality != "Bluray-720p" {
		t.Fatalf("incumbents = %+v (%v)", eval.Target.Incumbents, err)
	}
	// An import that rewrites the path drops the scan's quality.
	if err := f.core.store.Transact(f.ctx, func(tx *store.Tx) error {
		_, err := moviework.WriteRootFile(f.ctx, tx, f.root.ID, m.ID, rel, 99, catalogfile.SourceImport)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if quality() != "" {
		t.Fatalf("quality after import = %q", quality())
	}
}

func TestFileQualityPrefersProbeResolution(t *testing.T) {
	for _, tc := range []struct {
		name string
		info *libraryscan.MediaInfo
		want string
	}{
		{"Lantern.Harbor.2024.1080p.BluRay.x264-Beta", nil, "Bluray-1080p"},
		{"Lantern.Harbor.2024.1080p.BluRay.x264-Beta", &libraryscan.MediaInfo{Width: 1280, Height: 536}, "Bluray-720p"},
		{"Lantern.Harbor.2024.1080p.WEB-DL.H264-Alpha", &libraryscan.MediaInfo{Width: 3840, Height: 1600}, "WEBDL-2160p"},
		{"Lantern.Harbor.2024.2160p.BluRay.REMUX-Beta", &libraryscan.MediaInfo{Width: 1920, Height: 1080}, "Remux-1080p"},
		{"Lantern Harbor (2024)", nil, ""},
	} {
		if got := (moviework.Scanner{}).FileQuality(arr.Engine{}, tc.name, "", tc.info); got != tc.want {
			t.Errorf("fileQuality(%q, %+v) = %q, want %q", tc.name, tc.info, got, tc.want)
		}
	}
	if got := (tv.Scanner{}).FileQuality(arr.Engine{}, "Harbor.Signal.S01.2160p.COMPLETE.UHD.BluRay.HEVC-QUAY", "", nil); got != "Bluray-2160p" {
		t.Errorf("TV file quality = %q, want Bluray-2160p", got)
	}
}

// Item 4: a file a scan links in place sends file.imported with fromScan.
func TestScanLinkSendsFileImportedNotification(t *testing.T) {
	f := newScanFixture(t)
	writeTree(t, f.root.Path, map[string]string{"Gamma (2003)/Gamma (2003).mkv": "gamma"})
	m, _ := f.movie("Gamma", 2003, "Gamma (2003)/Gamma (2003).mkv", true)
	f.scan(libraryscan.ModeFull)
	// The catalogued file goes away and another copy of the movie appears.
	if err := os.Remove(filepath.Join(f.root.Path, "Gamma (2003)/Gamma (2003).mkv")); err != nil {
		t.Fatal(err)
	}
	writeTree(t, f.root.Path, map[string]string{"Gamma (2003)/Gamma (2003) 1080p.mkv": "gamma, again"})
	mark := lastEventID(t, f.core)
	if counts := f.scan(libraryscan.ModeFull); counts.New != 1 || counts.Missing != 1 {
		t.Fatalf("counts = %+v", counts)
	}
	linked, err := f.core.store.Catalog.CatalogFile.Query().Where(catalogfile.PathEQ("Gamma (2003)/Gamma (2003) 1080p.mkv")).Only(f.ctx)
	if err != nil || linked.Source == nil || *linked.Source != catalogfile.SourceRescan {
		t.Fatalf("linked = %+v (%v)", linked, err)
	}
	events, err := f.core.store.Catalog.Event.Query().Where(event.IDGT(mark), event.TopicEQ("notifications")).All(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Type != contract.FileImported {
		t.Fatalf("notification events = %v", eventTypes(events))
	}
	var source contract.Source
	eventData(t, events[0], &source)
	var data gen.NotificationImportData
	if err := json.Unmarshal(source.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.FromScan == nil || !*data.FromScan || data.Source != "rescan" || data.TransferMethod != "in_place" ||
		data.DownloadId != nil || data.File.Id != strconv.FormatInt(linked.ID, 10) || data.File.RootId != f.root.ID ||
		data.File.Path != linked.Path || data.SourcePath != linked.Path || len(data.Targets) != 1 || data.Targets[0].ItemId != m.APIID() ||
		source.Subject.Kind != "movie" || source.Subject.ID != m.APIID() || source.Actor.Type != "system" {
		t.Fatalf("file.imported = %+v %s", source, source.Data)
	}
	// A later unchanged scan sends nothing more.
	mark = lastEventID(t, f.core)
	f.scan(libraryscan.ModeFull)
	if n, _ := f.core.store.Catalog.Event.Query().Where(event.IDGT(mark), event.TopicEQ("notifications")).Count(f.ctx); n != 0 {
		t.Fatalf("unchanged scan sent %d notifications", n)
	}
}

// Item 5: per-root scan settings through the root-folder resource.
func TestRootFolderScanSettings(t *testing.T) {
	f := newScanFixture(t)
	resource, err := f.core.GetRootFolder(f.ctx, f.root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resource.Scan != (gen.RootFolderScanSettings{Watch: true, FullIntervalSeconds: 43200, LightIntervalSeconds: 3600}) {
		t.Fatalf("defaults = %+v", resource.Scan)
	}
	watch, full, light := false, 86400, 1800
	updated, err := f.core.ReplaceRootFolder(f.ctx, f.root.ID, httpapi.NamingETag(resource.Version), gen.RootFolderUpdateInput{
		Scan: &gen.RootFolderScanSettingsInput{Watch: &watch, FullIntervalSeconds: &full, LightIntervalSeconds: &light}})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Scan != (gen.RootFolderScanSettings{Watch: false, FullIntervalSeconds: 86400, LightIntervalSeconds: 1800}) ||
		updated.Version != resource.Version+1 {
		t.Fatalf("updated = %+v", updated)
	}
	list, err := f.core.ListRootFolders(f.ctx)
	if err != nil || len(list.Roots) != 1 || list.Roots[0].Scan != updated.Scan {
		t.Fatalf("list = %+v (%v)", list, err)
	}
	row, err := f.core.store.Catalog.LibraryScan.Get(f.ctx, f.root.ID)
	if err != nil || row.Watch || row.IntervalS != 86400 || row.LightIntervalS != 1800 {
		t.Fatalf("scan row = %+v (%v)", row, err)
	}
	// Partial input keeps the other values; invalid combinations are refused.
	enabled := true
	if updated, err = f.core.ReplaceRootFolder(f.ctx, f.root.ID, httpapi.NamingETag(updated.Version), gen.RootFolderUpdateInput{
		Scan: &gen.RootFolderScanSettingsInput{Watch: &enabled}}); err != nil || updated.Scan.FullIntervalSeconds != 86400 || !updated.Scan.Watch {
		t.Fatalf("partial update = %+v (%v)", updated.Scan, err)
	}
	for _, input := range []gen.RootFolderScanSettingsInput{
		{LightIntervalSeconds: ptr(90000)}, {FullIntervalSeconds: ptr(60)}, {LightIntervalSeconds: ptr(60)},
	} {
		_, err := f.core.ReplaceRootFolder(f.ctx, f.root.ID, httpapi.NamingETag(updated.Version), gen.RootFolderUpdateInput{Scan: &input})
		var p *httpapi.Problem
		if !errors.As(err, &p) || p.Status != http.StatusUnprocessableEntity || p.Code != "validation_failed" {
			t.Fatalf("invalid %+v: %v", input, err)
		}
	}
	if row, _ := f.core.store.Catalog.LibraryScan.Get(f.ctx, f.root.ID); row.LightIntervalS != 1800 {
		t.Fatalf("a refused update was stored: %+v", row)
	}

	// The scheduler uses the root's light interval.
	queued := func() []scanning.Args {
		t.Helper()
		jobs, err := f.core.store.Queue.JobList(f.ctx, river.NewJobListParams().Kinds("library_scan").States(pendingJobStates...).First(10))
		if err != nil {
			t.Fatal(err)
		}
		var out []scanning.Args
		for _, job := range jobs.Jobs {
			var args scanning.Args
			if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
				t.Fatal(err)
			}
			out = append(out, args)
			if _, err := f.core.store.Queue.JobCancel(f.ctx, job.ID); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	now := time.Now()
	setTimes := func(sinceFinish time.Duration) {
		t.Helper()
		if err := f.core.store.Catalog.LibraryScan.UpdateOneID(f.root.ID).SetStatus(scanrow.StatusCompleted).
			SetLastFullAtMs(now.UnixMilli()).SetFinishedAtMs(now.Add(-sinceFinish).UnixMilli()).Exec(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	queued()
	setTimes(20 * time.Minute)
	if err := f.core.scanService().QueueDueScans(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got := queued(); len(got) != 0 {
		t.Fatalf("queued before the light interval: %+v", got)
	}
	setTimes(31 * time.Minute)
	if err := f.core.scanService().QueueDueScans(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got := queued(); len(got) != 1 || got[0].Mode != string(libraryscan.ModeLight) {
		t.Fatalf("queued after the light interval: %+v", got)
	}
}

func ptr[T any](v T) *T { return &v }

// Item 1: the import executor suppresses watcher events for the file it
// writes and the folders it creates.
func TestImportSuppressesWatcherForItsWrites(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	core, config := openNamingTestApp(t, SettingsPreviewSource{}, false)
	const marker = "018f29b0-7a50-7afe-aada-7a1bee152099"
	storage := filepath.Join(config.DownloadDir, nzbfast.Category, marker)
	if err := os.MkdirAll(storage, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, "Original.MKV"), []byte("synthetic payload"), 0o444); err != nil {
		t.Fatal(err)
	}
	core.downloader = &fakeDownloader{root: config.DownloadDir, marker: marker}
	if err := core.store.Transact(ctx, func(tx *store.Tx) error {
		movie, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: "Quiet Harbor", Year: 2024, Slot: Slot})
		if err != nil {
			return err
		}
		if err := tx.Catalog.Download.Create().SetID(marker).SetPhase(download.PhaseDownloading).
			SetReleaseTitle("Quiet.Harbor.2024.1080p.WEB-DL.H264-Alpha").SetReleaseID("fixture:download").
			SetNzbURL("http://127.0.0.1:1/example").SetAddIntent(true).SetClientID("NZB-fixture").Exec(ctx); err != nil {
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
	if err := core.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = core.Stop(shutdown)
	}()
	var row *ent.Download
	waitUntil(t, ctx, func() bool {
		var err error
		row, err = core.store.Catalog.Download.Get(ctx, marker)
		return err == nil && row.Phase == download.PhaseImported
	})
	root, err := libraryroots.DefaultMovieRoot(ctx, core.store.Catalog)
	if err != nil {
		t.Fatal(err)
	}
	rel := filepath.ToSlash(row.LibraryPath)
	if !core.scans.Suppressed(root.ID, rel) || !core.scans.Suppressed(root.ID, filepath.ToSlash(filepath.Dir(row.LibraryPath))) {
		t.Fatalf("import of %s is not suppressed", rel)
	}
	if core.scans.Suppressed(root.ID, filepath.ToSlash(filepath.Dir(row.LibraryPath))+"/operator.srt") {
		t.Fatal("suppression covers the folder's other contents")
	}
	// Past the watcher's debounce, our own write has queued no watcher scan.
	time.Sleep(scanDebounce + time.Second)
	jobs, err := core.store.Queue.JobList(ctx, river.NewJobListParams().Kinds("library_scan").First(100))
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range jobs.Jobs {
		var args scanning.Args
		if err := json.Unmarshal(job.EncodedArgs, &args); err == nil && args.Trigger == scanning.TriggerWatcher {
			t.Fatalf("the import queued a watcher scan: %+v", args)
		}
	}
}

// failingDownloader reports every submitted download as failed.
type failingDownloader struct{}

func (failingDownloader) Verify(context.Context, string) error { return nil }
func (failingDownloader) Add(context.Context, string, []byte) (nzbfast.AddReceipt, error) {
	return nzbfast.AddReceipt{}, nzbfast.ErrRejected
}
func (failingDownloader) Observe(context.Context, string, string) (nzbfast.Observation, error) {
	return nzbfast.Observation{Phase: "failed", Detail: "client_failed"}, nil
}

// Item 6 (#44 decision 4): when a grabbed download fails, the slot's best
// fallback hold is grabbed at once through the resolve job and startGrab.
func TestFailedGrabPromotesFallbackHold(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the real River workers")
	}
	h := newAutograbHarness(t)
	h.useUpgradeProfile()
	published := h.now.Add(-48 * time.Hour)
	result := h.run(grabdecision.SourceRss, h.now, h.candidate(blurayBeta, published), h.candidate(webAlpha, published),
		h.candidate(webBeta, published))
	if result.Grabbed == nil || result.Grabbed.ReleaseTitle != blurayBeta {
		t.Fatalf("grabbed %+v", result)
	}
	holds := h.holds()
	if holds[webAlpha] == nil || holds[webAlpha].Reason != pendinggrab.ReasonFallback ||
		holds[webBeta] == nil || holds[webBeta].Reason != pendinggrab.ReasonFallback {
		t.Fatalf("fallback holds = %+v", holds)
	}
	// The second-best hold has expired: it is never promoted.
	if err := h.app.store.Catalog.PendingGrab.UpdateOneID(holds[webBeta].ID).SetExpiresAt(h.now.Add(-time.Minute)).Exec(h.ctx); err != nil {
		t.Fatal(err)
	}

	h.app.downloader = failingDownloader{}
	ctx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	if err := h.app.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = h.app.Stop(stop)
	}()
	waitUntil(t, ctx, func() bool {
		n, err := h.app.store.Catalog.Download.Query().Where(download.ReleaseTitleEQ(webAlpha)).Count(ctx)
		return err == nil && n == 1
	})
	failed, err := h.app.store.Catalog.Download.Query().Where(download.ReleaseTitleEQ(blurayBeta)).Only(ctx)
	if err != nil || failed.Phase != download.PhaseFailed {
		t.Fatalf("bluray download = %+v (%v)", failed, err)
	}
	d := h.latest(webAlpha)
	if d.Verdict != grabdecision.VerdictGrabbed || d.Source != grabdecision.SourceResolve {
		t.Fatalf("promoted decision = %+v", d)
	}
	if hold := h.holds()[webAlpha]; hold != nil {
		t.Fatalf("promoted hold kept: %+v", hold)
	}
	if n, _ := h.app.store.Catalog.Download.Query().Where(download.ReleaseTitleEQ(webBeta)).Count(ctx); n != 0 {
		t.Fatal("an expired fallback hold was grabbed")
	}
}

// promoteFallback queues nothing without an unexpired fallback hold, and
// nothing for adopted (read-only) movies.
func TestPromoteFallbackNeedsAnUnexpiredHold(t *testing.T) {
	h := newAutograbHarness(t)
	resolveJobs := func() int {
		t.Helper()
		jobs, err := h.app.store.Queue.JobList(h.ctx, river.NewJobListParams().Kinds(moviework.PendingResolveArgs{}.Kind()).First(10))
		if err != nil {
			t.Fatal(err)
		}
		return len(jobs.Jobs)
	}
	promote := func() {
		t.Helper()
		if err := h.app.store.Transact(h.ctx, func(tx *store.Tx) error { return h.app.movieSearch().PromoteFallback(h.ctx, tx, h.movie, h.now) }); err != nil {
			t.Fatal(err)
		}
	}
	promote()
	if n := resolveJobs(); n != 0 {
		t.Fatalf("resolve jobs without holds = %d", n)
	}
	c := h.candidate(webAlpha, h.now)
	expired := h.now.Add(-time.Second)
	if err := h.app.store.Catalog.PendingGrab.Create().SetItemID(h.movie).SetSlot(Slot).SetReleaseKey(c.Key()).SetIndexerID(h.indexer).
		SetTitle(webAlpha).SetRelease(c.Release).SetSource(pendinggrab.SourceRss).SetReason(pendinggrab.ReasonFallback).
		SetFirstSeenAt(h.now).SetWindowStart(h.now).SetDueAt(h.now).SetExpiresAt(expired).Exec(h.ctx); err != nil {
		t.Fatal(err)
	}
	promote()
	if n := resolveJobs(); n != 0 {
		t.Fatalf("resolve jobs with an expired hold = %d", n)
	}
	if err := h.app.store.Catalog.PendingGrab.Update().SetExpiresAt(h.now.Add(evaluation.FallbackTTL)).Exec(h.ctx); err != nil {
		t.Fatal(err)
	}
	promote()
	if n := resolveJobs(); n != 1 {
		t.Fatalf("resolve jobs with a fallback hold = %d", n)
	}
}
