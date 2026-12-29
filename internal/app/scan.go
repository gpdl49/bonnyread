package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	scanrow "github.com/gpdl49/bonnyread/internal/platform/store/ent/libraryscan"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/unmappedfile"
)

// scanQueue runs library scans beside the workflow queue so a long walk
// never delays an import (IMP-093 places scans on the io queue).
const scanQueue = "library_scan"

// Scan timing. Tests replace the variables.
var (
	// scanScheduleInterval is how often due scans are queued (IMP-081).
	scanScheduleInterval = 5 * time.Minute
	scanGrace            = libraryscan.DefaultGrace
	scanDebounce         = libraryscan.DefaultDebounce
	scanLeaseTTL         = libraryscan.DefaultLeaseTTL
	scanLeaseFollow      = libraryscan.DefaultLeaseFollow
)

// Scan triggers recorded on the LibraryScan row.
const (
	scanTriggerManual   = "manual"
	scanTriggerSchedule = "schedule"
	scanTriggerWatcher  = "watcher"
	scanTriggerTakeover = "watcher_takeover"
	// scanTriggerLibraryImport rescans a folder a library import adopted.
	scanTriggerLibraryImport = "library_import"
	scanModeSchedule         = "schedule"
)

type scanArgs struct {
	RootID  string `json:"rootId,omitempty"`
	Mode    string `json:"mode"`
	Scope   string `json:"scope,omitempty"`
	Trigger string `json:"trigger"`
}

func (scanArgs) Kind() string { return "library_scan" }

func (scanArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: scanQueue, MaxAttempts: 3}
}

type scanWorker struct {
	river.WorkerDefaults[scanArgs]
	app *App
}

func (scanWorker) Timeout(*river.Job[scanArgs]) time.Duration { return 30 * time.Minute }

func (worker *scanWorker) Work(ctx context.Context, job *river.Job[scanArgs]) error {
	if job.Args.Mode == scanModeSchedule {
		return worker.app.queueDueScans(ctx)
	}
	return worker.app.runScan(ctx, job.Args)
}

// scanService holds this node's watcher supervisor (IMP-082).
type scanService struct {
	leases     *libraryscan.Leases
	supervisor *libraryscan.Supervisor
	suppressor *libraryscan.Suppressor
	// prober re-reads the media information of changed files; nil when no
	// ffprobe is available, and quality then comes from the name alone.
	prober libraryscan.Prober
	// importProber reads import sources for sample detection (IMP-031);
	// nil when this node has no ffprobe.
	importProber libraryscan.Prober

	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

func (app *App) setupScans(nodeID string) {
	if nodeID == "" {
		nodeID = "local"
	}
	service := &scanService{suppressor: &libraryscan.Suppressor{}, prober: libraryscan.FindFFprobe(), importProber: findImportProber()}
	service.leases = &libraryscan.Leases{
		DB: app.store.State.DB, Node: nodeID, TTL: scanLeaseTTL, Pool: libraryscan.LeasePool,
	}
	service.supervisor = &libraryscan.Supervisor{
		Leases: service.leases, Follow: scanLeaseFollow, Debounce: scanDebounce, Suppressor: service.suppressor,
		Acquired: app.watcherAcquired, Schedule: app.watcherSchedule,
	}
	app.scans = service
}

// startScans starts the watcher followers for video roots.
func (app *App) startScans(ctx context.Context) {
	service := app.scans
	if service == nil {
		return
	}
	service.mu.Lock()
	if service.cancel != nil {
		service.mu.Unlock()
		return
	}
	service.ctx, service.cancel = context.WithCancel(context.WithoutCancel(ctx))
	if app.store.IsPostgres() {
		service.done = make(chan struct{})
		go app.runPostgresWatchers(service.ctx, service.done)
		service.mu.Unlock()
		return
	}
	service.mu.Unlock()
	if err := app.syncWatchers(ctx); err != nil {
		slog.Warn("Library watchers did not start; periodic scans continue", "error", err)
	}
}

func (app *App) stopScans() {
	service := app.scans
	if service == nil {
		return
	}
	service.mu.Lock()
	cancel, done := service.cancel, service.done
	service.cancel, service.done = nil, nil
	service.mu.Unlock()
	if cancel != nil {
		cancel()
		if done != nil {
			<-done
		}
		service.supervisor.Stop()
	}
}

// syncWatchers follows the watcher lease of every video root that allows
// watching. Each PostgreSQL watcher refreshes independently.
func (app *App) syncWatchers(ctx context.Context) error {
	service := app.scans
	if service == nil {
		return nil
	}
	service.mu.Lock()
	running := service.ctx
	service.mu.Unlock()
	if running == nil || running.Err() != nil {
		return nil
	}
	app.rootMu.RLock()
	roots, err := scanRoots(app.store.Catalog).All(ctx)
	app.rootMu.RUnlock()
	if err != nil {
		return err
	}
	disabled, err := app.store.Catalog.LibraryScan.Query().Where(scanrow.WatchEQ(false)).IDs(ctx)
	if err != nil {
		return err
	}
	var watched []libraryscan.WatchRoot
	for _, root := range roots {
		if !slices.Contains(disabled, root.ID) {
			watched = append(watched, libraryscan.WatchRoot{ID: root.ID, Path: root.Path})
		}
	}
	if running.Err() == nil {
		service.supervisor.Sync(running, watched)
	}
	return nil
}

// watcherAcquired schedules a light scan of a root whose watcher lease this
// node just took (IMP-082), fenced by the lease (PLT-058).
func (app *App) watcherAcquired(ctx context.Context, root libraryscan.WatchRoot, lease libraryscan.Lease) {
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := libraryscan.Fence(ctx, tx.SQL, lease, tx.IsPostgres()); err != nil {
			return err
		}
		_, err := app.enqueueScan(ctx, tx, scanArgs{RootID: root.ID, Mode: string(libraryscan.ModeLight), Trigger: scanTriggerTakeover})
		return err
	})
	if err != nil && ctx.Err() == nil {
		slog.Warn("Could not queue the watcher takeover scan", "root", root.ID, "error", err)
	}
}

