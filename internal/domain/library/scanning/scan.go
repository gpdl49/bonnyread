package scanning

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	scanrow "github.com/gpdl49/bonnyread/internal/platform/store/ent/libraryscan"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/unmappedfile"
)

// Queue runs library scans beside the workflow queue so a long walk
// never delays an import (IMP-093 places scans on the io queue).
const Queue = "library_scan"

// ScheduleInterval is how often due scans are queued (IMP-081).
const ScheduleInterval = 5 * time.Minute

// Scan triggers recorded on the LibraryScan row.
const (
	TriggerManual   = "manual"
	TriggerSchedule = "schedule"
	TriggerWatcher  = "watcher"
	TriggerTakeover = "watcher_takeover"
	// TriggerLibraryImport rescans a folder a library import adopted.
	TriggerLibraryImport = "library_import"
	ModeSchedule         = "schedule"
)

type Args struct {
	RootID  string `json:"rootId,omitempty"`
	Mode    string `json:"mode"`
	Scope   string `json:"scope,omitempty"`
	Trigger string `json:"trigger"`
}

func (Args) Kind() string { return "library_scan" }

func (Args) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: Queue, MaxAttempts: 3}
}

type worker struct {
	river.WorkerDefaults[Args]
	service func() *Service
}

func (worker) Timeout(*river.Job[Args]) time.Duration { return 30 * time.Minute }

func (worker *worker) Work(ctx context.Context, job *river.Job[Args]) error {
	if job.Args.Mode == ModeSchedule {
		return worker.service().QueueDueScans(ctx)
	}
	return worker.service().Run(ctx, job.Args)
}

// Start starts the watcher followers for video roots.
func (service *Service) Start(ctx context.Context) {
	if service.supervisor == nil {
		return
	}
	service.mu.Lock()
	if service.cancel != nil {
		service.mu.Unlock()
		return
	}
	service.ctx, service.cancel = context.WithCancel(context.WithoutCancel(ctx))
	if service.store.IsPostgres() {
		service.done = make(chan struct{})
		go service.runPostgresWatchers(service.ctx, service.done)
		service.mu.Unlock()
		return
	}
	service.mu.Unlock()
	if err := service.SyncWatchers(ctx); err != nil {
		slog.Warn("Library watchers did not start; periodic scans continue", "error", err)
	}
}

