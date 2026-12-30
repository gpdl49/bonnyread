package movie

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

// Torrent seeding lifecycle and failure handling for movies
// (05-downloads §8, §13, §14). Every step runs as a fenced River job on the
// movie's subject; the housekeeping registry re-enqueues seeding jobs that
// were lost. Nothing is timed in memory.

// observeTorrent polls a submitted torrent. The policy engine updates the
// condition clocks in its own fenced write (DLD-051), then the phase
// observation is recorded. A torrent a policy fails, or that the client
// reports errored or missing files, fails (DLD-052, DLD-055, DLD-057).
func (work *DownloadAttempt) observeTorrent(ctx context.Context, row *ent.Download, client downloads.TorrentDownloadClient) error {
	known := row.ClientID
	if known == "" {
		known = row.HeldClientID
	}
	found, err := client.Adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs, Ref: dlclient.ClientRef(known), Marker: row.ID})
	if err != nil {
		phase := string(row.Phase)
		if row.Phase == download.PhaseSubmitting {
			phase = "submission_unknown"
		}
		return work.RecordAndFollow(ctx, row, nzbfast.Observation{Phase: phase, Detail: "client_observation_unavailable"}, nil, "observe", ObservationDelay)
	}
	observation := downloads.TorrentObservation(found, row.ID, known)
	match, ambiguous := found.Match(dlclient.ClientRef(known), row.ID)
	if match == nil || ambiguous {
		return work.RecordObservation(ctx, row, observation)
	}
	if err := downloads.VerifyTorrentTarget(ctx, work.db.Catalog, row.TorrentTarget); errors.Is(err, downloads.ErrClientTargetChanged) {
		return work.ports.BlockClientSubmission(ctx, row)
	} else if err != nil {
		return err
	}
	row, failure, err := work.ports.ApplyDownloadPolicy(ctx, row, downloads.TorrentPolicySubject(client.Adapter, "movie"), match)
	if err != nil {
		return err
	}
	// A policy fails a download only while its phase holds (DLD-042).
	if failure != nil && observation.Phase == string(row.Phase) {
		observation.Phase, observation.Detail = "failed", failure.Detail()
	}
	if failure == nil && observation.Phase == string(row.Phase) {
		reason, err := work.ports.TorrentContentAfterMetadata(ctx, row, client.Adapter, "movie", match)
		if err != nil {
			return err
		}
		if reason != "" {
			observation.Phase, observation.Detail = "failed", reason
		}
	}
	return work.RecordObservation(ctx, row, observation)
}

// torrentFailed is the torrent part of the failure handler (DLD-089). It
// runs in the transaction that moved the Download to failed: it blocklists
// the release with the DLD-091 expiry, records the client disposition
// (DLD-058) and requests a redownload.
func (work *DownloadAttempt) torrentFailed(ctx context.Context, tx *store.Tx, failed *ent.Download, reason string) error {
	now := time.Now().UTC()
	// Read the row this transaction just moved to failed: the client hash
	// may have been recorded by the same update.
	row, err := tx.Catalog.Download.Get(ctx, failed.ID)
	if err != nil {
		return err
	}
	// A policy fail carries its own options (DLD-057, DLD-089).
	options, fromPolicy, err := downloads.PolicyFailOptions(ctx, tx, row.ID, reason)
	if err != nil {
		return err
	}
	if !fromPolicy || options.Blocklist {
		if err := downloads.BlocklistRelease(ctx, tx, row, reason, blocklist.ProtocolTorrent, downloads.KnownPublic(row.Private), now); err != nil {
			return err
		}
	}
	update := tx.Catalog.Download.UpdateOneID(row.ID).SetFailedAt(now)
	if row.TorrentTarget == "" {
		row.TorrentTarget = work.Job.Args.TorrentTarget
		update.SetTorrentTarget(row.TorrentTarget)
	}
	if row.ClientID != "" {
		// The torrent is in the client. Public payloads are removed with
		// their data; private ones stay with the seeding manager. Missing
		// files have no data to remove.
		update.SetRetention(download.RetentionSeeding)
		switch {
		case reason == "missing_files":
			update.SetRemoval(download.RemovalRemove).SetRetentionDetail(downloads.RetentionFailureRemoval)
		case fromPolicy && downloads.RemovalFor(options.ClientDisposition) != nil:
			update.SetRemoval(*downloads.RemovalFor(options.ClientDisposition)).SetRetentionDetail(downloads.RetentionFailureRemoval)
		case fromPolicy:
			update.SetRetentionDetail(downloads.RetentionKeptFailure)
		case downloads.KnownPublic(row.Private):
			update.SetRemoval(download.RemovalRemoveData).SetRetentionDetail(downloads.RetentionFailureRemoval)
		default:
			update.SetRetentionDetail(downloads.RetentionKeptFailure)
		}
	}
	if err := update.Exec(ctx); err != nil {
		return err
	}
	if row.ClientID != "" {
		if err := work.enqueueSeed(ctx, tx, row, 0); err != nil {
			return err
		}
	}
	// Interactive grabs do not redownload by default (DLD-089 step 4).
	if work.Job.Args.Requester != "" || (fromPolicy && !options.Search) {
		return nil
	}
	movieID, err := downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID)
	if err != nil {
		return err
	}
	return work.search.RequestRedownload(ctx, tx, movieID, now)
}