// watcherSchedule queues targeted scans of the folders the watcher saw
// change. A change directly in the root queues a full scan.
func (app *App) watcherSchedule(ctx context.Context, root libraryscan.WatchRoot, lease libraryscan.Lease, folders []string) {
	err := app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := libraryscan.Fence(ctx, tx.SQL, lease, tx.IsPostgres()); err != nil {
			return err
		}
		for _, folder := range folders {
			folder = libraryscan.SidecarScanScope(folder)
			args := scanArgs{RootID: root.ID, Mode: string(libraryscan.ModeTargeted), Scope: folder, Trigger: scanTriggerWatcher}
			if folder == "." {
				args.Mode, args.Scope = string(libraryscan.ModeFull), ""
			}
			if _, err := app.enqueueScan(ctx, tx, args); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && ctx.Err() == nil {
		slog.Warn("Could not queue watcher scans", "root", root.ID, "error", err)
	}
}

// SuppressWatch makes this node's watcher ignore, for a short window, the
// events of a root-relative file the import executor is about to write, and
// of the folders it may create on the way (IMP-082). Our own imports then do
// not queue a rescan. The suppression is in memory: a watcher that runs on
// another node still queues a harmless targeted scan.
func (app *App) SuppressWatch(rootID, rel string) {
	if app.scans != nil {
		app.scans.suppressor.TouchWrite(rootID, filepath.ToSlash(rel))
	}
}

// queueDueScans queues a full scan of each root whose interval elapsed, or
// else a light pass when the last scan is older than the root's light
// interval (IMP-081; both intervals are per-root settings).
func (app *App) queueDueScans(ctx context.Context) error {
	if !app.store.IsPostgres() {
		if err := app.syncWatchers(ctx); err != nil {
			slog.Warn("Could not refresh library watchers", "error", err)
		}
	}
	app.rootMu.RLock()
	roots, err := scanRoots(app.store.Catalog).IDs(ctx)
	app.rootMu.RUnlock()
	if err != nil {
		return err
	}
	now := time.Now()
	for _, id := range roots {
		err := app.store.Transact(ctx, func(tx *store.Tx) error {
			row, err := tx.Catalog.LibraryScan.Get(ctx, id)
			if err != nil && !ent.IsNotFound(err) {
				return err
			}
			mode := ""
			switch {
			case row == nil || row.LastFullAtMs == nil:
				mode = string(libraryscan.ModeFull)
			case now.Sub(time.UnixMilli(*row.LastFullAtMs)) >= time.Duration(row.IntervalS)*time.Second:
				mode = string(libraryscan.ModeFull)
			case row.FinishedAtMs == nil || now.Sub(time.UnixMilli(*row.FinishedAtMs)) >= time.Duration(row.LightIntervalS)*time.Second:
				mode = string(libraryscan.ModeLight)
			default:
				return nil
			}
			_, err = app.enqueueScan(ctx, tx, scanArgs{RootID: id, Mode: mode, Trigger: scanTriggerSchedule})
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

var pendingJobStates = []rivertype.JobState{
	rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateScheduled,
}

// enqueueScan queues a scan unless the same scan, or a full scan of the
// root, is already waiting. A running scan does not absorb a request: the
// disk may have changed after its walk.
func (app *App) enqueueScan(ctx context.Context, tx *store.Tx, args scanArgs) (*rivertype.JobRow, error) {
	match := river.NewJobListParams().Kinds(args.Kind()).First(1).States(pendingJobStates...).Where(
		`args ->> 'rootId' = @root AND (args ->> 'mode' = 'full' OR (args ->> 'mode' = @mode AND coalesce(args ->> 'scope', '') = @scope))`,
		river.NamedArgs{"root": args.RootID, "mode": args.Mode, "scope": args.Scope},
	)
	existing, err := app.store.Queue.JobListTx(ctx, tx.SQL, match)
	if err != nil {
		return nil, err
	}
	if len(existing.Jobs) != 0 {
		return existing.Jobs[0], nil
	}
	result, err := app.store.Queue.InsertTx(ctx, tx.SQL, args, nil)
	if err != nil {
		return nil, err
	}
	now := time.Now().UnixMilli()
	row, err := tx.Catalog.LibraryScan.Get(ctx, args.RootID)
	switch {
	case ent.IsNotFound(err):
		return result.Job, tx.Catalog.LibraryScan.Create().SetID(args.RootID).SetStatus(scanrow.StatusQueued).
			SetMode(scanrow.Mode(args.Mode)).SetTrigger(args.Trigger).SetQueuedAtMs(now).Exec(ctx)
	case err != nil:
		return nil, err
	case row.Status == scanrow.StatusRunning:
		return result.Job, row.Update().SetQueuedAtMs(now).AddVersion(1).Exec(ctx)
	default:
		return result.Job, row.Update().SetStatus(scanrow.StatusQueued).SetMode(scanrow.Mode(args.Mode)).
			SetTrigger(args.Trigger).SetQueuedAtMs(now).AddVersion(1).Exec(ctx)
	}
}

func scanRoots(catalog *ent.Client) *ent.RootFolderQuery {
	return catalog.RootFolder.Query().Where(rootfolder.MediaKindIn(rootfolder.MediaKindMovie, rootfolder.MediaKindTv))
}

// scanOutcome is what one scan of one root found and applied.
type scanOutcome struct {
	status scanrow.Status
	result libraryscan.Result
	err    string
	// qualities are the re-derived quality ids of changed files, by
	// MediaFile ID (IMP-079 item 2).
	qualities map[int]string
	// subtitles are keyed by canonical CatalogFile ID.
	subtitles map[int64]catalogSubtitleObservation
}

// runScan scans one root and applies the result to the catalog in one
// transaction. It only reads the root.
func (app *App) runScan(ctx context.Context, args scanArgs) error {
	app.rootMu.RLock()
	root, err := scanRoots(app.store.Catalog).Where(rootfolder.IDEQ(args.RootID)).Only(ctx)
	if err != nil {
		app.rootMu.RUnlock()
		return river.JobCancel(err)
	}
	// The root folder API cannot edit or remove the reserved TV root.
	// Release the lock before walking the library or probing its files.
	if root.ID == tvMonitoringRootID && root.MediaKind == rootfolder.MediaKindTv {
		app.rootMu.RUnlock()
	} else {
		defer app.rootMu.RUnlock()
	}
	started := time.Now().UnixMilli()
	if err := app.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := app.scanRow(ctx, tx, root.ID)
		if err != nil {
			return err
		}
		return row.Update().SetStatus(scanrow.StatusRunning).SetMode(scanrow.Mode(args.Mode)).
			SetTrigger(args.Trigger).SetStartedAtMs(started).AddVersion(1).Exec(ctx)
	}); err != nil {
		return err
	}
	outcome := scanOutcome{status: scanrow.StatusCompleted}
	dir, openErr := openScanRoot(root)
	if openErr != "" {
		outcome = scanOutcome{status: scanrow.StatusRootUnavailable, err: openErr}
		return app.finishScan(ctx, root, args, outcome, nil, nil)
	}
	defer dir.Close()
	input, err := app.scanInput(ctx, root, dir, args)
	var files []*ent.CatalogFile
	if err == nil {
		files, err = app.catalogScanFiles(ctx, root, dir, &input)
	}
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		outcome = scanOutcome{status: scanrow.StatusFailed, err: "unreadable_root"}
		_ = app.finishScan(ctx, root, args, outcome, nil, nil)
		return err
	}
	outcome.subtitles = app.observeScannedSubtitles(ctx, root, input.Listing, files)
	outcome.result = libraryscan.Reconcile(app.releaseParser, input)
	outcome.qualities = app.examineChanged(ctx, root, outcome.result)
	if outcome.result.RootEmpty {
		outcome.status = scanrow.StatusRootEmpty
	}
	return app.finishScan(ctx, root, args, outcome, dir, input.Known)
}

func (app *App) scanRow(ctx context.Context, tx *store.Tx, rootID string) (*ent.LibraryScan, error) {
	row, err := tx.Catalog.LibraryScan.Get(ctx, rootID)
	if ent.IsNotFound(err) {
		return tx.Catalog.LibraryScan.Create().SetID(rootID).Save(ctx)
	}
	return row, err
}

// openScanRoot opens a root for reading and checks its marker, so an
// unmounted root is never mistaken for an empty one. Legacy adoption roots
// may lack the marker.
func openScanRoot(root *ent.RootFolder) (*os.Root, string) {
	dir, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return nil, "root_unavailable"
	}
	switch err := placement.VerifyMarker(dir, root.Marker); {
	case err == nil:
	case errors.Is(err, placement.ErrRootMarkerMissing) && root.LegacyUnmarked:
	case errors.Is(err, placement.ErrRootMarkerMissing):
		dir.Close()
		return nil, "missing_marker"
	default:
		dir.Close()
		return nil, "marker_mismatch"
	}
	return dir, ""
}

func (app *App) scanInput(ctx context.Context, root *ent.RootFolder, dir *os.Root, args scanArgs) (libraryscan.Input, error) {
	input := libraryscan.Input{Mode: libraryscan.Mode(args.Mode), Scope: args.Scope, Grace: scanGrace}
	var err error
	if root.MediaKind == rootfolder.MediaKindTv {
		err = app.tvScanCatalog(ctx, root, &input)
	} else {
		err = app.movieScanCatalog(ctx, root, &input)
	}
	if err != nil {
		return input, err
	}
	ids := make([]int64, 0, len(input.Known))
	for _, known := range input.Known {
		ids = append(ids, int64(known.ID))
	}
	extras, err := app.store.Catalog.CatalogFileExtra.Query().
		// A metadata writer's sidecar (a hidden .plexmatch, a tvshow.nfo)
		// does not match the video's name, so reconciliation must not forget it.
		Where(catalogfileextra.FileIDIn(ids...), catalogfileextra.ContentHashIsNil()).All(ctx)
	if err != nil {
		return input, err
	}
	for _, extra := range extras {
		input.Extras = append(input.Extras, libraryscan.KnownExtra{ID: int(extra.ID), MediaFileID: int(extra.FileID), Path: extra.Path})
	}
	if input.Mode == libraryscan.ModeLight {
		for _, known := range input.Known {
			entry, ok, err := libraryscan.Stat(dir, known.Path)
			if err != nil {
				return input, err
			}
			if ok {
				input.Listing.Entries = append(input.Listing.Entries, entry)
			}
		}
	} else {
		input.Listing, err = libraryscan.Walk(ctx, dir, libraryscan.WalkOptions{Scope: args.Scope})
		if err != nil {
			return input, err
		}
	}
	input.NowMs = time.Now().UnixMilli()
	return input, nil
}

// movieScanCatalog loads a movie root's catalogued files and their movies.
func (app *App) movieScanCatalog(ctx context.Context, root *ent.RootFolder, input *libraryscan.Input) error {
	files, err := store.MovieFiles(ctx, app.store.Catalog, catalogfile.RootFolderIDEQ(root.ID))
	if err != nil {
		return err
	}
	movieIDs := make([]int64, 0, len(files))
	for _, file := range files {
		input.Known = append(input.Known, knownFile(file.CatalogFile, file.ItemID))
		movieIDs = append(movieIDs, file.ItemID)
	}
	movies, err := store.Movies(ctx, app.store.Catalog, item.IDIn(movieIDs...))
	if err != nil {
		return err
	}
	for _, m := range movies {
		input.Movies = append(input.Movies, libraryscan.Movie{ID: m.ID, Title: m.Title, Year: m.Year})
	}
	return nil
}

// tvScanCatalog loads a TV root's catalogued episode files and its series
// placements with their episodes (IMP-079 for TV). A known file's ItemID is
// its TitleSlot.
func (app *App) tvScanCatalog(ctx context.Context, root *ent.RootFolder, input *libraryscan.Input) error {
	input.TV = true
	files, err := store.TVFiles(ctx, app.store.Catalog, catalogfile.RootFolderIDEQ(root.ID))
	if err != nil {
		return err
	}
	for _, file := range files {
		known := knownFile(file.CatalogFile, file.TitleSlotID)
		known.EpisodeIDs = file.EpisodeIDs
		input.Known = append(input.Known, known)
	}
	placements, err := store.TVPlacements(ctx, app.store.Catalog, root.ID)
	if err != nil {
		return err
	}
	for _, placement := range placements {
		series := libraryscan.Series{TitleSlotID: placement.TitleSlot.ID, Folder: placement.TitleSlot.Path, Type: string(placement.SeriesType)}
		for _, episode := range placement.Episodes {
			row := libraryscan.Episode{ItemID: episode.Item.ID, Season: episode.Info.SeasonNumber, Number: episode.Info.EpisodeNumber,
				Absolute: valueOf(episode.Info.AbsoluteNumber), AirDate: valueOf(episode.Info.AirDate), Covered: episode.Covered}
			if episode.ItemSlot != nil {
				row.ItemSlotID = episode.ItemSlot.ID
			}
			series.Episodes = append(series.Episodes, row)
		}
		input.Series = append(input.Series, series)
	}
	return nil
}

func knownFile(file *ent.CatalogFile, owner int64) libraryscan.Known {
	known := libraryscan.Known{ID: int(file.ID), ItemID: owner, Path: file.Path, Size: file.SizeBytes,
		MtimeNs: file.MtimeNs, Key: valueOf(file.FileKey), Missing: file.State == catalogfile.StateMissing}
	if file.MissingSince != nil {
		known.MissingSinceMs = file.MissingSince.UnixMilli()
	}
	return known
}

// finishScan applies a scan result and records the scan in one
// transaction. Every change is re-checked against the current catalog (an
// import may have committed during the walk) and, for missing files,
// against the disk.
func (app *App) finishScan(ctx context.Context, root *ent.RootFolder, args scanArgs, outcome scanOutcome, dir *os.Root, known []libraryscan.Known) error {
	now := time.Now().UnixMilli()
	return app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := app.scanRow(ctx, tx, root.ID)
		if err != nil {
			return err
		}
		previous := row.Status
		counts := outcome.result.Counts
		changed := false
		if dir != nil {
			if err := applyScannedSubtitles(ctx, tx, root.ID, dir, outcome.subtitles, args.Mode != string(libraryscan.ModeLight)); err != nil {
				return err
			}
		}
		if dir != nil {
			applied, newUnmapped, err := app.applyScan(ctx, tx, audit, root, args, outcome, dir, known, now)
			if err != nil {
				return err
			}
			counts = applied
			changed = newUnmapped > 0 || applied.New+applied.Changed+applied.Moved+applied.Missing+applied.Reappeared+
				applied.Deleted+applied.ExtrasAdded+applied.ExtrasRemoved > 0
		}
		update := row.Update().SetStatus(outcome.status).SetMode(scanrow.Mode(args.Mode)).SetTrigger(args.Trigger).
			SetFinishedAtMs(now).SetError(outcome.err).AddVersion(1)
		if outcome.status == scanrow.StatusCompleted || outcome.status == scanrow.StatusRootEmpty {
			raw, err := json.Marshal(counts)
			if err != nil {
				return err
			}
			update.SetCounts(raw)
			if args.Mode == string(libraryscan.ModeFull) {
				update.SetLastFullAtMs(now)
			}
		}
		if err := update.Exec(ctx); err != nil {
			return err
		}
		// Unattended scans that found nothing new publish no event, so an
		// idle library does not grow the event log every hour.
		if args.Trigger != scanTriggerManual && !changed && previous == outcome.status {
			return nil
		}
		mode := gen.LibraryScanMode(args.Mode)
		status := gen.LibraryScanStatus(outcome.status)
		event := gen.LibraryEvent{Type: gen.ScanCompletedEvent, RootId: root.ID, Mode: &mode, Status: &status, Counts: genCounts(counts)}
		if args.Scope != "" {
			event.Scope = &args.Scope
		}
		return tx.Publish(ctx, "library", string(event.Type), event)
	})
}

