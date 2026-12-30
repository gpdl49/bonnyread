package app

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	dlhousekeeping "github.com/gpdl49/bonnyread/internal/domain/downloads/housekeeping"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// Download housekeeping (05-downloads §15). The orphan run has its own hourly
// schedule (DLD-106); history retention joins the daily housekeeping registry.

const (
	downloadOrphanInterval = time.Hour
	// quarantineName is the quarantine inside the download root: on the same
	// filesystem, so a move never copies payloads onto the state volume, and
	// outside every scan root.
	quarantineName = ".bonnyread-quarantine"
)

// downloadCategories name the directories under the download root that
// Bonnyread's clients save into. Their top-level entries are the orphan
// candidates; nothing else under the root is Bonnyread's to judge.
var downloadCategories = []string{qbittorrent.Category, nzbfast.TVCategory}

type downloadOrphanArgs struct{}

func (downloadOrphanArgs) Kind() string { return "download_orphan_cleanup" }

type downloadOrphanWorker struct {
	river.WorkerDefaults[downloadOrphanArgs]
	app *App
}

// Timeout allows for copying across devices.
func (*downloadOrphanWorker) Timeout(*river.Job[downloadOrphanArgs]) time.Duration {
	return 30 * time.Minute
}

func (w *downloadOrphanWorker) Work(ctx context.Context, _ *river.Job[downloadOrphanArgs]) error {
	_, err := w.app.cleanDownloadOrphans(ctx, w.app.clock())
	if errors.Is(err, dlhousekeeping.ErrIncomplete) {
		// Not a failure of the job: the next run tries again (DLD-107).
		slog.Info("Skipped orphaned download cleanup", "reason", err)
		return nil
	}
	return err
}

// cleanDownloadOrphans runs one DLD-106 pass at now. It returns
// ErrIncomplete, having changed nothing, unless every client listed all of
// its items (DLD-107).
func (app *App) cleanDownloadOrphans(ctx context.Context, now time.Time) (dlhousekeeping.Report, error) {
	// The listings come first: anything added after them is too new to move,
	// and the Download rows read below already know about it.
	listed, err := app.listDownloadClients(ctx)
	if err != nil {
		return dlhousekeeping.Report{}, err
	}
	options := dlhousekeeping.OrphanOptions{
		Excludes: dlhousekeeping.DefaultExcludes(), QuarantineDir: filepath.Join(app.downloadDir, quarantineName), Now: now,
	}
	for _, category := range downloadCategories {
		options.Roots = append(options.Roots, filepath.Join(app.downloadDir, category))
	}
	if options.Claimed, err = app.claimedDownloadPaths(ctx, listed); err != nil {
		return dlhousekeeping.Report{}, err
	}
	roots, err := app.store.Catalog.RootFolder.Query().All(ctx)
	if err != nil {
		return dlhousekeeping.Report{}, err
	}
	for _, root := range roots {
		options.Libraries = append(options.Libraries, root.Path)
	}
	report, err := dlhousekeeping.CleanOrphans(ctx, options)
	series.DownloadOrphanQuarantined(report.QuarantinedBytes)
	if report.Quarantined > 0 || report.Purged > 0 {
		slog.Info("Cleaned orphaned download data", "quarantined", report.Quarantined, "quarantined_bytes", report.QuarantinedBytes,
			"purged", report.Purged, "purged_bytes", report.PurgedBytes)
	}
	return report, err
}

