package app

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	scanrow "github.com/gpdl49/bonnyread/internal/platform/store/ent/libraryscan"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/unmappedfile"
)

var (
	_ httpapi.ScanBackend = (*App)(nil)
	_ health.Check        = libraryScanCheck{}
)

// ScanRootFolder queues a rescan of a movie or TV root (06-import.md §18).
// The caller needs library:execute:import on the root's library groups.
func (app *App) ScanRootFolder(ctx context.Context, rootID string, mode gen.LibraryScanRequestMode) (gen.LibraryScanAccepted, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	root, err := scanRoots(app.store.Catalog).Where(rootfolder.IDEQ(rootID)).Only(ctx)
	if ent.IsNotFound(err) {
		return gen.LibraryScanAccepted{}, problem(404, "not_found", "Movie or TV root folder not found.")
	}
	if err != nil {
		return gen.LibraryScanAccepted{}, err
	}
	target, err := scanRootTarget(ctx, app.store.Catalog, root)
	if err != nil {
		return gen.LibraryScanAccepted{}, err
	}
	if err := authorizeTarget(ctx, "library:execute:import", target); err != nil {
		return gen.LibraryScanAccepted{}, app.recordScopeDenied(ctx, err)
	}
	if mode != gen.LibraryScanRequestLight {
		mode = gen.LibraryScanRequestFull
	}
	var job *rivertype.JobRow
	err = app.store.Transact(ctx, func(tx *store.Tx) error {
		job, err = app.enqueueScan(ctx, tx, scanArgs{RootID: root.ID, Mode: string(mode), Trigger: scanTriggerManual})
		return err
	})
	if err != nil {
		return gen.LibraryScanAccepted{}, err
	}
	accepted := gen.LibraryScanAccepted{JobId: strconv.FormatInt(job.ID, 10), RootId: root.ID,
		Mode: gen.LibraryScanMode(mode), State: gen.LibraryScanAcceptedQueued}
	if job.State == rivertype.JobStateRunning {
		accepted.State = gen.LibraryScanAcceptedRunning
	}
	return accepted, nil
}

// scanRootTarget is the scope target of a scanned root: the movie or TV
// kind and the root's library groups.
func scanRootTarget(ctx context.Context, client *ent.Client, root *ent.RootFolder) (access.Target, error) {
	target, err := rootTarget(ctx, client, root.ID)
	if root.MediaKind == rootfolder.MediaKindTv {
		target.Kind = access.KindTV
	}
	return target, err
}