func genCounts(counts libraryscan.Counts) *gen.LibraryScanCounts {
	return &gen.LibraryScanCounts{
		Scanned: counts.Scanned, New: counts.New, Changed: counts.Changed, Moved: counts.Moved, Missing: counts.Missing,
		Reappeared: counts.Reappeared, Deleted: counts.Deleted, Unmapped: counts.Unmapped,
		ExtrasAdded: counts.ExtrasAdded, ExtrasRemoved: counts.ExtrasRemoved,
	}
}

// applyScan writes a reconciliation. It never touches the disk except to
// re-check that a file it is about to mark missing is still absent. The
// returned counts describe what was applied.
func (app *App) applyScan(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, root *ent.RootFolder, args scanArgs, outcome scanOutcome,
	dir *os.Root, known []libraryscan.Known, now int64) (counts libraryscan.Counts, newUnmapped int, err error) {
	rootID, result := root.ID, outcome.result
	tv := root.MediaKind == rootfolder.MediaKindTv
	counts = libraryscan.Counts{Scanned: result.Counts.Scanned}
	byID := make(map[int]libraryscan.Known, len(known))
	for _, row := range known {
		byID[row.ID] = row
	}
	// affected holds movie items, or for TV the TitleSlots of changed
	// files; affectedSlots the TV ItemSlots whose coverage may change.
	affected := map[int64]bool{}
	affectedSlots := map[int64]bool{}
	client := tx.Catalog
	touchSlots := func(fileID int64) error {
		if !tv {
			return nil
		}
		links, err := client.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(fileID)).All(ctx)
		for _, link := range links {
			affectedSlots[link.ItemSlotID] = true
		}
		return err
	}
	// keyFor returns key unless another row already records it.
	keyFor := func(id int, key string) (string, error) {
		if key == "" {
			return "", nil
		}
		taken, err := client.CatalogFile.Query().Where(catalogfile.FileKeyEQ(key), catalogfile.IDNEQ(int64(id))).Exist(ctx)
		if taken || err != nil {
			return "", err
		}
		return key, nil
	}
	setPresent := func(update libraryscan.Update, state catalogfile.State) (bool, error) {
		key, err := keyFor(update.ID, update.Key)
		if err != nil {
			return false, err
		}
		builder := client.CatalogFile.Update().Where(catalogfile.IDEQ(int64(update.ID)), catalogfile.PathEQ(update.Path), catalogfile.StateEQ(state)).
			SetSizeBytes(update.Size).SetMtimeNs(update.MtimeNs).SetState(catalogfile.StatePresent).ClearMissingSince()
		if key != "" {
			builder.SetFileKey(key)
		}
		if quality, ok := outcome.qualities[update.ID]; ok && !update.Quiet {
			builder.SetQuality(quality)
		}
		n, err := builder.Save(ctx)
		return n == 1, err
	}
	for _, update := range result.Updates {
		ok, err := setPresent(update, catalogfile.StatePresent)
		if err != nil {
			return counts, 0, err
		}
		if ok && !update.Quiet {
			counts.Changed++
			affected[byID[update.ID].ItemID] = true
		}
	}
	for _, update := range result.Reappeared {
		ok, err := setPresent(update, catalogfile.StateMissing)
		if err != nil {
			return counts, 0, err
		}
		if ok {
			counts.Reappeared++
			affected[byID[update.ID].ItemID] = true
			if err := touchSlots(int64(update.ID)); err != nil {
				return counts, 0, err
			}
		}
	}
	for _, move := range result.Moves {
		taken, err := client.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID), catalogfile.PathEQ(move.To)).Exist(ctx)
		if err != nil {
			return counts, 0, err
		}
		if taken {
			continue
		}
		key, err := keyFor(move.ID, move.Key)
		if err != nil {
			return counts, 0, err
		}
		builder := client.CatalogFile.Update().Where(catalogfile.IDEQ(int64(move.ID)), catalogfile.PathEQ(move.From)).
			SetPath(move.To).SetSizeBytes(move.Size).SetMtimeNs(move.MtimeNs).SetState(catalogfile.StatePresent).ClearMissingSince()
		if key != "" {
			builder.SetFileKey(key)
		}
		n, err := builder.Save(ctx)
		if err != nil {
			return counts, 0, err
		}
		if n == 0 {
			continue
		}
		counts.Moved++
		affected[move.ItemID] = true
		id := strconv.Itoa(move.ID)
		event := gen.LibraryEvent{Type: gen.FileMovedEvent, RootId: rootID, MediaFileId: &id, From: &move.From, To: &move.To}
		if !tv {
			item := strconv.FormatInt(move.ItemID, 10)
			event.ItemId = &item
		}
		if err := tx.Publish(ctx, "library", string(gen.FileMovedEvent), event); err != nil {
			return counts, 0, err
		}
		if err := touchSlots(int64(move.ID)); err != nil {
			return counts, 0, err
		}
		// A TV file moving within the root keeps its series folder.
		if !tv {
			if err := followSlotPath(ctx, tx, audit, root, move); err != nil {
				return counts, 0, err
			}
		}
	}
	for _, missing := range result.Missing {
		// A file re-created since the walk is not missing.
		if _, present, err := libraryscan.Stat(dir, missing.Path); err != nil || present {
			continue
		}
		n, err := client.CatalogFile.Update().Where(catalogfile.IDEQ(int64(missing.ID)), catalogfile.PathEQ(missing.Path), catalogfile.StateEQ(catalogfile.StatePresent)).
			SetState(catalogfile.StateMissing).SetMissingSince(time.UnixMilli(now).UTC()).Save(ctx)
		if err != nil {
			return counts, 0, err
		}
		if n == 1 {
			counts.Missing++
			affected[missing.ItemID] = true
			if err := touchSlots(int64(missing.ID)); err != nil {
				return counts, 0, err
			}
		}
	}
	for _, expired := range result.Expired {
		cutoff := now - scanGrace.Milliseconds()
		row, err := client.CatalogFile.Query().Where(catalogfile.IDEQ(int64(expired.ID)), catalogfile.StateEQ(catalogfile.StateMissing),
			catalogfile.MissingSinceLTE(time.UnixMilli(cutoff).UTC())).Only(ctx)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return counts, 0, err
		}
		// The links cascade with the file: read the TV slots first.
		if err := touchSlots(row.ID); err != nil {
			return counts, 0, err
		}
		owner := byID[expired.ID].ItemID
		// The notice reads the file's slots, so build it before the cascade.
		notice, err := fileDeletedNotice(ctx, tx, row, tv, owner, contract.FileDeletedMissing)
		if err != nil {
			return counts, 0, err
		}
		// Extras, links and subtitles cascade with the file.
		if err := client.CatalogFile.DeleteOne(row).Exec(ctx); err != nil {
			return counts, 0, err
		}
		counts.Deleted++
		if err := notice(); err != nil {
			return counts, 0, err
		}
		affected[owner] = true
		id, reason := strconv.FormatInt(row.ID, 10), gen.LibraryFileDeletedMissing
		event := gen.LibraryEvent{Type: gen.FileDeletedEvent, RootId: rootID, MediaFileId: &id, Path: &row.Path, Reason: &reason}
		if !tv {
			item := strconv.FormatInt(owner, 10)
			event.ItemId = &item
		}
		if err := tx.Publish(ctx, "library", string(gen.FileDeletedEvent), event); err != nil {
			return counts, 0, err
		}
	}
	for _, link := range result.Links {
		taken, err := client.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID), catalogfile.PathEQ(link.Path)).Exist(ctx)
		if err != nil {
			return counts, 0, err
		}
		if taken {
			continue
		}
		key, err := keyFor(0, link.Key)
		if err != nil {
			return counts, 0, err
		}
		if tv {
			linked, err := app.linkTVFile(ctx, tx, rootID, link, key)
			if err != nil {
				return counts, 0, err
			}
			if linked {
				counts.New++
				affected[link.ItemID] = true
			}
			continue
		}
		file, err := store.AddMovieFile(ctx, tx, link.ItemID, store.MovieFileInput{RootID: rootID, Path: link.Path,
			SizeBytes: link.Size, MtimeNs: link.MtimeNs, FileKey: key, Source: catalogfile.SourceRescan, Transfer: catalogfile.TransferInPlace})
		if errors.Is(err, store.ErrMovieHasNoSlot) {
			continue
		}
		if err != nil {
			return counts, 0, err
		}
		if err := notifyScanImport(ctx, tx, link.ItemID, file); err != nil {
			return counts, 0, err
		}
		counts.New++
		affected[link.ItemID] = true
	}
	if result.ReplaceUnmapped {
		counts.Unmapped, newUnmapped, err = app.replaceUnmapped(ctx, tx, rootID, args, result.Unmapped, now)
		if err != nil {
			return counts, 0, err
		}
	}
	if err := applyExtras(ctx, tx, rootID, tv, result, &counts, affected, byID); err != nil {
		return counts, 0, err
	}
	if tv {
		return counts, newUnmapped, publishTVCoverage(ctx, tx, affectedSlots)
	}
	movies := make([]int64, 0, len(affected))
	for id := range affected {
		movies = append(movies, id)
	}
	slices.Sort(movies)
	for _, id := range movies {
		if err := publishFiles(ctx, tx, id); err != nil {
			return counts, 0, err
		}
	}
	return counts, newUnmapped, nil
}

