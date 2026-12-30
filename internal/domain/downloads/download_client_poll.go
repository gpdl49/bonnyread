package downloads

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	entschedule "github.com/gpdl49/bonnyread/internal/platform/store/ent/schedule"
)

// Client polling (DLD-035, DLD-119): one per-entity schedule row per client,
// dlclient.poll:<id>, created and deleted with the client. Each run lists the
// client and sets the row's next run from the adaptive band. Per-download
// observation and the seeding manager still run as their own fenced jobs;
// this job owns the client-wide listing that absence detection (DLD-039)
// reads.

type ClientPollArgs struct {
	Client string `json:"client" river:"unique"`
}

func (ClientPollArgs) Kind() string { return "download_client_poll" }

func ClientPollKey(id string) string { return "dlclient.poll:" + id }

// ClientPollSchedule polls on the slow band; each run then moves
// next_run_at to its own band.
func ClientPollSchedule(id string) schedule.Def {
	return schedule.Def{Key: ClientPollKey(id), Kind: ClientPollArgs{}.Kind(), Args: ClientPollArgs{Client: id},
		SpecKind: schedule.Interval, Spec: dlclient.DefaultPollBands.Slow.String(), Overlap: schedule.Skip,
		OwnerType: "download_client", OwnerID: id}
}

type downloadClientPollWorker struct {
	river.WorkerDefaults[ClientPollArgs]
	jobs *Jobs
}

func (w *downloadClientPollWorker) Work(ctx context.Context, job *river.Job[ClientPollArgs]) error {
	key := ClientPollKey(job.Args.Client)
	fence, err := w.jobs.store.Claim(ctx, key, job.JobRow)
	if err != nil {
		return err
	}
	next := w.jobs.Poll(ctx, job.Args.Client)
	return store.Complete(ctx, w.jobs.store, fence, job, func(tx *store.Tx) error {
		// The row may have been deleted with its client meanwhile.
		_, err := tx.Catalog.Schedule.Update().Where(entschedule.IDEQ(key)).
			SetNextRunAtMs(time.Now().Add(next).UnixMilli()).Save(ctx)
		return err
	})
}

// Poll lists one client and returns the delay to its next
// poll. A failed listing polls again on the slow band at the latest.
func (jobs *Jobs) Poll(ctx context.Context, id string) time.Duration {
	bands := dlclient.DefaultPollBands
	switch id {
	case torrenttransport.NZBFastClientID:
		return jobs.pollNZBFast(ctx)
	case torrenttransport.MovieClientID:
	default:
		return bands.Slow
	}
	connection, err := jobs.connection(ctx)
	if err != nil || connection == nil {
		return bands.Slow
	}
	if connection.Blackhole != nil {
		return jobs.pollBlackhole(ctx, id, connection)
	}
	load, err := jobs.torrentPollLoad(ctx, connection.Target)
	if err != nil {
		return bands.Slow
	}
	started := time.Now()
	snapshot, err := connection.Adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs})
	series.DownloadClientPolled(string(connection.Mode()), time.Since(started), err)
	if jobs.recordClientSnapshot(ctx, id, snapshot, err, time.Since(started)) {
		if err := jobs.RecordClientAbsences(ctx, connection.Target, snapshot, jobs.clock()); err != nil {
			slog.WarnContext(ctx, "Download absence check failed", "client", id, "error", err)
		}
	}
	return dlclient.PollInterval(bands, load)
}

// pollNZBFast checks that NZBFast answers. NZBFast cannot list every item
// with the guarantees absence decisions need, so each Download is still
// observed by its marker; this poll records the client's reachability for
// per-client degradation (DLD-053) and the poll metrics (DLD-123), on the
// fast band while a Download is in flight on it.
func (jobs *Jobs) pollNZBFast(ctx context.Context) time.Duration {
	bands := dlclient.DefaultPollBands
	client := jobs.nzbfastProbe()
	if client == nil {
		return bands.Slow
	}
	started := time.Now()
	err := client(ctx)
	jobs.recordClientReachable(ctx, torrenttransport.NZBFastClientID, string(dlclient.Usenet), time.Since(started), err)
	load, loadErr := jobs.nzbfastPollLoad(ctx)
	if err != nil || loadErr != nil {
		return bands.Slow
	}
	return dlclient.PollInterval(bands, load)
}

