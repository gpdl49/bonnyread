package downloads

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
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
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

type OrphanArgs struct{}

func (OrphanArgs) Kind() string { return "download_orphan_cleanup" }

type downloadOrphanWorker struct {
	river.WorkerDefaults[OrphanArgs]
	jobs *Jobs
}

// Timeout allows for copying across devices.
func (*downloadOrphanWorker) Timeout(*river.Job[OrphanArgs]) time.Duration {
	return 30 * time.Minute
}

func (w *downloadOrphanWorker) Work(ctx context.Context, _ *river.Job[OrphanArgs]) error {
	_, err := w.jobs.CleanOrphans(ctx, w.jobs.clock())
	if errors.Is(err, dlhousekeeping.ErrIncomplete) {
		// Not a failure of the job: the next run tries again (DLD-107).
		slog.Info("Skipped orphaned download cleanup", "reason", err)
		return nil
	}
	return err
}

// CleanOrphans runs one DLD-106 pass at now. Each client must provide usable
// observations. When NZBFast is configured, those observations only veto
// candidates with positive provenance from Bonnyread.
func (jobs *Jobs) CleanOrphans(ctx context.Context, now time.Time) (dlhousekeeping.Report, error) {
	var reason string
	defer func() { series.DownloadOrphanSkip(reason) }()
	native := jobs.hasNZBFast()
	connection, err := jobs.connection(ctx)
	if err != nil {
		reason = "torrent_unavailable"
		return dlhousekeeping.Report{}, err
	}
	if connection != nil && connection.Blackhole != nil {
		reason = "blackhole"
		return dlhousekeeping.Report{}, incomplete("a torrent blackhole cannot be listed", nil)
	}
	if connection == nil && !native {
		reason = "no_client"
		return dlhousekeeping.Report{}, incomplete("no download client is configured", nil)
	}
	torrents, err := jobs.orphanTorrents(ctx, connection)
	if err != nil {
		reason = "torrent_listing"
		return dlhousekeeping.Report{}, err
	}
	options := dlhousekeeping.OrphanOptions{
		Excludes: dlhousekeeping.DefaultExcludes(), QuarantineDir: filepath.Join(jobs.downloadDir, quarantineName), Now: now,
	}
	if native {
		if jobs.orphanClients.NZBFast == nil {
			reason = "nzbfast_unavailable"
			return dlhousekeeping.Report{}, incomplete("NZBFast orphan checks are unavailable", nil)
		}
		checks := orphanChecks{jobs: jobs, torrent: connection}
		if err := checks.observeNZBFast(ctx); err != nil {
			reason = "nzbfast_listing"
			return dlhousekeeping.Report{}, err
		}
		options.QuarantineDir = filepath.Join(options.QuarantineDir, "identified")
		options.Identify = checks.identify
		options.PurgeClaims = checks.purgeClaims
		options.CanPurge = checks.canPurge
	}
	for _, category := range downloadCategories {
		options.Roots = append(options.Roots, filepath.Join(jobs.downloadDir, category))
	}
	if options.Claimed, err = jobs.claimedDownloadPaths(ctx, torrents.paths); err != nil {
		reason = "claims_unavailable"
		return dlhousekeeping.Report{}, err
	}
	roots, err := jobs.store.Catalog.RootFolder.Query().All(ctx)
	if err != nil {
		reason = "library_roots_unavailable"
		return dlhousekeeping.Report{}, err
	}
	for _, root := range roots {
		options.Libraries = append(options.Libraries, root.Path)
	}
	report, err := dlhousekeeping.CleanOrphans(ctx, options)
	for root, count := range report.Unidentified {
		series.DownloadOrphanUnidentified(root, count.Entries, count.Bytes)
	}
	if err != nil {
		reason = "filesystem_or_claims"
		if errors.Is(err, dlhousekeeping.ErrIncomplete) {
			reason = "client_listing_changed"
		}
	}
	series.DownloadOrphanQuarantined(report.QuarantinedBytes)
	if report.Quarantined > 0 || report.Purged > 0 {
		slog.Info("Cleaned orphaned download data", "quarantined", report.Quarantined, "quarantined_bytes", report.QuarantinedBytes,
			"purged", report.Purged, "purged_bytes", report.PurgedBytes)
	}
	return report, err
}

type orphanTorrents struct {
	paths []string
	items []dlclient.Observation
}