func applyExtras(ctx context.Context, tx *store.Tx, rootID string, tv bool, result libraryscan.Result, counts *libraryscan.Counts,
	affected map[int64]bool, byID map[int]libraryscan.Known) error {
	client := tx.Catalog
	for _, extra := range result.ExtrasRemove {
		row, err := client.CatalogFileExtra.Get(ctx, int64(extra.ID))
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		// The notice reads the owner's links, so it comes before the delete
		// (IMP-095 extra.deleted).
		if err := notifyExtra(ctx, tx, contract.ExtraDeleted, "library_scan", row, rootID); err != nil {
			return err
		}
		n, err := client.CatalogFileExtra.Delete().Where(catalogfileextra.IDEQ(int64(extra.ID))).Exec(ctx)
		if err != nil {
			return err
		}
		if n == 1 {
			counts.ExtrasRemoved++
			affected[byID[extra.MediaFileID].ItemID] = true
		}
	}
	// extraOwner is a present catalog file and the item (movie) or
	// TitleSlot (TV) that the counts attribute it to.
	type extraOwner struct {
		ID     int64
		ItemID int64
	}
	owners := map[string]*extraOwner{}
	for _, extra := range result.ExtrasAdd {
		owner, ok := owners[extra.OwnerPath]
		if !ok {
			found, err := client.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID), catalogfile.PathEQ(extra.OwnerPath),
				catalogfile.StateEQ(catalogfile.StatePresent)).WithLinks(func(q *ent.CatalogFileLinkQuery) { q.WithItemSlot() }).Only(ctx)
			if err != nil && !ent.IsNotFound(err) {
				return err
			}
			switch {
			case found == nil || len(found.Edges.Links) == 0 || found.Edges.Links[0].Edges.ItemSlot == nil:
			case tv && found.TitleSlotID != nil:
				owner = &extraOwner{ID: found.ID, ItemID: *found.TitleSlotID}
			case !tv:
				owner = &extraOwner{ID: found.ID, ItemID: found.Edges.Links[0].Edges.ItemSlot.ItemID}
			}
			owners[extra.OwnerPath] = owner
		}
		if owner == nil {
			continue
		}
		exists, err := client.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(owner.ID), catalogfileextra.PathEQ(extra.Path)).Exist(ctx)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		create := client.CatalogFileExtra.Create().SetFileID(owner.ID).SetPath(extra.Path).SetKind(catalogfileextra.Kind(extra.Kind)).
			SetManaged(extra.Managed)
		if extra.Kind == libraryscan.ExtraSubtitle {
			create.SetLanguage(extra.Language).SetForced(extra.Forced).SetHearingImpaired(extra.HearingImpaired)
		}
		if err := create.Exec(ctx); err != nil {
			return err
		}
		counts.ExtrasAdded++
		affected[owner.ItemID] = true
	}
	return nil
}