// pollBlackhole checks the blackhole's folders. A blackhole is observed per
// Download from its completed folder; the poll records whether the folders
// are usable (DLD-053) and the poll metrics (DLD-123).
func (jobs *Jobs) pollBlackhole(ctx context.Context, id string, connection *torrenttransport.Connection) time.Duration {
	started := time.Now()
	err := connection.Adapter.Health(ctx)
	jobs.recordClientReachable(ctx, id, string(connection.Mode()), time.Since(started), err)
	return dlclient.DefaultPollBands.Slow
}

// recordClientReachable records a health-only poll: the client is degraded
// while it cannot be reached.
func (jobs *Jobs) recordClientReachable(ctx context.Context, id, label string, latency time.Duration, err error) {
	series.DownloadClientPolled(label, latency, err)
	if err != nil {
		slog.DebugContext(ctx, "Download client poll failed", "client", id, "latency", latency, "error", err)
	}
	jobs.snapshots.mu.Lock()
	jobs.snapshots.markUnusable(id, err != nil, jobs.clock())
	jobs.snapshots.mu.Unlock()
}

// nzbfastPollLoad counts the Downloads NZBFast holds for bonnyread: those
// without a torrent target that have not reached a terminal phase.
func (jobs *Jobs) nzbfastPollLoad(ctx context.Context) (dlclient.PollLoad, error) {
	var load dlclient.PollLoad
	active, err := jobs.store.Catalog.Download.Query().Where(download.Or(download.TorrentTargetIsNil(), download.TorrentTargetEQ("")),
		download.PhaseIn(download.PhaseSubmitting, download.PhaseSubmissionUnknown, download.PhaseDownloading, download.PhaseDuplicateHeld)).
		Count(ctx)
	load.Active = active
	return load, err
}

// RecordClientAbsences applies one complete, non-collapsed listing taken at
// at to the Downloads the client should hold (DLD-039): a Download the
// listing lacks records an absence, and one it shows again ends its absence
// run. The store vanishes a Download after VanishPolls absences spanning
// VanishSpan.
// Downloads still submitting have their own marker reconcile, and one with
// a pending removal belongs to the seeding manager. Each Download commits
// on its own, so one moved row (ErrDownloadMoved) skips only itself.
func (jobs *Jobs) RecordClientAbsences(ctx context.Context, target string, snapshot dlclient.Snapshot, at time.Time) error {
	rows, err := jobs.store.Catalog.Download.Query().Where(download.TorrentTargetEQ(target), download.RemovalIsNil(),
		download.RetentionNotIn(download.RetentionVanished, download.RetentionRemoved),
		download.Or(download.PhaseEQ(download.PhaseDownloading),
			download.And(download.PhaseIn(downloadrow.DownloadTerminalPhases...), download.RetentionEQ(download.RetentionSeeding)))).
		All(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		// Presence is by marker: an item re-added under a new hash is not
		// absent; reconciling its identity is the observer's work.
		if match, ambiguous := snapshot.Match("", row.ID); match != nil || ambiguous {
			if row.AbsentPolls > 0 {
				if err := jobs.store.Transact(ctx, func(tx *store.Tx) error { return repo.ClearDownloadAbsence(ctx, tx, row.ID) }); err != nil {
					return err
				}
			}
			continue
		}
		err := jobs.store.Transact(ctx, func(tx *store.Tx) error {
			vanished, err := repo.RecordDownloadAbsence(ctx, tx, row.ID, row.Version, at)
			if err != nil || !vanished {
				return err
			}
			if row.Phase == download.PhaseDownloading {
				// The grab was abandoned: a TV season's holds covering its
				// episodes are re-evaluated at once, as for a failed grab
				// (EVL-079). Movie targets have no TV holds.
				if err := jobs.holdResolver.ResolveDownloadHolds(ctx, tx, row.ID); err != nil {
					return err
				}
			}
			return jobs.publishActivity(ctx, tx, row.ID, row.Version+1)
		})
		if err != nil && !errors.Is(err, downloadrow.ErrDownloadMoved) {
			return err
		}
	}
	return nil
}