func (service *Service) Stop() {
	if service.supervisor == nil {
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

// SyncWatchers follows the watcher lease of every video root that allows
// watching. Each PostgreSQL watcher refreshes independently.
func (service *Service) SyncWatchers(ctx context.Context) error {
	if service.supervisor == nil {
		return nil
	}
	service.mu.Lock()
	running := service.ctx
	service.mu.Unlock()
	if running == nil || running.Err() != nil {
		return nil
	}
	service.rootLock.Lock()
	roots, err := ScanRoots(service.store.Catalog).All(ctx)
	service.rootLock.Unlock()
	if err != nil {
		return err
	}
	disabled, err := service.store.Catalog.LibraryScan.Query().Where(scanrow.WatchEQ(false)).IDs(ctx)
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

// WatcherAcquired schedules a light scan of a root whose watcher lease this
// node just took (IMP-082), fenced by the lease (PLT-058).
func (service *Service) WatcherAcquired(ctx context.Context, root libraryscan.WatchRoot, lease libraryscan.Lease) {
	err := service.store.Transact(ctx, func(tx *store.Tx) error {
		if err := libraryscan.Fence(ctx, tx.SQL, lease, tx.IsPostgres()); err != nil {
			return err
		}
		_, err := service.Enqueue(ctx, tx, Args{RootID: root.ID, Mode: string(libraryscan.ModeLight), Trigger: TriggerTakeover})
		return err
	})
	if err != nil && ctx.Err() == nil {
		slog.Warn("Could not queue the watcher takeover scan", "root", root.ID, "error", err)
	}
}

// WatcherSchedule queues targeted scans of the folders the watcher saw
// change. A change directly in the root queues a full scan.
func (service *Service) WatcherSchedule(ctx context.Context, root libraryscan.WatchRoot, lease libraryscan.Lease, folders []string) {
	err := service.store.Transact(ctx, func(tx *store.Tx) error {
		if err := libraryscan.Fence(ctx, tx.SQL, lease, tx.IsPostgres()); err != nil {
			return err
		}
		for _, folder := range folders {
			folder = libraryscan.SidecarScanScope(folder)
			args := Args{RootID: root.ID, Mode: string(libraryscan.ModeTargeted), Scope: folder, Trigger: TriggerWatcher}
			if folder == "." {
				args.Mode, args.Scope = string(libraryscan.ModeFull), ""
			}
			if _, err := service.Enqueue(ctx, tx, args); err != nil {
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
func (service *Service) SuppressWatch(rootID, rel string) {
	if service.suppressor != nil {
		service.suppressor.TouchWrite(rootID, filepath.ToSlash(rel))
	}
}

// QueueDueScans queues a full scan of each root whose interval elapsed, or
// else a light pass when the last scan is older than the root's light
// interval (IMP-081; both intervals are per-root settings).
func (service *Service) QueueDueScans(ctx context.Context) error {
	if !service.store.IsPostgres() {
		if err := service.SyncWatchers(ctx); err != nil {
			slog.Warn("Could not refresh library watchers", "error", err)
		}
	}
	service.rootLock.Lock()
	roots, err := ScanRoots(service.store.Catalog).IDs(ctx)
	service.rootLock.Unlock()
	if err != nil {
		return err
	}
	now := time.Now()
	for _, id := range roots {
		err := service.store.Transact(ctx, func(tx *store.Tx) error {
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
			_, err = service.Enqueue(ctx, tx, Args{RootID: id, Mode: mode, Trigger: TriggerSchedule})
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

// Enqueue queues a scan unless the same scan, or a full scan of the
// root, is already waiting. A running scan does not absorb a request: the
// disk may have changed after its walk.
func (service *Service) Enqueue(ctx context.Context, tx *store.Tx, args Args) (*rivertype.JobRow, error) {
	match := river.NewJobListParams().Kinds(args.Kind()).First(1).States(pendingJobStates...).Where(
		`args ->> 'rootId' = @root AND (args ->> 'mode' = 'full' OR (args ->> 'mode' = @mode AND coalesce(args ->> 'scope', '') = @scope))`,
		river.NamedArgs{"root": args.RootID, "mode": args.Mode, "scope": args.Scope},
	)
	existing, err := service.store.Queue.JobListTx(ctx, tx.SQL, match)
	if err != nil {
		return nil, err
	}
	if len(existing.Jobs) != 0 {
		return existing.Jobs[0], nil
	}
	result, err := service.store.Queue.InsertTx(ctx, tx.SQL, args, nil)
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

func ScanRoots(catalog *ent.Client) *ent.RootFolderQuery {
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
	subtitles map[int64]libraryscan.SubtitleObservation
}

// Run scans one root and applies the result to the catalog in one
// transaction. It only reads the root.
func (service *Service) Run(ctx context.Context, args Args) error {
	service.rootLock.Lock()
	root, err := ScanRoots(service.store.Catalog).Where(rootfolder.IDEQ(args.RootID)).Only(ctx)
	if err != nil {
		service.rootLock.Unlock()
		return river.JobCancel(err)
	}
	// The root folder API cannot edit or remove the reserved TV root.
	// Release the lock before walking the library or probing its files.
	if root.ID == libraryroots.TVMonitoringRootID && root.MediaKind == rootfolder.MediaKindTv {
		service.rootLock.Unlock()
	} else {
		defer service.rootLock.Unlock()
	}
	started := time.Now().UnixMilli()
	if err := service.store.Transact(ctx, func(tx *store.Tx) error {
		row, err := libraryroots.ScanRow(ctx, tx, root.ID)
		if err != nil {
			return err
		}
		return row.Update().SetStatus(scanrow.StatusRunning).SetMode(scanrow.Mode(args.Mode)).
			SetTrigger(args.Trigger).SetStartedAtMs(started).AddVersion(1).Exec(ctx)
	}); err != nil {
		return err
	}
	outcome := scanOutcome{status: scanrow.StatusCompleted}
	dir, openErr := OpenScanRoot(root)
	if openErr != "" {
		outcome = scanOutcome{status: scanrow.StatusRootUnavailable, err: openErr}
		return service.finishScan(ctx, root, args, outcome, nil, nil)
	}
	defer dir.Close()
	input, err := service.scanInput(ctx, root, dir, args)
	var files []*ent.CatalogFile
	if err == nil {
		files, err = libraryscan.CatalogScanFiles(ctx, service.store.Catalog, root, dir, &input)
	}
	if err != nil {
		if ctx.Err() != nil {
			return err
		}
		outcome = scanOutcome{status: scanrow.StatusFailed, err: "unreadable_root"}
		_ = service.finishScan(ctx, root, args, outcome, nil, nil)
		return err
	}
	outcome.subtitles = service.hooks.Subtitles().ObserveScannedSubtitles(ctx, root, input.Listing, files)
	outcome.result = libraryscan.Reconcile(service.hooks.Parser(), input)
	outcome.qualities = service.ExamineChanged(ctx, root, outcome.result)
	if outcome.result.RootEmpty {
		outcome.status = scanrow.StatusRootEmpty
	}
	return service.finishScan(ctx, root, args, outcome, dir, input.Known)
}

// OpenScanRoot opens a root for reading and checks its marker, so an
// unmounted root is never mistaken for an empty one. Legacy adoption roots
// may lack the marker.
func OpenScanRoot(root *ent.RootFolder) (*os.Root, string) {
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

func (service *Service) scanInput(ctx context.Context, root *ent.RootFolder, dir *os.Root, args Args) (libraryscan.Input, error) {
	input := libraryscan.Input{Mode: libraryscan.Mode(args.Mode), Scope: args.Scope, Grace: service.grace}
	if err := service.kind(root.MediaKind).ScanCatalog(ctx, service.store.Catalog, root, &input); err != nil {
		return input, err
	}
	ids := make([]int64, 0, len(input.Known))
	for _, known := range input.Known {
		ids = append(ids, int64(known.ID))
	}
	extras, err := service.store.Catalog.CatalogFileExtra.Query().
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

// finishScan applies a scan result and records the scan in one
// transaction. Every change is re-checked against the current catalog (an
// import may have committed during the walk) and, for missing files,
// against the disk.
func (service *Service) finishScan(ctx context.Context, root *ent.RootFolder, args Args, outcome scanOutcome, dir *os.Root, known []libraryscan.Known) error {
	now := time.Now().UnixMilli()
	return service.transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, err := libraryroots.ScanRow(ctx, tx, root.ID)
		if err != nil {
			return err
		}
		previous := row.Status
		counts := outcome.result.Counts
		changed := false
		if dir != nil {
			if err := libraryscan.ApplyScannedSubtitles(ctx, tx, root.ID, dir, outcome.subtitles, args.Mode != string(libraryscan.ModeLight)); err != nil {
				return err
			}
		}
		if dir != nil {
			applied, newUnmapped, err := service.applyScan(ctx, tx, audit, root, args, outcome, dir, known, now)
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
		if args.Trigger != TriggerManual && !changed && previous == outcome.status {
			return nil
		}
		mode := args.Mode
		status := string(outcome.status)
		event := scanEvent{Type: ScanCompletedEvent, RootId: root.ID, Mode: &mode, Status: &status, Counts: genCounts(counts)}
		if args.Scope != "" {
			event.Scope = &args.Scope
		}
		return tx.Publish(ctx, "library", string(event.Type), event)
	})
}

func genCounts(counts libraryscan.Counts) *eventCounts {
	return &eventCounts{
		Scanned: counts.Scanned, New: counts.New, Changed: counts.Changed, Moved: counts.Moved, Missing: counts.Missing,
		Reappeared: counts.Reappeared, Deleted: counts.Deleted, Unmapped: counts.Unmapped,
		ExtrasAdded: counts.ExtrasAdded, ExtrasRemoved: counts.ExtrasRemoved,
	}
}

// applyScan writes a reconciliation. It never touches the disk except to
// re-check that a file it is about to mark missing is still absent. The
// returned counts describe what was applied.
func (service *Service) applyScan(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, root *ent.RootFolder, args Args, outcome scanOutcome,
	dir *os.Root, known []libraryscan.Known, now int64) (counts libraryscan.Counts, newUnmapped int, err error) {
	rootID, result := root.ID, outcome.result
	protected, err := importing.PendingRenamePaths(ctx, tx.Catalog, rootID)
	if err != nil {
		return counts, 0, err
	}
	reserved := func(path string) bool { return protected[placement.LibraryPathKey(path)] }
	result.ExtrasAdd = slices.DeleteFunc(result.ExtrasAdd, func(extra libraryscan.ExtraAdd) bool {
		return reserved(extra.Path) || reserved(extra.OwnerPath)
	})
	result.ExtrasRemove = slices.DeleteFunc(result.ExtrasRemove, func(extra libraryscan.KnownExtra) bool {
		return reserved(extra.Path)
	})
	result.Unmapped = slices.DeleteFunc(result.Unmapped, func(file libraryscan.Unmapped) bool { return reserved(file.Path) })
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
		if reserved(move.From) || reserved(move.To) {
			continue
		}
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
		event := scanEvent{Type: FileMovedEvent, RootId: rootID, MediaFileId: &id, From: &move.From, To: &move.To}
		if !tv {
			item := strconv.FormatInt(move.ItemID, 10)
			event.ItemId = &item
		}
		if err := tx.Publish(ctx, "library", string(FileMovedEvent), event); err != nil {
			return counts, 0, err
		}
		if err := touchSlots(int64(move.ID)); err != nil {
			return counts, 0, err
		}
		// A TV file moving within the root keeps its series folder.
		if !tv {
			if err := service.movie.FollowSlotPath(ctx, tx, audit, root, move); err != nil {
				return counts, 0, err
			}
		}
	}
	for _, missing := range result.Missing {
		if reserved(missing.Path) {
			continue
		}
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
		if reserved(expired.Path) {
			continue
		}
		cutoff := now - service.grace.Milliseconds()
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
		notice, err := service.kind(root.MediaKind).DeletedNotice(ctx, tx, row, owner, contract.FileDeletedMissing)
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
		id, reason := strconv.FormatInt(row.ID, 10), LibraryFileDeletedMissing
		event := scanEvent{Type: FileDeletedEvent, RootId: rootID, MediaFileId: &id, Path: &row.Path, Reason: &reason}
		if !tv {
			item := strconv.FormatInt(owner, 10)
			event.ItemId = &item
		}
		if err := tx.Publish(ctx, "library", string(FileDeletedEvent), event); err != nil {
			return counts, 0, err
		}
	}
	for _, link := range result.Links {
		if reserved(link.Path) {
			continue
		}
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
		linked, err := service.kind(root.MediaKind).LinkScannedFile(ctx, tx, rootID, link, key)
		if err != nil {
			return counts, 0, err
		}
		if linked {
			counts.New++
			affected[link.ItemID] = true
		}
	}
	if result.ReplaceUnmapped {
		counts.Unmapped, newUnmapped, err = service.replaceUnmapped(ctx, tx, rootID, args, result.Unmapped, now)
		if err != nil {
			return counts, 0, err
		}
	}
	if err := service.applyExtras(ctx, tx, rootID, tv, result, &counts, affected, byID); err != nil {
		return counts, 0, err
	}
	if tv {
		return counts, newUnmapped, service.tv.PublishCoverage(ctx, tx, affectedSlots)
	}
	movies := make([]int64, 0, len(affected))
	for id := range affected {
		movies = append(movies, id)
	}
	slices.Sort(movies)
	for _, id := range movies {
		if err := service.movie.PublishFiles(ctx, tx, id); err != nil {
			return counts, 0, err
		}
	}
	return counts, newUnmapped, nil
}

func (service *Service) applyExtras(ctx context.Context, tx *store.Tx, rootID string, tv bool, result libraryscan.Result, counts *libraryscan.Counts,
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
		if err := service.hooks.ExtraDeleted(ctx, tx, row, rootID); err != nil {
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
func (service *Service) replaceUnmapped(ctx context.Context, tx *store.Tx, rootID string, args Args, found []libraryscan.Unmapped, now int64) (total, added int, err error) {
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
		if err := tx.Publish(ctx, "library", string(UnmappedFoundEvent), scanEvent{
			Type: UnmappedFoundEvent, RootId: rootID, Folders: &folders,
		}); err != nil {
			return 0, 0, err
		}
	}
	return len(found), added, nil
}

func KnownFile(file *ent.CatalogFile, owner int64) libraryscan.Known {
	known := libraryscan.Known{ID: int(file.ID), ItemID: owner, Path: file.Path, Size: file.SizeBytes,
		MtimeNs: file.MtimeNs, Missing: file.State == catalogfile.StateMissing}
	if file.FileKey != nil {
		known.Key = *file.FileKey
	}
	if file.MissingSince != nil {
		known.MissingSinceMs = file.MissingSince.UnixMilli()
	}
	return known
}

// ExamineChanged re-derives the quality of each file whose size, mtime or
// inode changed (IMP-079 item 2): the imported release title (or the file
// name) is parsed again and, when a prober is available, the probe decides
// the resolution (IMP-028). The stored quality then replaces the name-only
// parse in evaluation, so a file that got worse can become an upgrade
// candidate. It runs before the apply transaction and only reads the root.
func (service *Service) ExamineChanged(ctx context.Context, root *ent.RootFolder, result libraryscan.Result) map[int]string {
	probing := service.prober != nil
	qualities := map[int]string{}
	for _, update := range result.Updates {
		if update.Quiet || ctx.Err() != nil {
			continue
		}
		file, err := service.store.Catalog.CatalogFile.Get(ctx, int64(update.ID))
		if err != nil {
			continue
		}
		name, err := service.kind(root.MediaKind).ScanEvidenceName(ctx, service.store.Catalog, file, update.Path)
		if err != nil {
			slog.Warn("Could not load a TV file's release name", "root", root.ID, "path", update.Path, "error", err)
			continue
		}
		var info *libraryscan.MediaInfo
		if probing {
			probed, err := service.hooks.ProbeFile(ctx, root, libraryscan.Entry{Path: update.Path, Size: update.Size, MtimeNs: update.MtimeNs, Key: update.Key})
			if err != nil {
				slog.Warn("Could not probe a changed library file; using its name", "root", root.ID, "path", update.Path, "error", err)
			} else {
				info = &probed
			}
		}
		qualities[update.ID] = service.kind(root.MediaKind).FileQuality(service.hooks.Parser(), name, file.Quality, info)
	}
	return qualities
}