// replaceUnmapped replaces the unmapped rows in the scanned scope, keeping
// first-seen times, and publishes library.unmapped_found for new paths.
func (app *App) replaceUnmapped(ctx context.Context, tx *store.Tx, rootID string, args scanArgs, found []libraryscan.Unmapped, now int64) (total, added int, err error) {
	client := tx.Catalog
	query := client.UnmappedFile.Query().Where(unmappedfile.RootIDEQ(rootID))
	if args.Mode == string(libraryscan.ModeTargeted) && args.Scope != "" && args.Scope != "." {
		query = query.Where(unmappedfile.Or(unmappedfile.PathEQ(args.Scope), unmappedfile.PathHasPrefix(args.Scope+"/")))
	}
	previous, err := query.All(ctx)
	if err != nil {
		return 0, 0, err
	}
	firstSeen := make(map[string]int64, len(previous))
	ids := make([]int, 0, len(previous))
	for _, row := range previous {
		firstSeen[row.Path] = row.FirstSeenMs
		ids = append(ids, row.ID)
	}
	if _, err := client.UnmappedFile.Delete().Where(unmappedfile.IDIn(ids...)).Exec(ctx); err != nil {
		return 0, 0, err
	}
	var folders []string
	for _, file := range found {
		seen, ok := firstSeen[file.Path]
		if !ok {
			seen = now
			added++
			if !slices.Contains(folders, file.Folder) {
				folders = append(folders, file.Folder)
			}
		}
		create := client.UnmappedFile.Create().SetRootID(rootID).SetPath(file.Path).SetFolder(file.Folder).
			SetReason(unmappedfile.Reason(file.Reason)).SetSizeBytes(file.Size).SetMtimeNs(file.MtimeNs).
			SetFirstSeenMs(seen).SetLastSeenMs(now)
		if file.ItemID != 0 {
			create.SetItemID(file.ItemID)
		}
		if err := create.Exec(ctx); err != nil {
			return 0, 0, err
		}
	}
	if len(folders) != 0 {
		slices.Sort(folders)
		if err := tx.Publish(ctx, "library", string(gen.UnmappedFoundEvent), gen.LibraryEvent{
			Type: gen.UnmappedFoundEvent, RootId: rootID, Folders: &folders,
		}); err != nil {
			return 0, 0, err
		}
	}
	return len(found), added, nil
}

