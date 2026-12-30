package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Torrent seeding lifecycle and failure handling for movies
// (05-downloads §8, §13, §14). Every step runs as a fenced River job on the
// movie's subject; the housekeeping registry re-enqueues seeding jobs that
// were lost. Nothing is timed in memory.

const (
	// redownloadWindow and redownloadLimit are the recurrence guard of
	// DLD-093: a movie with this many failed Downloads in the window is not
	// searched again automatically.
	redownloadWindow = 24 * time.Hour
	redownloadLimit  = 3
)

// Retention detail codes (DLD-004).
const (
	retentionSeeding        = "seeding_obligation"
	retentionGoalMet        = "seed_goal_met"
	retentionFailureRemoval = "failure_disposition"
	retentionRemoved        = "removed"
	retentionRemovedData    = "removed_with_data"
	retentionKeptLinked     = "data_kept_library_hardlink"
	retentionKeptOutside    = "data_kept_outside_download_root"
	retentionKeptFailure    = "kept_private_failure"
	retentionUnregistered   = "tracker_unregistered"
	retentionKeptCrossSeed  = "data_kept_cross_seed"
)

func seedDefaults(settings *ent.TorrentClient) seeding.Defaults {
	if settings == nil {
		return seeding.Defaults{Mode: model.SeedRatioOrTime, MinRatio: 1, MinSeconds: 259200}
	}
	return seeding.Defaults{Mode: string(settings.SeedMode), MinRatio: settings.SeedRatio, MinSeconds: settings.SeedSeconds}
}

// captureSeedObligation is the grab-time capture of DLD-011.
func captureSeedObligation(policy *model.SeedPolicy, settings *ent.TorrentClient) model.SeedObligation {
	return seeding.Capture(policy, seedDefaults(settings))
}

func seedPoll(settings *ent.TorrentClient) time.Duration {
	if settings == nil || settings.SeedPollSeconds <= 0 {
		return 5 * time.Minute
	}
	return time.Duration(settings.SeedPollSeconds) * time.Second
}

func knownPublic(private *bool) bool { return private != nil && !*private }

// mergePrivate applies DLD-012: once private, never public again.
func mergePrivate(current, reported *bool) *bool {
	switch {
	case current != nil && *current:
		return current
	case reported != nil:
		value := *reported
		return &value
	default:
		return current
	}
}

func observationOf(t dlclient.Observation) *model.TorrentObservation {
	observed := &model.TorrentObservation{State: t.ClientState, Ratio: t.Ratio, SeedingSeconds: int64(t.SeedingTime / time.Second),
		Seeds: t.Seeders, Peers: t.Leechers, Downloaded: t.Downloaded, Size: t.Total,
		DownRate: t.DownRate, UpRate: t.UpRate, ETASeconds: int64(t.ETA / time.Second)}
	if t.Tracker != dlclient.TrackerUnknown {
		observed.Tracker = string(t.Tracker)
	}
	if t.Progress != nil {
		observed.Progress = *t.Progress
	}
	return observed
}