func incomplete(reason string, err error) error {
	return errors.Join(dlhousekeeping.ErrIncomplete, errors.New(reason), err)
}

func (jobs *Jobs) orphanTorrents(ctx context.Context, connection *torrenttransport.Connection) (orphanTorrents, error) {
	if connection == nil {
		return orphanTorrents{}, nil
	}
	snapshot, err := connection.Adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeAll})
	if err != nil {
		return orphanTorrents{}, incomplete("could not list torrents", err)
	}
	// Compare only snapshots from the same captured target.
	key := torrenttransport.MovieClientID + ":all:" + connection.Target
	if !jobs.snapshots.observe(key, snapshot, jobs.clock()) {
		return orphanTorrents{}, incomplete("the torrent listing has no complete comparable predecessor", nil)
	}
	paths, err := dlhousekeeping.ClientPaths(snapshot)
	if err != nil {
		return orphanTorrents{}, err
	}
	for _, item := range snapshot.Items {
		if parent := filepath.Dir(filepath.Clean(item.SavePath)); slices.Contains(downloadCategories, filepath.Base(parent)) {
			paths = append(paths, item.SavePath)
		}
	}
	return orphanTorrents{paths: paths, items: snapshot.Items}, nil
}

// claimedDownloadPaths adds to the listed paths what Bonnyread's own records
// hold: the directories of Downloads that are not terminal, or whose payload
// a client still holds, and their source paths (DLD-106).
func (jobs *Jobs) claimedDownloadPaths(ctx context.Context, listed []string) ([]string, error) {
	return jobs.orphanClaims(ctx, listed, jobs.store.Catalog.Download.Query().Where(download.Or(
		download.PhaseNotIn(downloadrow.DownloadTerminalPhases...),
		download.RetentionIn(download.RetentionActive, download.RetentionSeeding, download.RetentionStopped),
		download.RetentionDetailEQ(DetailClientTargetChanged),
	)), true)
}

func (jobs *Jobs) otherOrphanClaims(ctx context.Context, own string, listed []string) ([]string, error) {
	others := jobs.store.Catalog.Download.Query().Where(download.IDNEQ(own), download.Or(
		download.SourcePathNEQ(""), download.OutputPathNEQ(""), download.StagingPathNEQ(""),
	))
	return jobs.orphanClaims(ctx, listed, others, false)
}

func (jobs *Jobs) orphanClaims(ctx context.Context, listed []string, query *ent.DownloadQuery, claimMarkers bool) ([]string, error) {
	claimed := slices.Clone(listed)
	// A listed path also claims the entry of the same name here, in case a
	// remote path mapping is missing.
	for _, path := range listed {
		parts := strings.Split(filepath.ToSlash(path), "/")
		for i, part := range parts[:max(len(parts)-1, 0)] {
			if slices.Contains(downloadCategories, part) {
				claimed = append(claimed, filepath.Join(jobs.downloadDir, part, parts[i+1]))
			}
		}
	}
	rows, err := query.Select(download.FieldID, download.FieldSourcePath, download.FieldOutputPath, download.FieldStagingPath).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if claimMarkers {
			for _, category := range downloadCategories {
				claimed = append(claimed, filepath.Join(jobs.downloadDir, category, row.ID))
			}
		}
		for _, path := range []string{row.SourcePath, row.OutputPath, row.StagingPath} {
			if filepath.IsAbs(path) {
				claimed = append(claimed, path)
			} else if filepath.IsLocal(path) {
				claimed = append(claimed, filepath.Join(jobs.downloadDir, path))
			}
		}
	}
	return claimed, nil
}

// RegisterHousekeeping reports the Download history past its
// retention. It deletes nothing until a shared History table exists to
// compact it into (DLD-109, OPN-203).
func (jobs *Jobs) RegisterHousekeeping(register func(string, time.Duration, func(context.Context) (housekeeping.Result, error)) error) error {
	return register("downloads.history_retention", time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		ids, err := dlhousekeeping.ExpiredHistory(ctx, jobs.store.Catalog, jobs.clock().Add(-dlhousekeeping.DefaultHistoryRetention))
		if err == nil && len(ids) > 0 {
			slog.Info("Download history is past its retention and is kept until it can be compacted", "downloads", len(ids))
		}
		return housekeeping.Result{}, err
	})
}