// scanEventTypes are the events filtered by root scope (EventVisible).
var scanEventTypes = []string{
	string(gen.ScanCompletedEvent), string(gen.UnmappedFoundEvent), string(gen.FileMovedEvent), string(gen.FileDeletedEvent),
	string(gen.SlotMovedEvent), string(gen.RecyclePurgedEvent),
}

func isScanEvent(kind string) bool { return slices.Contains(scanEventTypes, kind) }

// followSlotPath moves an adopted movie's slot path to the folder its file
// was moved to (IMP-079), so the item keeps pointing at its folder. The
// update is fenced on the slot path the scan saw: a concurrent change wins
// and this one is skipped. The change is audited and published as
// slot.moved. A slot whose old folder still holds another file of the
// movie, or whose new folder is another movie's slot, is left alone.
func followSlotPath(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, root *ent.RootFolder, move libraryscan.Move) error {
	fromFolder, toFolder := path.Dir(move.From), path.Dir(move.To)
	if fromFolder == toFolder {
		return nil
	}
	from := filepath.Join(root.Path, filepath.FromSlash(fromFolder))
	to := filepath.Join(root.Path, filepath.FromSlash(toFolder))
	item, err := store.MovieByID(ctx, tx.Catalog, move.ItemID)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil || item.SlotPath != from {
		return err // first-live movies have no slot path; others moved already
	}
	others, err := store.MovieFilesOf(ctx, tx.Catalog, item.ID, catalogfile.RootFolderIDEQ(root.ID), catalogfile.IDNEQ(int64(move.ID)))
	if err != nil {
		return err
	}
	if slices.ContainsFunc(others, func(f store.MovieFile) bool { return path.Dir(f.Path) == fromFolder }) {
		return nil
	}
	// The TitleSlot is the placement of record (DOM-043).
	taken, err := tx.Catalog.TitleSlot.Query().Where(titleslot.RootFolderIDEQ(root.ID), titleslot.PathEQ(toFolder),
		titleslot.IDNEQ(item.TitleSlotID)).Exist(ctx)
	if err != nil || taken {
		return err
	}
	n, err := tx.Catalog.TitleSlot.Update().Where(titleslot.IDEQ(item.TitleSlotID), titleslot.RootFolderIDEQ(root.ID),
		titleslot.PathEQ(fromFolder)).SetPath(toFolder).Save(ctx)
	if err != nil || n == 0 {
		return err
	}
	id, fileID := item.APIID(), strconv.Itoa(move.ID)
	if err := audit.Record(identity.AuditRecord{
		Action: "movie.slot_path_moved", System: "job:library_scan", Outcome: auditevent.OutcomeOk,
		TargetType: "movie", TargetID: id, TargetName: item.Title,
		Diff: map[string]any{"slotPath": map[string]any{"from": from, "to": to}, "rootId": root.ID, "mediaFileId": fileID},
	}); err != nil {
		return err
	}
	return tx.Publish(ctx, "library", string(gen.SlotMovedEvent), gen.LibraryEvent{
		Type: gen.SlotMovedEvent, RootId: root.ID, ItemId: &id, MediaFileId: &fileID, From: &from, To: &to,
	})
}