// torrentPollLoad counts what the client holds for bonnyread.
func (jobs *Jobs) torrentPollLoad(ctx context.Context, target string) (dlclient.PollLoad, error) {
	var load dlclient.PollLoad
	rows, err := jobs.store.Catalog.Download.Query().Where(download.TorrentTargetEQ(target),
		download.Or(download.PhaseNotIn(downloadrow.DownloadTerminalPhases...),
			download.RetentionIn(download.RetentionActive, download.RetentionSeeding))).
		Select(download.FieldPhase, download.FieldRetention).All(ctx)
	if err != nil {
		return load, err
	}
	for _, row := range rows {
		switch row.Phase {
		case download.PhaseSubmitting, download.PhaseSubmissionUnknown, download.PhaseDownloading, download.PhaseDuplicateHeld:
			load.Active++
		case download.PhaseImported, download.PhaseFailed, download.PhaseAbandoned:
			load.Seeding++
		default:
			load.Other++
		}
	}
	return load, nil
}

// ClientSnapshots keeps each client's last listing size, a performance
// cache (DLD-002) for the collapse check (DLD-020). After a restart the
// first listing has no predecessor and is treated as incomplete, which the
// three-poll absence rule (DLD-039) absorbs.
type ClientSnapshots struct {
	mu   sync.Mutex
	last map[string]int
	// unusable marks a client whose last listing failed or was incomplete:
	// its per-client degraded health of DLD-053.
	unusable           map[string]bool
	recovered          map[string]time.Time
	connectivityMu     sync.Mutex
	connectivityTarget string
	connectivity       clientConnectivity
}

// degraded reports DLD-053 per-client degradation: the last client-wide
// listing failed, was incomplete or collapsed. Condition clocks do not
// advance while it holds.
func (c *ClientSnapshots) Degraded(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unusable[id]
}

func (c *ClientSnapshots) clientResumeAt(id string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.recovered[id]
}

func (c *ClientSnapshots) markUnusable(id string, unusable bool, now time.Time) {
	if c.unusable == nil {
		c.unusable = map[string]bool{}
	}
	if c.unusable[id] && !unusable {
		if c.recovered == nil {
			c.recovered = make(map[string]time.Time)
		}
		c.recovered[id] = now.UTC()
	}
	c.unusable[id] = unusable
}

// observe returns whether snapshot is complete enough for absence decisions
// and records its size.
func (c *ClientSnapshots) observe(id string, snapshot dlclient.Snapshot, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = map[string]int{}
	}
	previous, seen := c.last[id]
	usable := snapshot.OK && snapshot.Complete && !dlclient.Collapsed(previous, len(snapshot.Items))
	c.markUnusable(id, !usable, now)
	if usable {
		c.last[id] = len(snapshot.Items)
	}
	return usable && seen
}

// recordClientSnapshot logs a failed poll and updates the collapse cache.
// It reports whether the snapshot may be used for absence decisions.
func (jobs *Jobs) recordClientSnapshot(ctx context.Context, id string, snapshot dlclient.Snapshot, err error, latency time.Duration) bool {
	if err != nil {
		slog.DebugContext(ctx, "Download client poll failed", "client", id, "latency", latency, "error", err)
		jobs.snapshots.mu.Lock()
		jobs.snapshots.markUnusable(id, true, jobs.clock())
		jobs.snapshots.mu.Unlock()
		return false
	}
	return jobs.snapshots.observe(id, snapshot, jobs.clock())
}

// SyncPollSchedules keeps the clients' poll schedules in step with
// their configuration, in the caller's transaction: the torrent client or
// blackhole (dlclient.poll:movie) and NZBFast (dlclient.poll:nzbfast), which
// is configured at start-up.
func (jobs *Jobs) SyncPollSchedules(ctx context.Context, tx *store.Tx) error {
	if jobs.nzbfastProbe() != nil {
		if err := jobs.schedules().Put(ctx, tx, ClientPollSchedule(torrenttransport.NZBFastClientID)); err != nil {
			return err
		}
	} else if err := jobs.schedules().Delete(ctx, tx, ClientPollKey(torrenttransport.NZBFastClientID)); err != nil {
		return err
	}
	settings, err := torrenttransport.ReadSettings(ctx, tx.Catalog)
	if err != nil {
		return err
	}
	if !torrenttransport.HasCredentials(settings) {
		return jobs.schedules().Delete(ctx, tx, ClientPollKey(torrenttransport.MovieClientID))
	}
	return jobs.schedules().Put(ctx, tx, ClientPollSchedule(torrenttransport.MovieClientID))
}