// visibleRoots returns the movie and TV roots whose rows are in the
// caller's library:read scope for their kind (IAM-064), ordered by path.
func (app *App) visibleRoots(ctx context.Context) ([]*ent.RootFolder, error) {
	scope := access.ScopeFilter(requestPrincipal(ctx), "library:read")
	roots, err := scanRoots(app.store.Catalog).Order(ent.Asc(rootfolder.FieldPath), ent.Asc(rootfolder.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	visible := make([]*ent.RootFolder, 0, len(roots))
	for _, root := range roots {
		target, err := scanRootTarget(ctx, app.store.Catalog, root)
		if err != nil {
			return nil, err
		}
		if all, _ := scope.LibraryGroups(target.Kind); all || scope.Contains(target) {
			visible = append(visible, root)
		}
	}
	return visible, nil
}

func scanTime(ms *int64) *time.Time {
	if ms == nil {
		return nil
	}
	t := time.UnixMilli(*ms).UTC()
	return &t
}

// ListLibraryScans reports the scan status of each visible movie root.
func (app *App) ListLibraryScans(ctx context.Context) (gen.LibraryScanList, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	result := gen.LibraryScanList{Roots: []gen.LibraryScanResource{}}
	roots, err := app.visibleRoots(ctx)
	if err != nil {
		return result, err
	}
	for _, root := range roots {
		kind := gen.LibraryMediaKind(root.MediaKind)
		body := gen.LibraryScanResource{RootId: root.ID, Path: root.Path, MediaKind: &kind, ReadOnly: root.ReadOnly, Status: gen.ScanIdle,
			Watch: true, IntervalSeconds: 12 * 60 * 60}
		row, err := app.store.Catalog.LibraryScan.Get(ctx, root.ID)
		switch {
		case ent.IsNotFound(err):
		case err != nil:
			return result, err
		default:
			mode := gen.LibraryScanMode(row.Mode)
			body.Status, body.Mode, body.Watch, body.IntervalSeconds = gen.LibraryScanStatus(row.Status), &mode, row.Watch, int(row.IntervalS)
			body.QueuedAt, body.StartedAt = scanTime(row.QueuedAtMs), scanTime(row.StartedAtMs)
			body.FinishedAt, body.LastFullScanAt = scanTime(row.FinishedAtMs), scanTime(row.LastFullAtMs)
			if row.Trigger != "" {
				body.Trigger = &row.Trigger
			}
			if row.Error != "" {
				body.Error = &row.Error
			}
			if len(row.Counts) != 0 {
				var counts gen.LibraryScanCounts
				if err := json.Unmarshal(row.Counts, &counts); err == nil {
					body.Counts = &counts
				}
			}
		}
		if body.MissingFiles, err = app.store.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(root.ID),
			catalogfile.StateEQ(catalogfile.StateMissing), catalogfile.HasLinks()).Count(ctx); err != nil {
			return result, err
		}
		if body.UnmappedFiles, err = app.store.Catalog.UnmappedFile.Query().Where(unmappedfile.RootIDEQ(root.ID)).Count(ctx); err != nil {
			return result, err
		}
		if app.scans != nil {
			if node, live, err := app.scans.leases.Holder(ctx, libraryscan.LeaseName(root.ID)); err == nil && live {
				body.WatcherNode = &node
			}
		}
		result.Roots = append(result.Roots, body)
	}
	return result, nil
}

// rootFilter narrows the visible roots to one requested root. An unknown or
// invisible root yields no rows rather than an error.
func (app *App) rootFilter(ctx context.Context, rootID string) ([]string, error) {
	roots, err := app.visibleRoots(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(roots))
	for _, root := range roots {
		if rootID == "" || root.ID == rootID {
			ids = append(ids, root.ID)
		}
	}
	return ids, nil
}

// ListMissingFiles lists catalogued files a scan no longer finds (DOM-064).
func (app *App) ListMissingFiles(ctx context.Context, rootID string) (gen.MissingFileList, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	result := gen.MissingFileList{Files: []gen.MissingFile{}}
	roots, err := app.rootFilter(ctx, rootID)
	if err != nil || len(roots) == 0 {
		return result, err
	}
	files, err := store.MovieFiles(ctx, app.store.Catalog, catalogfile.RootFolderIDIn(roots...), catalogfile.StateEQ(catalogfile.StateMissing))
	if err != nil {
		return result, err
	}
	slices.SortFunc(files, func(a, b store.MovieFile) int {
		if c := a.MissingSince.Compare(*b.MissingSince); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	ids := make([]int64, 0, len(files))
	for _, file := range files {
		ids = append(ids, file.ItemID)
	}
	movies, err := store.Movies(ctx, app.store.Catalog, item.IDIn(ids...))
	if err != nil {
		return result, err
	}
	byID := make(map[int64]*store.Movie, len(movies))
	for _, m := range movies {
		byID[m.ID] = m
	}
	movie := gen.LibraryMediaKindMovie
	for _, file := range files {
		since := file.MissingSince.UTC()
		item := gen.MissingFile{Id: strconv.FormatInt(file.ID, 10), RootId: file.RootFolderID, Path: file.Path, ItemId: strconv.FormatInt(file.ItemID, 10),
			SizeBytes: file.SizeBytes, MissingSince: since, DeleteAfter: since.Add(scanGrace), MediaKind: &movie}
		if m := byID[file.ItemID]; m != nil {
			item.Title, item.Year = m.Title, m.Year
		}
		result.Files = append(result.Files, item)
	}
	tvFiles, err := app.missingTVFiles(ctx, roots)
	if err != nil {
		return result, err
	}
	result.Files = append(result.Files, tvFiles...)
	slices.SortStableFunc(result.Files, func(a, b gen.MissingFile) int { return a.MissingSince.Compare(b.MissingSince) })
	return result, nil
}

// ListUnmappedFiles lists video files no movie owns. Paths catalogued since
// the last scan are left out.
func (app *App) ListUnmappedFiles(ctx context.Context, rootID string) (gen.UnmappedFileList, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	result := gen.UnmappedFileList{Files: []gen.UnmappedFile{}}
	roots, err := app.rootFilter(ctx, rootID)
	if err != nil || len(roots) == 0 {
		return result, err
	}
	rows, err := app.store.Catalog.UnmappedFile.Query().Where(unmappedfile.RootIDIn(roots...)).
		Order(ent.Asc(unmappedfile.FieldRootID), ent.Asc(unmappedfile.FieldPath)).All(ctx)
	if err != nil {
		return result, err
	}
	for _, row := range rows {
		known, err := app.store.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(row.RootID), catalogfile.PathEQ(row.Path)).Exist(ctx)
		if err != nil {
			return result, err
		}
		if known {
			continue
		}
		item := gen.UnmappedFile{RootId: row.RootID, Path: row.Path, Folder: row.Folder, Reason: gen.UnmappedFileReason(row.Reason),
			SizeBytes: row.SizeBytes, FirstSeen: time.UnixMilli(row.FirstSeenMs).UTC()}
		if row.ItemID != nil {
			id := strconv.FormatInt(*row.ItemID, 10)
			if id != "" {
				item.ItemId = &id
			}
		}
		result.Files = append(result.Files, item)
	}
	return result, nil
}

// scanEventVisible shows library events only to callers whose library:read
// scope covers the event's root (IAM-064).
func (app *App) scanEventVisible(ctx context.Context, principal access.Principal, event httpapi.Event) (bool, error) {
	scope := access.ScopeFilter(principal, "library:read")
	allMovies, _ := scope.LibraryGroups(access.KindMovie)
	allTV, _ := scope.LibraryGroups(access.KindTV)
	if allMovies && allTV {
		return true, nil
	}
	var body struct {
		RootID string `json:"rootId"`
	}
	if err := json.Unmarshal(event.Data, &body); err != nil || body.RootID == "" {
		return false, nil
	}
	root, err := app.store.Catalog.RootFolder.Get(ctx, body.RootID)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	target, err := scanRootTarget(ctx, app.store.Catalog, root)
	if err != nil {
		return false, err
	}
	if all, _ := scope.LibraryGroups(target.Kind); all {
		return true, nil
	}
	return scope.Contains(target), nil
}

// libraryScanCheck raises library.root_empty while a root's last scan saw
// none of its catalogued files (IMP-079). Unreachable roots are reported by
// the roots check.
type libraryScanCheck struct{ app *App }

func (libraryScanCheck) ID() string              { return "library_scan" }
func (libraryScanCheck) Scope() health.Scope     { return health.ScopeCluster }
func (libraryScanCheck) Triggers() []string      { return []string{string(gen.ScanCompletedEvent)} }
func (libraryScanCheck) Interval() time.Duration { return 15 * time.Minute }
func (check libraryScanCheck) Run(ctx context.Context) ([]health.Issue, error) {
	rows, err := check.app.store.Catalog.LibraryScan.Query().Where(scanrow.StatusEQ(scanrow.StatusRootEmpty)).All(ctx)
	if err != nil {
		return nil, err
	}
	issues := make([]health.Issue, 0, len(rows))
	for _, row := range rows {
		root, err := check.app.store.Catalog.RootFolder.Get(ctx, row.ID)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		issues = append(issues, health.Issue{Code: "library.root_empty", Severity: health.SeverityWarning,
			Subject: "root_folder:" + root.ID, Args: map[string]any{"rootId": root.ID, "path": root.Path}})
	}
	slices.SortFunc(issues, func(a, b health.Issue) int {
		if a.Subject < b.Subject {
			return -1
		}
		return 1
	})
	return issues, nil
}

// Per-root scan settings bounds (IMP-081). The scheduler ticks every
// scanScheduleInterval, so shorter intervals would not be honoured.
const (
	minFullScanSeconds  = 60 * 60
	minLightScanSeconds = 5 * 60
	maxScanSeconds      = 30 * 24 * 60 * 60
)

// rootScanSettings reads a root's scan settings. A root that was never
// scanned has the schema defaults.
func rootScanSettings(ctx context.Context, catalog *ent.Client, rootID string) (gen.RootFolderScanSettings, error) {
	row, err := catalog.LibraryScan.Get(ctx, rootID)
	if ent.IsNotFound(err) {
		return gen.RootFolderScanSettings{Watch: true, FullIntervalSeconds: 12 * 60 * 60, LightIntervalSeconds: 60 * 60}, nil
	}
	if err != nil {
		return gen.RootFolderScanSettings{}, err
	}
	return gen.RootFolderScanSettings{Watch: row.Watch, FullIntervalSeconds: int(row.IntervalS), LightIntervalSeconds: int(row.LightIntervalS)}, nil
}

// withScanSettings adds the scan settings to root folder resources.
func withScanSettings(ctx context.Context, catalog *ent.Client, roots ...*gen.RootFolderResource) error {
	for _, root := range roots {
		settings, err := rootScanSettings(ctx, catalog, root.Id)
		if err != nil {
			return err
		}
		root.Scan = settings
	}
	return nil
}

// applyRootScanSettings stores the requested scan settings of a root in
// its LibraryScan row. It reports whether anything changed.
func (app *App) applyRootScanSettings(ctx context.Context, tx *store.Tx, rootID string, input *gen.RootFolderScanSettingsInput) (bool, error) {
	if input == nil {
		return false, nil
	}
	current, err := rootScanSettings(ctx, tx.Catalog, rootID)
	if err != nil {
		return false, err
	}
	next := current
	if input.Watch != nil {
		next.Watch = *input.Watch
	}
	if input.FullIntervalSeconds != nil {
		next.FullIntervalSeconds = *input.FullIntervalSeconds
	}
	if input.LightIntervalSeconds != nil {
		next.LightIntervalSeconds = *input.LightIntervalSeconds
	}
	switch {
	case next.FullIntervalSeconds < minFullScanSeconds || next.FullIntervalSeconds > maxScanSeconds:
		return false, problem(422, "validation_failed", "The full scan interval must be between 1 hour and 30 days.")
	case next.LightIntervalSeconds < minLightScanSeconds || next.LightIntervalSeconds > maxScanSeconds:
		return false, problem(422, "validation_failed", "The light scan interval must be between 5 minutes and 30 days.")
	case next.LightIntervalSeconds > next.FullIntervalSeconds:
		return false, problem(422, "validation_failed", "The light scan interval must not exceed the full scan interval.")
	}
	if next == current {
		return false, nil
	}
	row, err := app.scanRow(ctx, tx, rootID)
	if err != nil {
		return false, err
	}
	return true, row.Update().SetWatch(next.Watch).SetIntervalS(int64(next.FullIntervalSeconds)).
		SetLightIntervalS(int64(next.LightIntervalSeconds)).AddVersion(1).Exec(ctx)
}

// refreshWatchers applies watcher settings and root changes now instead of
// at the next schedule tick. The caller must not hold rootMu.
func (app *App) refreshWatchers(ctx context.Context) {
	if err := app.syncWatchers(ctx); err != nil {
		slog.Warn("Could not refresh library watchers", "error", err)
	}
}