// fileDeletedNotice returns a function that sends file.deleted (IMP-095)
// for a file about to be removed from the library. Call it after the delete,
// in the same transaction.
func fileDeletedNotice(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, tv bool, owner int64, reason string) (func() error, error) {
	data := map[string]any{
		"file":   map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": filepath.ToSlash(file.Path), "sizeBytes": file.SizeBytes},
		"reason": reason,
	}
	subject := contract.Subject{Kind: "media_file", ID: strconv.FormatInt(file.ID, 10)}
	if tv {
		links, err := tx.Catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(file.ID)).All(ctx)
		if err != nil {
			return nil, err
		}
		ids := make([]int64, 0, len(links))
		for _, link := range links {
			ids = append(ids, link.ItemSlotID)
		}
		slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDIn(ids...)).Order(ent.Asc(itemslot.FieldItemID)).First(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return nil, err
		}
		if slot != nil {
			item := strconv.FormatInt(slot.ItemID, 10)
			data["itemId"], data["slot"] = item, slot.SlotDefinitionID
			subject = contract.Subject{Kind: access.KindTV, ID: item, Slot: slot.SlotDefinitionID}
		}
	} else if owner != 0 {
		item, err := store.MovieByID(ctx, tx.Catalog, owner)
		if err != nil && !ent.IsNotFound(err) {
			return nil, err
		}
		if item != nil {
			data["itemId"], data["slot"] = item.APIID(), item.Slot
			subject = contract.Subject{Kind: "movie", ID: item.APIID(), Slot: item.Slot}
		}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return func() error {
		return tx.Publish(ctx, "notifications", contract.FileDeleted, contract.Source{
			Actor: contract.Actor{Type: "system", ID: "library_scan"}, Subject: subject, Data: payload,
		})
	}, nil
}