// listDownloadClients lists every item of every configured client
// (ListScope=All) and returns their content and save paths. NZBFast and the
// blackhole cannot enumerate their items, so either one skips the run, as
// does having no client at all: nothing then says what is still in use.
func (app *App) listDownloadClients(ctx context.Context) ([]string, error) {
	connection, err := app.torrentClient(ctx)
	if err != nil {
		return nil, err
	}
	var snapshots []dlclient.Snapshot
	var savePaths []string
	if _, unconfigured := app.downloader.(unconfiguredDownloader); !unconfigured {
		snapshot, err := dlclient.NZBFastAdapter{}.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeAll})
		if err != nil || !snapshot.Complete {
			return nil, errors.Join(dlhousekeeping.ErrIncomplete, errors.New("NZBFast cannot list all of its items"), err)
		}
		snapshots = append(snapshots, snapshot)
	}
	if connection != nil {
		if connection.Blackhole != nil {
			return nil, errors.Join(dlhousekeeping.ErrIncomplete, errors.New("a torrent blackhole cannot be listed"))
		}
		snapshot, err := connection.Adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeAll})
		if err != nil {
			return nil, errors.Join(dlhousekeeping.ErrIncomplete, err)
		}
		// A listing that collapsed, or the first after a restart, proves no
		// absence (DLD-020).
		if !app.clientSnapshots.observe(torrenttransport.MovieClientID+":all", snapshot) {
			return nil, errors.Join(dlhousekeeping.ErrIncomplete, errors.New("the torrent listing has no comparable predecessor"))
		}
		snapshots = append(snapshots, snapshot)
		for _, item := range snapshot.Items {
			savePaths = append(savePaths, item.SavePath)
		}
	}
	if len(snapshots) == 0 {
		return nil, errors.Join(dlhousekeeping.ErrIncomplete, errors.New("no download client is configured"))
	}
	paths, err := dlhousekeeping.ClientPaths(snapshots...)
	if err != nil {
		return nil, err
	}
	// A save path claims only the directory it names, never a whole scan
	// root: a torrent saved straight into the category directory must not
	// keep every orphan there.
	for _, save := range savePaths {
		if parent := filepath.Dir(filepath.Clean(save)); slices.Contains(downloadCategories, filepath.Base(parent)) {
			paths = append(paths, save)
		}
	}
	return paths, nil
}

// claimedDownloadPaths adds to the listed paths what Bonnyread's own records
// hold: the directories of Downloads that are not terminal, or whose payload
// a client still holds, and their source paths (DLD-106).
func (app *App) claimedDownloadPaths(ctx context.Context, listed []string) ([]string, error) {
	claimed := slices.Clone(listed)
	// A listed path also claims the entry of the same name here, in case a
	// remote path mapping is missing.
	for _, path := range listed {
		parts := strings.Split(filepath.ToSlash(path), "/")
		for i, part := range parts[:max(len(parts)-1, 0)] {
			if slices.Contains(downloadCategories, part) {
				claimed = append(claimed, filepath.Join(app.downloadDir, part, parts[i+1]))
			}
		}
	}
	rows, err := app.store.Catalog.Download.Query().Where(download.Or(
		download.PhaseNotIn(downloadrow.DownloadTerminalPhases...),
		download.RetentionIn(download.RetentionActive, download.RetentionSeeding, download.RetentionStopped),
	)).Select(download.FieldID, download.FieldSourcePath).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		for _, category := range downloadCategories {
			claimed = append(claimed, filepath.Join(app.downloadDir, category, row.ID))
		}
		if filepath.IsLocal(row.SourcePath) {
			claimed = append(claimed, filepath.Join(app.downloadDir, row.SourcePath))
		}
	}
	return claimed, nil
}

// registerDownloadHousekeeping reports the Download history past its
// retention. It deletes nothing until a shared History table exists to
// compact it into (DLD-109, OPN-203).
func (app *App) registerDownloadHousekeeping(register func(string, time.Duration, func(context.Context) (housekeeping.Result, error)) error) error {
	return register("downloads.history_retention", time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		ids, err := dlhousekeeping.ExpiredHistory(ctx, app.store.Catalog, app.clock().Add(-dlhousekeeping.DefaultHistoryRetention))
		if err == nil && len(ids) > 0 {
			slog.Info("Download history is past its retention and is kept until it can be compacted", "downloads", len(ids))
		}
		return housekeeping.Result{}, err
	})
}
