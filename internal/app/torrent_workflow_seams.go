package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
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
func (work attempt) observeTorrent(ctx context.Context, row *ent.Download, client downloads.TorrentDownloadClient) error {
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
		return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: phase, Detail: "client_observation_unavailable"}, nil, "observe", observationDelay)
	}
	observation := downloads.TorrentObservation(found, row.ID, known)
	match, ambiguous := found.Match(dlclient.ClientRef(known), row.ID)
	if match == nil || ambiguous {
		return work.recordObservation(ctx, row, observation)
	}
	row, failure, err := work.applyDownloadPolicy(ctx, row, downloads.TorrentPolicySubject(client.Adapter, "movie"), match)
	if err != nil {
		return err
	}
	// A policy fails a download only while its phase holds (DLD-042).
	if failure != nil && observation.Phase == string(row.Phase) {
		observation.Phase, observation.Detail = "failed", failure.Detail()
	}
	if failure == nil && observation.Phase == string(row.Phase) {
		reason, err := work.torrentContentAfterMetadata(ctx, row, client.Adapter, "movie", match)
		if err != nil {
			return err
		}
		if reason != "" {
			observation.Phase, observation.Detail = "failed", reason
		}
	}
	return work.recordObservation(ctx, row, observation)
}

// torrentFailed is the torrent part of the failure handler (DLD-089). It
// runs in the transaction that moved the Download to failed: it blocklists
// the release with the DLD-091 expiry, records the client disposition
// (DLD-058) and requests a redownload.
func (work attempt) torrentFailed(ctx context.Context, tx *store.Tx, failed *ent.Download, reason string) error {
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
		row.TorrentTarget = work.job.Args.TorrentTarget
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
	if work.job.Args.Requester != "" || (fromPolicy && !options.Search) {
		return nil
	}
	movieID, err := downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID)
	if err != nil {
		return err
	}
	return work.app.requestRedownload(ctx, tx, movieID, now)
}

// requestRedownload starts the existing automatic search for the movie,
// subject to the recurrence guard (DLD-093).
func (app *App) requestRedownload(ctx context.Context, tx *store.Tx, movieID int64, now time.Time) error {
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
	movie, err := store.MovieByID(ctx, tx.Catalog, movieID)
	if err != nil || !movie.Monitored {
		return err
	}
	wanted, err := automaticWanted(ctx, app.releaseParser, tx.Catalog, movie)
	if err != nil || !wanted {
		return err
	}
	// The redownload lane of the search queue throttles it (DLD-092, DLD-111).
	_, err = app.managed.QueueItemSearch(ctx, tx, movieID, searchintent.LaneRedownload, "redownload", nil)
	return err
}

func (work attempt) enqueueSeed(ctx context.Context, tx *store.Tx, row *ent.Download, delay time.Duration) error {
	return work.app.enqueueSeed(ctx, tx, row, delay)
}

func (app *App) enqueueSeed(ctx context.Context, tx *store.Tx, row *ent.Download, delay time.Duration) error {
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
	_, err = app.enqueue(ctx, tx, workArgs{Action: "seed", ItemID: movieID, Target: row.ID,
		Owner: app.server.OwnerName, TorrentTarget: row.TorrentTarget}, delay)
	return err
}

// startSeeding hands an imported torrent to the seeding manager (DLD-095)
// and evaluates it at once (DLD-105).
func (work attempt) startSeeding(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	if row.ClientID == "" {
		// A blackhole download has no client torrent: its retention axis
		// stays none and nothing is ever removed (DLD-030).
		return nil
	}
	update := tx.Catalog.Download.UpdateOneID(row.ID).SetRetention(download.RetentionSeeding).SetRetentionDetail(downloads.RetentionSeeding)
	if row.TorrentTarget == "" {
		update.SetTorrentTarget(work.job.Args.TorrentTarget)
	}
	updated, err := update.Save(ctx)
	if err != nil {
		return err
	}
	return work.enqueueSeed(ctx, tx, updated, 0)
}

// seed is the seeding manager's evaluation of one Download (DLD-098).
// overlapsLibrary refuses data removal when a save path overlaps any library
// root, so a client removal can never reach library files.
func (work attempt) overlapsLibrary(ctx context.Context, savePath string) bool {
	roots, err := work.app.store.Catalog.RootFolder.Query().All(ctx)
	if err != nil {
		return true
	}
	for _, root := range roots {
		if placement.OverlappingRoots(root.Path, savePath) {
			return true
		}
	}
	return false
}

// libraryShares reports whether the movie's library file shares storage
// with this Download's payload. It compares the one recorded source and
// destination pair; it is not a link-count scan. A library file the catalog
// records but that cannot be inspected counts as shared.
func (app *App) libraryShares(ctx context.Context, row *ent.Download) (bool, error) {
	if row.SourcePath == "" || row.LibraryPath == "" {
		return false, nil
	}
	// A TV import journal pins its root; a movie uses the default root.
	var root *ent.RootFolder
	var err error
	if row.RootFolderID != nil {
		root, err = app.store.Catalog.RootFolder.Get(ctx, *row.RootFolderID)
	} else {
		root, err = defaultMovieRoot(ctx, app.store.Catalog)
	}
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	recorded, err := app.store.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(root.ID), catalogfile.PathEQ(row.LibraryPath)).Exist(ctx)
	if err != nil {
		return false, err
	}
	source, sourceErr := os.Stat(filepath.Join(app.downloadDir, row.SourcePath))
	if errors.Is(sourceErr, os.ErrNotExist) {
		return false, nil
	}
	library, libraryErr := os.Stat(filepath.Join(root.Path, row.LibraryPath))
	if sourceErr != nil || libraryErr != nil {
		return recorded && !errors.Is(libraryErr, os.ErrNotExist), nil
	}
	return os.SameFile(source, library), nil
}

// registerTorrentSeeding adds the recovery sweep: every Download the
// seeding manager owns has a pending evaluation job.

// R8 owns dispatch, publication and the original workflow completion fence.
// R7b supplies the library evidence used for delete-data decisions.
func (work attempt) seed(ctx context.Context) error {
	service := downloads.NewSeedingAttempt(work.app.store, work.app.downloadDir, work.job.Args.Target, work.job.Args.TorrentTarget, work.complete,
		work.app.torrentClient, work.app.clock, work.app.libraryShares, work.overlapsLibrary, work.enqueueSeed,
		func(ctx context.Context, tx *store.Tx, id string, version int64) error {
			return publishChange(ctx, tx, "activity", "download", id, "updated", version)
		})
	return service.Run(ctx)
}