// notifyScanImport sends file.imported for a file a scan linked in place
// (IMP-079 item 3, IMP-095). It carries no download; fromScan marks it.
func notifyScanImport(ctx context.Context, tx *store.Tx, movieID int64, file *ent.CatalogFile) error {
	item, err := store.MovieByID(ctx, tx.Catalog, movieID)
	if err != nil {
		return err
	}
	id := item.APIID()
	rel := filepath.ToSlash(file.Path)
	data := map[string]any{
		"targets": []map[string]string{{"itemId": id, "slot": item.Slot}},
		"file":    map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": rel, "sizeBytes": file.SizeBytes},
		"source":  string(catalogfile.SourceRescan), "sourcePath": rel, "transferMethod": string(catalogfile.TransferInPlace),
		"fromScan": true,
	}
	if file.FileKey != nil {
		data["inode"] = *file.FileKey
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return tx.Publish(ctx, "notifications", contract.FileImported, contract.Source{
		Actor: contract.Actor{Type: "system", ID: "library_scan"}, Subject: contract.Subject{Kind: "movie", ID: id, Slot: item.Slot},
		Data: payload,
	})
}

// examineChanged re-derives the quality of each file whose size, mtime or
// inode changed (IMP-079 item 2): the imported release title (or the file
// name) is parsed again and, when a prober is available, the probe decides
// the resolution (IMP-028). The stored quality then replaces the name-only
// parse in evaluation, so a file that got worse can become an upgrade
// candidate. It runs before the apply transaction and only reads the root.
func (app *App) examineChanged(ctx context.Context, root *ent.RootFolder, result libraryscan.Result) map[int]string {
	probing := app.scans != nil && app.scans.prober != nil
	qualities := map[int]string{}
	for _, update := range result.Updates {
		if update.Quiet || ctx.Err() != nil {
			continue
		}
		file, err := app.store.Catalog.CatalogFile.Get(ctx, int64(update.ID))
		if err != nil {
			continue
		}
		name := strings.TrimSuffix(path.Base(update.Path), path.Ext(update.Path))
		if root.MediaKind == rootfolder.MediaKindTv {
			name, err = tvFileEvidenceName(ctx, app.store.Catalog, file.ID, update.Path)
			if err != nil {
				slog.Warn("Could not load a TV file's release name", "root", root.ID, "path", update.Path, "error", err)
				continue
			}
		} else {
			// The release a download imported into this file names it.
			imported, err := app.store.Catalog.Download.Query().Where(download.PhaseEQ(download.PhaseImported),
				download.HasTargetsWith(downloadtarget.MediaFileIDEQ(file.ID))).Order(ent.Desc(download.FieldID)).First(ctx)
			if err == nil {
				name = imported.ReleaseTitle
			}
		}
		var info *libraryscan.MediaInfo
		if probing {
			probed, err := app.probeFile(ctx, root, libraryscan.Entry{Path: update.Path, Size: update.Size, MtimeNs: update.MtimeNs, Key: update.Key})
			if err != nil {
				slog.Warn("Could not probe a changed library file; using its name", "root", root.ID, "path", update.Path, "error", err)
			} else {
				info = &probed
			}
		}
		qualities[update.ID] = fileQuality(app.releaseParser, root.MediaKind, name, file.Quality, info)
	}
	return qualities
}

// fileQuality derives a quality id from a release or file name and an
// optional probe: names decide the source and modifier, the probe the
// resolution (IMP-028). It returns "" when neither tells anything.
func fileQuality(engine releaseparser.Engine, kind rootfolder.MediaKind, name, stored string, info *libraryscan.MediaInfo) string {
	if kind == rootfolder.MediaKindTv {
		holder := evaluate.NewIncumbent(engine, "tv", evaluate.File, "", name, time.Time{}, facts.Item{})
		applyTVFileQuality(&holder, stored, info)
		if holder.Quality.Quality == quality.Unknown {
			return ""
		}
		return holder.Quality.Quality
	}
	parsed, err := engine.ParseMovie(name)
	attrs := parsed.Attributes
	resolution := attrs.Resolution
	if info != nil {
		if probed := info.Resolution(); probed > 0 {
			resolution = probed
		}
	}
	if err != nil && resolution == 0 {
		return ""
	}
	derived := quality.Derive(attrs.Source, resolution, attrs.Modifier)
	if derived == quality.Unknown {
		return ""
	}
	return derived
}