// observeTorrent polls a submitted torrent. The policy engine updates the
// condition clocks in its own fenced write (DLD-051), then the phase
// observation is recorded. A torrent a policy fails, or that the client
// reports errored or missing files, fails (DLD-052, DLD-055, DLD-057).
func (work attempt) observeTorrent(ctx context.Context, row *ent.Download, client torrentDownloadClient) error {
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
	observation := torrentObservation(found, row.ID, known)
	match, ambiguous := found.Match(dlclient.ClientRef(known), row.ID)
	if match == nil || ambiguous {
		return work.recordObservation(ctx, row, observation)
	}
	row, failure, err := work.applyDownloadPolicy(ctx, row, torrentPolicySubject(client.Adapter, "movie"), match)
	if err != nil {
		return err
	}
	// A policy fails a download only while its phase holds (DLD-042).
	if failure != nil && observation.Phase == string(row.Phase) {
		observation.Phase, observation.Detail = "failed", failure.detail()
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
	options, fromPolicy, err := policyFailOptions(ctx, tx, row.ID, reason)
	if err != nil {
		return err
	}
	if !fromPolicy || options.Blocklist {
		if err := blocklistRelease(ctx, tx, row, reason, blocklist.ProtocolTorrent, knownPublic(row.Private), now); err != nil {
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
			update.SetRemoval(download.RemovalRemove).SetRetentionDetail(retentionFailureRemoval)
		case fromPolicy && removalFor(options.ClientDisposition) != nil:
			update.SetRemoval(*removalFor(options.ClientDisposition)).SetRetentionDetail(retentionFailureRemoval)
		case fromPolicy:
			update.SetRetentionDetail(retentionKeptFailure)
		case knownPublic(row.Private):
			update.SetRemoval(download.RemovalRemoveData).SetRetentionDetail(retentionFailureRemoval)
		default:
			update.SetRetentionDetail(retentionKeptFailure)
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
		download.FailedAtGT(now.Add(-redownloadWindow))).Count(ctx)
	if err != nil {
		return err
	}
	if recent >= redownloadLimit {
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
	update := tx.Catalog.Download.UpdateOneID(row.ID).SetRetention(download.RetentionSeeding).SetRetentionDetail(retentionSeeding)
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
func (work attempt) seed(ctx context.Context) error {
	row, err := work.app.store.Catalog.Download.Get(ctx, work.job.Args.Target)
	if ent.IsNotFound(err) {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	if err != nil {
		return err
	}
	// The manager acts only on the torrents it still owns: imported, failed,
	// or abandoned by a user action (DLD-094, DLD-095).
	if row.Retention != download.RetentionSeeding || !downloadrow.DownloadTerminal(row.Phase) || row.ClientID == "" {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	settings, err := torrenttransport.ReadSettings(ctx, work.app.store.Catalog)
	if err != nil {
		return err
	}
	poll := seedPoll(settings)
	connection, err := work.app.torrentClient(ctx)
	if err != nil {
		return err
	}
	if connection == nil || connection.Target != row.TorrentTarget {
		// The owning client is not configured now. Check again later.
		return work.complete(ctx, func(tx *store.Tx) error { return work.enqueueSeed(ctx, tx, row, poll) })
	}
	polled := time.Now()
	found, err := connection.Adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs, Ref: dlclient.ClientRef(row.ClientID), Marker: row.ID})
	series.DownloadClientPolled(torrentClientLabel(settings), time.Since(polled), err)
	if err != nil {
		return work.complete(ctx, func(tx *store.Tx) error { return work.enqueueSeed(ctx, tx, row, min(poll, time.Minute)) })
	}
	savePath := connection.Adapter.SavePath(row.ID)
	match, _ := found.Match(dlclient.ClientRef(row.ClientID), row.ID)
	if match == nil {
		if row.Removal != nil {
			// A removal reached the client but not the database. Whether it
			// deleted data is read from the save path, not assumed.
			payload := savePath
			if row.SourcePath != "" {
				payload = filepath.Join(work.app.downloadDir, row.SourcePath)
			}
			_, statErr := os.Stat(payload)
			deleted := *row.Removal == download.RemovalRemoveData && errors.Is(statErr, os.ErrNotExist)
			return work.recordRemoval(ctx, row, deleted, removalDetail(deleted))
		}
		// One missing listing is not a vanish: the item may be moving or the
		// client restarting. The absence counts toward DLD-039 and the next
		// check comes sooner.
		return work.recordSeedAbsence(ctx, row, min(poll, time.Minute))
	}
	if row.Removal != nil {
		return work.removeTorrent(ctx, row, connection, settings, *match)
	}
	obligation := captureSeedObligation(nil, settings)
	if row.SeedObligation != nil {
		obligation = *row.SeedObligation
	}
	observed := observationOf(*match)
	now := time.Now().UTC()
	caps := connection.Adapter.Caps()
	private := mergePrivate(row.Private, match.Private)
	rule, err := work.app.seedingRuleFor(ctx, row, private, settings)
	if err != nil {
		return err
	}
	links, err := downloadLinksOf(ctx, work.app.store.Catalog, row.ID)
	if err != nil {
		return err
	}
	unlinked := links.unlinked(rule.UnlinkedMode)
	// Unregistered time voids the obligation (DLD-101). No-seeders is never
	// evaluated while seeding.
	unregistered := seedUnregistered(row, *match, caps, now, poll)
	state := seeding.State{Obligation: obligation, Private: private != nil && *private, Ratio: match.Ratio,
		SeedingSeconds: int64(match.SeedingTime / time.Second), InactiveSeconds: -1, UnregisteredSeconds: unregistered,
		Seeders: -1, Unlinked: unlinked}
	if caps.LastActivity && !match.LastActivity.IsZero() {
		state.InactiveSeconds = int64(max(now.Sub(match.LastActivity), 0) / time.Second)
	}
	if caps.SwarmCounts {
		state.Seeders = match.Seeders
	}
	verdict := seeding.Evaluate(rule, state)
	if verdict.Act && verdict.Action == seeding.ActionStop {
		return work.stopSeeding(ctx, row, connection, verdict, observed, now)
	}
	next := poll
	if verdict.Act {
		next = 0
		if verdict.Reason != seeding.ReasonUnregistered {
			series.DownloadSeedingMet(match.Ratio)
		}
	}
	return work.updateSeeding(ctx, row, func(update *ent.DownloadUpdateOne) {
		update.SetObservedAt(now).SetTorrentObservation(observed).SetUnregisteredSeconds(unregistered)
		if row.AbsentPolls > 0 {
			// Seen again: the absence run ends (DLD-039).
			update.SetAbsentPolls(0).ClearAbsentSince()
		}
		if private != nil {
			update.SetPrivate(*private)
		}
		switch {
		case unlinked && row.UnlinkedAt == nil:
			update.SetUnlinkedAt(now)
		case !unlinked && row.UnlinkedAt != nil:
			update.ClearUnlinkedAt()
		}
		if verdict.Act {
			removal := download.RemovalRemove
			if verdict.Action == seeding.ActionRemoveData {
				removal = download.RemovalRemoveData
			}
			update.SetRemoval(removal).SetRetentionDetail(seedRetentionDetail(verdict.Reason))
		}
	}, next)
}

// seedRetentionDetail is the DLD-004 detail code of a seeding verdict.
func seedRetentionDetail(reason string) string {
	if reason == seeding.ReasonUnregistered {
		return retentionUnregistered
	}
	return retentionGoalMet
}

// seedingRuleFor selects the Download's seeding rule (DLD-098). Without a
// matching rule the default acts once the obligation is met, with the
// client's removal setting.
func (app *App) seedingRuleFor(ctx context.Context, row *ent.Download, private *bool, settings *ent.TorrentClient) (seeding.Rule, error) {
	action := seeding.ActionRemove
	if settings != nil && settings.Removal == torrentclient.RemovalRemoveData {
		action = seeding.ActionRemoveData
	}
	fallback := seeding.Default(action)
	fallback.UnregisteredAfter = seedUnregisteredAfter
	rules, err := loadSeedingRules(ctx, app.store.Catalog)
	if err != nil || len(rules) == 0 {
		return fallback, err
	}
	movie, err := app.store.Catalog.Download.Query().Where(download.IDEQ(row.ID), downloadrow.NotTVDownload()).Exist(ctx)
	if err != nil {
		return fallback, err
	}
	subject := seeding.Subject{Private: private, MediaKind: "tv", ClientID: policyClientTorrent, Phase: string(row.Phase)}
	if movie {
		subject.MediaKind = "movie"
	}
	if row.IndexerID != nil {
		subject.IndexerID = *row.IndexerID
	}
	return seeding.Select(rules, subject, fallback), nil
}

// downloadLinks are the library files placed from one Download: the
// DownloadLink rows of DLD-096. The catalog keeps them as files with
// download_id set by the import that placed them and deleted with the file,
// so they follow library events and never an inode scan.
type downloadLinks struct {
	library, hardlink int
}

func downloadLinksOf(ctx context.Context, client *ent.Client, id string) (downloadLinks, error) {
	files, err := client.CatalogFile.Query().Where(catalogfile.DownloadIDEQ(id), catalogfile.StateEQ(catalogfile.StatePresent)).All(ctx)
	if err != nil {
		return downloadLinks{}, err
	}
	links := downloadLinks{library: len(files)}
	for _, file := range files {
		if file.Transfer != nil && (*file.Transfer == catalogfile.TransferHardlink || *file.Transfer == catalogfile.TransferReflink) {
			links.hardlink++
		}
	}
	return links, nil
}

// unlinked applies a rule's unlinked_mode (DLD-097).
func (l downloadLinks) unlinked(mode string) bool {
	if mode == seeding.UnlinkedHardlink {
		return l.hardlink == 0
	}
	return l.library == 0
}

// stopSeeding stops a torrent whose rule's action is stop. The manager no
// longer owns it once stopped (retention stopped).
func (work attempt) stopSeeding(ctx context.Context, row *ent.Download, connection *torrenttransport.Connection, verdict seeding.Verdict, observed *model.TorrentObservation, now time.Time) error {
	if err := connection.Adapter.Stop(ctx, dlclient.ClientRef(row.ClientID)); err != nil {
		// An adapter without Stop, or a failed call: check again later.
		return work.complete(ctx, func(tx *store.Tx) error { return work.enqueueSeed(ctx, tx, row, time.Minute) })
	}
	return work.updateSeeding(ctx, row, func(update *ent.DownloadUpdateOne) {
		update.SetObservedAt(now).SetTorrentObservation(observed).SetRetention(download.RetentionStopped).
			SetRetentionDetail(seedRetentionDetail(verdict.Reason))
	}, -1)
}

// seedUnregisteredAfter is the default rule.unregistered_after_seconds
// (DLD-101).
var seedUnregisteredAfter int64 = 3600

// seedUnregistered advances the unregistered clock of a seeding torrent:
// the time its tracker has reported it unregistered, credited at most two
// polls per evaluation so that outages never count. A client without tracker
// status never runs it.
func seedUnregistered(row *ent.Download, observed dlclient.Observation, caps dlclient.Caps, now time.Time, poll time.Duration) int64 {
	if !caps.TrackerStatus || observed.Tracker != dlclient.TrackerUnregistered {
		return 0
	}
	if row.ObservedAt == nil {
		return row.UnregisteredSeconds
	}
	elapsed := min(max(now.Sub(*row.ObservedAt), 0), 2*poll)
	return row.UnregisteredSeconds + int64(elapsed/time.Second)
}

// torrentClientLabel is the bounded client label of the DLD-123 poll
// metrics: the configured torrent client mode (qBittorrent auth modes,
// transmission, deluge, rtorrent or blackhole).
func torrentClientLabel(settings *ent.TorrentClient) string {
	if settings == nil {
		return "torrent"
	}
	return string(settings.Mode)
}

// updateSeeding writes one seeding-manager change, publishes it and
// schedules the next evaluation unless next is negative.
func (work attempt) updateSeeding(ctx context.Context, row *ent.Download, change func(*ent.DownloadUpdateOne), next time.Duration) error {
	return work.complete(ctx, func(tx *store.Tx) error {
		update := tx.Catalog.Download.UpdateOneID(row.ID).Where(download.VersionEQ(row.Version)).AddVersion(1)
		change(update)
		if err := update.Exec(ctx); err != nil {
			return err
		}
		if err := publishChange(ctx, tx, "activity", "download", row.ID, "updated", row.Version+1); err != nil {
			return err
		}
		if next < 0 {
			return nil
		}
		return work.enqueueSeed(ctx, tx, row, next)
	})
}

// recordSeedAbsence records that the client's listing lacked a seeding
// Download (DLD-039). Once the store reports it vanished, the manager stops;
// otherwise it checks again after next. A concurrent writer moved the row
// when the CAS misses, so the check reruns at once with a fresh read.
func (work attempt) recordSeedAbsence(ctx context.Context, row *ent.Download, next time.Duration) error {
	return work.complete(ctx, func(tx *store.Tx) error {
		vanished, err := repo.RecordDownloadAbsence(ctx, tx, row.ID, row.Version, work.app.clock())
		switch {
		case errors.Is(err, downloadrow.ErrDownloadMoved):
			return work.enqueueSeed(ctx, tx, row, 0)
		case err != nil:
			return err
		case vanished:
			return publishChange(ctx, tx, "activity", "download", row.ID, "updated", row.Version+1)
		}
		return work.enqueueSeed(ctx, tx, row, next)
	})
}

// removeTorrent applies the pending removal. Data is deleted only when the
// payload is inside this Download's own save path; remove_data is demoted
// to remove (DLD-100) while a library file shares the data (unless the
// client policy allows it), and while another torrent in the client lists an
// overlapping content path (cross-seed).
func (work attempt) removeTorrent(ctx context.Context, row *ent.Download, connection *torrenttransport.Connection, settings *ent.TorrentClient, observed dlclient.Observation) error {
	deleteData := *row.Removal == download.RemovalRemoveData
	detail := removalDetail(deleteData)
	if deleteData {
		savePath := connection.Adapter.SavePath(row.ID)
		content := filepath.Clean(observed.OutputPath)
		linked, err := work.app.libraryShares(ctx, row)
		if err != nil {
			return err
		}
		links, err := downloadLinksOf(ctx, work.app.store.Catalog, row.ID)
		if err != nil {
			return err
		}
		crossSeeded, err := crossSeeded(ctx, connection.Adapter, row.ClientID, content)
		if err != nil {
			// Without a complete listing the overlap is unknown: retry.
			poll := seedPoll(settings)
			return work.complete(ctx, func(tx *store.Tx) error { return work.enqueueSeed(ctx, tx, row, min(poll, time.Minute)) })
		}
		switch {
		case !filepath.IsAbs(content) || !pathWithin(savePath, content) || work.overlapsLibrary(ctx, savePath):
			deleteData, detail = false, retentionKeptOutside
		case (linked || links.hardlink > 0) && (settings == nil || !settings.RemoveLinkedData):
			deleteData, detail = false, retentionKeptLinked
		case crossSeeded:
			deleteData, detail = false, retentionKeptCrossSeed
		}
	}
	if err := connection.Adapter.Remove(ctx, dlclient.ClientRef(row.ClientID), deleteData); err != nil {
		settingsPoll := seedPoll(settings)
		return work.complete(ctx, func(tx *store.Tx) error { return work.enqueueSeed(ctx, tx, row, min(settingsPoll, time.Minute)) })
	}
	return work.recordRemoval(ctx, row, deleteData, detail)
}

// crossSeeded reports whether another torrent in the client, listed with
// ListScope=All, has a content path overlapping content (DLD-100).
func crossSeeded(ctx context.Context, adapter dlclient.TorrentAdapter, own, content string) (bool, error) {
	all, err := adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeAll})
	if err != nil {
		return false, err
	}
	if !all.Complete {
		return false, errors.New("incomplete client listing")
	}
	for _, item := range all.Items {
		if strings.EqualFold(string(item.Ref), own) || item.OutputPath == "" {
			continue
		}
		other := filepath.Clean(item.OutputPath)
		if other == content || pathWithin(content, other) || pathWithin(other, content) {
			return true, nil
		}
	}
	return false, nil
}

func removalDetail(deleteData bool) string {
	if deleteData {
		return retentionRemovedData
	}
	return retentionRemoved
}

func (work attempt) recordRemoval(ctx context.Context, row *ent.Download, deleteData bool, detail string) error {
	return work.updateSeeding(ctx, row, func(update *ent.DownloadUpdateOne) {
		update.SetRetention(download.RetentionRemoved).SetDataDeleted(deleteData).SetRetentionDetail(detail)
	}, -1)
}

func pathWithin(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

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
func (app *App) registerTorrentSeeding(register func(string, time.Duration, func(context.Context) (housekeeping.Result, error)) error) error {
	return register("downloads.torrent_seeding", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		err := app.store.Transact(ctx, func(tx *store.Tx) error {
			rows, err := tx.Catalog.Download.Query().Where(download.RetentionEQ(download.RetentionSeeding),
				download.PhaseIn(downloadrow.DownloadTerminalPhases...)).All(ctx)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if err := app.enqueueSeed(ctx, tx, row, 0); err != nil {
					return err
				}
			}
			return nil
		})
		return housekeeping.Result{}, err
	})
}

// torrentBody is the queue and activity view of a torrent Download
// (DLD-061): seeding progress against the obligation and the no-progress
// clock with the threshold of the policy that would fire.
func torrentBody(row *ent.Download, policies []policy.Policy) map[string]any {
	if row.SeedObligation == nil && row.TorrentTarget == "" {
		return nil
	}
	body := map[string]any{"retention": row.Retention, "dataDeleted": row.DataDeleted, "noProgressSeconds": row.NoProgressSeconds}
	if row.RetentionDetail != "" {
		body["retentionDetail"] = row.RetentionDetail
	}
	if row.Private != nil {
		body["private"] = *row.Private
	}
	if row.Removal != nil {
		body["removal"] = *row.Removal
	}
	if row.ObservedAt != nil {
		body["observedAt"] = row.ObservedAt.UTC()
	}
	if row.Phase == download.PhaseDownloading {
		d, completion := policyDownload(row, policySubject{caps: dlclient.Caps{Protocol: dlclient.Torrent, Progress: true}}, nil)
		if stall, ok := policy.Select(policies, d, dlclient.Caps{Protocol: dlclient.Torrent, Progress: true}, completion)[policy.NoProgress]; ok {
			body["stallAfterSeconds"] = stall.AfterSeconds
		}
	}
	var observed model.TorrentObservation
	if row.TorrentObservation != nil {
		observed = *row.TorrentObservation
		body["state"], body["progress"], body["ratio"] = observed.State, observed.Progress, observed.Ratio
		body["seedingSeconds"], body["seeds"], body["peers"] = observed.SeedingSeconds, observed.Seeds, observed.Peers
	}
	if row.SeedObligation != nil {
		obligation := *row.SeedObligation
		left := seeding.Remain(obligation, observed.Ratio, observed.SeedingSeconds)
		body["obligation"] = obligation
		body["obligationMet"] = seeding.Met(obligation, observed.Ratio, observed.SeedingSeconds)
		body["remainingRatio"], body["remainingSeconds"] = left.Ratio, left.Seconds
	}
	return body
}