// requestRedownload starts the existing automatic search for the movie,
// subject to the recurrence guard (DLD-093).
func (s *Search) RequestRedownload(ctx context.Context, tx *store.Tx, movieID int64, now time.Time) error {
	enabled, err := tx.Catalog.Indexer.Query().Where(indexer.EnableAutoSearchEQ(true)).Exist(ctx)
	if err != nil || !enabled {
		return err
	}
	// Failures count per target (DLD-048).
	recent, err := tx.Catalog.Download.Query().Where(download.HasTargetsWith(downloadtarget.ItemIDEQ(movieID)), download.PhaseEQ(download.PhaseFailed),
		download.FailedAtGT(now.Add(-downloads.RedownloadWindow))).Count(ctx)
	if err != nil {
		return err
	}
	if recent >= downloads.RedownloadLimit {
		item := strconv.FormatInt(movieID, 10)
		return tx.Publish(ctx, "activity", "search.intent_dropped", map[string]any{
			"type": "search.intent_dropped", "reason": "recurrence", "itemId": item,
		})
	}
	movie, err := catalogrow.MovieByID(ctx, tx.Catalog, movieID)
	if err != nil || !movie.Monitored {
		return err
	}
	wanted, err := AutomaticWanted(ctx, s.engine, tx.Catalog, movie)
	if err != nil || !wanted {
		return err
	}
	// The redownload lane of the search queue throttles it (DLD-092, DLD-111).
	_, err = s.managed.QueueItemSearch(ctx, tx, movieID, searchintent.LaneRedownload, "redownload", nil)
	return err
}

func (s *Search) EnqueueSeed(ctx context.Context, tx *store.Tx, row *ent.Download, delay time.Duration) error {
	if row.RetentionDetail == downloads.DetailClientTargetChanged {
		current, err := torrenttransport.CurrentTarget(ctx, tx.Catalog)
		if err != nil || current == "" || current != row.TorrentTarget {
			return err
		}
	}
	movieID, err := downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID)
	if err != nil {
		return err
	}
	_, err = s.enqueue(ctx, tx, workflow.Args{Action: "seed", ItemID: movieID, Target: row.ID,
		Owner: s.owner(), TorrentTarget: row.TorrentTarget}, delay)
	return err
}

func (work *DownloadAttempt) Seed(ctx context.Context) error {
	service := downloads.NewSeedingAttempt(work.db, work.downloadDir, work.Job.Args.Target, work.Job.Args.TorrentTarget, work.complete,
		work.ports.TorrentClient, work.ports.Clock, work.clientSnapshots, work.ports.DownloadNetwork,
		work.libraryShares, work.overlapsLibrary, work.enqueueSeed,
		func(ctx context.Context, tx *store.Tx, id string, version int64) error {
			return store.PublishChange(ctx, tx, "activity", "download", id, "updated", version)
		})
	return service.Run(ctx)
}
func (work *DownloadAttempt) overlapsLibrary(ctx context.Context, savePath string) bool {
	return libraryroots.OverlapsLibrary(ctx, work.db.Catalog, savePath)
}

func (work *DownloadAttempt) libraryShares(ctx context.Context, row *ent.Download) (bool, error) {
	return libraryroots.LibraryShares(ctx, work.db, work.downloadDir, row)
}

func (work *DownloadAttempt) enqueueSeed(ctx context.Context, tx *store.Tx, row *ent.Download, delay time.Duration) error {
	return work.search.EnqueueSeed(ctx, tx, row, delay)
}
func (work *DownloadAttempt) inspectDownloadImport(ctx context.Context, id, storage string) (placement.Effect, error) {
	if work.ports.Staged(storage) {
		return work.ports.InspectStaged(ctx, id, storage)
	}
	if work.Job.Args.TorrentTarget == "" {
		return work.InspectImportPayload(ctx, id, storage)
	}
	roots, ok := work.files.(interface {
		TorrentFile(string, string, string) (string, error)
		BlackholeEntry(string, string, string) (string, error)
	})
	if !ok {
		return placement.Effect{}, errors.New("torrent payload inspection is unavailable")
	}
	connection, err := work.ports.TorrentClient(ctx)
	if err != nil {
		return placement.Effect{}, err
	}
	var source string
	if connection != nil && connection.Blackhole != nil && connection.Target == work.Job.Args.TorrentTarget {
		source, err = roots.BlackholeEntry(connection.Blackhole.Completed, storage, id)
	} else {
		source, err = roots.TorrentFile(storage, qbittorrent.Category, id)
	}
	if err != nil {
		return placement.Effect{}, err
	}
	fingerprint, err := work.files.Inspect(ctx, source)
	return placement.Effect{ID: id, Source: source, Fingerprint: fingerprint}, err
}

// The workflow keeps its R8 job dispatch and kind-specific continuation.
func (work *DownloadAttempt) torrentDownload(ctx context.Context, row *ent.Download) error {
	service := downloads.NewSubmission(work.db, work.downloadDir, work.Job.Args.TorrentTarget,
		work.blackholeOwner, work.Fence, work.Job.JobRow, ObservationDelay, work.ports.TorrentClient,
		func(ctx context.Context, row *ent.Download) ([]byte, error) {
			return work.indexers.FetchManagedPayload(ctx, row, true)
		}, work.ports.ContentCheck,
		func(ctx context.Context, row *ent.Download, client downloads.TorrentDownloadClient, data []byte) error {
			return work.SendDownload(ctx, row, client, data)
		},
		work.observeTorrent,
		func(ctx context.Context, row *ent.Download, observation nzbfast.Observation, action string, delay time.Duration) error {
			return work.RecordAndFollow(ctx, row, observation, nil, action, delay)
		}, work.RecordObservation, work.ports.BlockClientSubmission, work.ports.Clock, work.ports.DownloadDegraded)
	return service.Run(ctx, row)
}
