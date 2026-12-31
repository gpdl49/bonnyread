package downloads

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/pathmap"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const (
	retentionGoalMet       = "seed_goal_met"
	retentionUnregistered  = "tracker_unregistered"
	retentionKeptCrossSeed = "data_kept_cross_seed"
)

func seedDefaults(settings *ent.TorrentClient) seeding.Defaults {
	if settings == nil {
		return seeding.Defaults{Mode: model.SeedRatioOrTime, MinRatio: 1, MinSeconds: 259200}
	}
	return seeding.Defaults{Mode: string(settings.SeedMode), MinRatio: settings.SeedRatio, MinSeconds: settings.SeedSeconds}
}

// captureSeedObligation is the grab-time capture of DLD-011.
func CaptureSeedObligation(policy *model.SeedPolicy, settings *ent.TorrentClient) model.SeedObligation {
	return seeding.Capture(policy, seedDefaults(settings))
}

func seedPoll(settings *ent.TorrentClient) time.Duration {
	if settings == nil || settings.SeedPollSeconds <= 0 {
		return 5 * time.Minute
	}
	return time.Duration(settings.SeedPollSeconds) * time.Second
}

func (work *SeedingAttempt) Run(ctx context.Context) error {
	row, err := work.store.Catalog.Download.Get(ctx, work.target)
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
	pack, err := work.store.Catalog.TVPackDownload.Query().Where(tvpackdownload.DownloadIDEQ(row.ID)).Exist(ctx)
	if err != nil {
		return err
	}
	settings, err := torrenttransport.ReadSettings(ctx, work.store.Catalog)
	if err != nil {
		return err
	}
	poll := seedPoll(settings)
	if pack {
		pending, err := work.store.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID),
			downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).Exist(ctx)
		if err != nil {
			return err
		}
		if pending {
			return work.complete(ctx, func(tx *store.Tx) error { return work.enqueueSeed(ctx, tx, row, poll) })
		}
	}
	connection, err := work.connection(ctx)
	if err != nil {
		return err
	}
	if connection == nil || connection.Target != row.TorrentTarget ||
		(work.queuedTarget != "" && work.queuedTarget != row.TorrentTarget) {
		return work.recordBlockedSeeding(ctx, row)
	}
	if verified, err := work.verifySeedTarget(ctx, row); !verified {
		return err
	}
	polled := time.Now()
	found, err := connection.Adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs, Ref: dlclient.ClientRef(row.ClientID), Marker: row.ID})
	series.DownloadClientPolled(torrentClientLabel(settings), time.Since(polled), err)
	if err != nil || !found.OK || !found.Complete {
		work.snapshots.mu.Lock()
		work.snapshots.markUnusable(torrenttransport.MovieClientID, true, work.clock())
		work.snapshots.mu.Unlock()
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
				payload = filepath.Join(work.downloadDir, row.SourcePath)
			}
			_, statErr := os.Stat(payload)
			deleted := *row.Removal == download.RemovalRemoveData && errors.Is(statErr, os.ErrNotExist)
			return work.recordRemoval(ctx, row, deleted, RemovalDetail(deleted))
		}
		// One missing listing is not a vanish: the item may be moving or the
		// client restarting. The absence counts toward DLD-039 and the next
		// check comes sooner.
		return work.recordSeedAbsence(ctx, row, min(poll, time.Minute))
	}
	private := MergePrivate(row.Private, match.Private)
	obligation := CaptureSeedObligation(nil, settings)
	if row.SeedObligation != nil {
		obligation = *row.SeedObligation
	}
	observed := ObservationOf(*match)
	now := work.clock().UTC()
	packCanRemove := !pack || seeding.Met(obligation, match.Ratio, observed.SeedingSeconds)
	// An explicit remove, or the default disposition of a user's fail on
	// a known public torrent, uses the same removal path as a single torrent.
	userRemoval := row.Detail == DetailUserRemoved || (row.Detail == DetailUserFailed && KnownPublic(private))
	if row.Removal != nil && (packCanRemove || userRemoval) {
		if !pack && row.Detail == DetailSuperseded && !KnownPublic(private) {
			return work.updateSeeding(ctx, row, func(update *ent.DownloadUpdateOne) {
				update.ClearRemoval().SetNillablePrivate(private)
			}, 0)
		}
		return work.removeTorrent(ctx, row, connection, settings, *match, pack || removalNeedsNetworkHealth(row))
	}
	caps := connection.Adapter.Caps()
	policyPrivate := private
	if row.Detail == DetailSuperseded && policyPrivate == nil {
		assumePrivate := true
		policyPrivate = &assumePrivate
	}
	rule, err := work.seedingRuleFor(ctx, row, policyPrivate, settings)
	if err != nil {
		return err
	}
	links, err := downloadLinksOf(ctx, work.store.Catalog, row.ID)
	if err != nil {
		return err
	}
	unlinked := links.unlinked(rule.UnlinkedMode)
	// Unregistered time voids the obligation (DLD-101). No-seeders is never
	// evaluated while seeding.
	subject := TorrentPolicySubject(connection.Adapter, "")
	_, eligible := seedingUnregisteredTime(row, *match, caps, now, poll, policy.Health{})
	state := seeding.State{Obligation: obligation, Private: policyPrivate != nil && *policyPrivate, Ratio: match.Ratio,
		SeedingSeconds: int64(match.SeedingTime / time.Second), InactiveSeconds: -1, UnregisteredSeconds: eligible,
		Seeders: -1, Unlinked: unlinked}
	if caps.LastActivity && !match.LastActivity.IsZero() {
		state.InactiveSeconds = int64(max(now.Sub(match.LastActivity), 0) / time.Second)
	}
	if caps.SwarmCounts {
		state.Seeders = match.Seeders
	}
	demand := health.NetworkCached
	if seeding.Evaluate(rule, state).Act {
		demand = health.NetworkAction
	} else if eligible > row.UnregisteredSeconds {
		demand = health.NetworkClock
	}
	if verified, err := work.verifySeedTarget(ctx, row); !verified {
		return err
	}
	healthState, _ := work.snapshots.policyHealth(ctx, now, row, subject, work.network, demand)
	if demand == health.NetworkAction {
		if verified, err := work.verifySeedTarget(ctx, row); !verified {
			return err
		}
	}
	unregistered, eligible := seedingUnregisteredTime(row, *match, caps, now, poll, healthState)
	state.UnregisteredSeconds = eligible
	verdict := seeding.Evaluate(rule, state)
	if !packCanRemove {
		verdict = seeding.Verdict{}
	}
	if healthState.Degraded() {
		verdict = seeding.Verdict{}
		poll = min(poll, health.NetworkRefresh)
	}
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
		} else if row.RetentionDetail == DetailClientTargetChanged {
			update.SetRetentionDetail(RetentionSeeding)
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
func (work *SeedingAttempt) seedingRuleFor(ctx context.Context, row *ent.Download, private *bool, settings *ent.TorrentClient) (seeding.Rule, error) {
	action := seeding.ActionRemove
	if settings != nil && settings.Removal == torrentclient.RemovalRemoveData {
		action = seeding.ActionRemoveData
	}
	fallback := seeding.Default(action)
	fallback.UnregisteredAfter = SeedUnregisteredAfter
	if row.Detail == model.DownloadTitleRemoved {
		fallback.WhenUnlinked = seeding.WhenUnlinkedRemoveAfterObligation
		return fallback, nil
	}
	rules, err := LoadSeedingRules(ctx, work.store.Catalog)
	if err != nil || len(rules) == 0 {
		return fallback, err
	}
	movie, err := work.store.Catalog.Download.Query().Where(download.IDEQ(row.ID), downloadrow.NotTVDownload()).Exist(ctx)
	if err != nil {
		return fallback, err
	}
	subject := seeding.Subject{Private: private, MediaKind: "tv", ClientID: PolicyClientTorrent, Phase: string(row.Phase)}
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
	inPlace           bool
}

func downloadLinksOf(ctx context.Context, client *ent.Client, id string) (downloadLinks, error) {
	files, err := client.CatalogFile.Query().Where(catalogfile.DownloadIDEQ(id), catalogfile.StateEQ(catalogfile.StatePresent)).All(ctx)
	if err != nil {
		return downloadLinks{}, err
	}
	links := downloadLinks{library: len(files)}
	for _, file := range files {
		if file.Transfer == nil {
			continue
		}
		switch *file.Transfer {
		case catalogfile.TransferHardlink, catalogfile.TransferReflink:
			links.hardlink++
		case catalogfile.TransferInPlace:
			links.inPlace = true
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
func (work *SeedingAttempt) stopSeeding(ctx context.Context, row *ent.Download, connection *torrenttransport.Connection, verdict seeding.Verdict, observed *model.TorrentObservation, now time.Time) error {
	if err := VerifyTorrentTarget(ctx, work.store.Catalog, row.TorrentTarget); err != nil {
		if errors.Is(err, ErrClientTargetChanged) {
			return work.recordBlockedSeeding(ctx, row)
		}
		return err
	}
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
var SeedUnregisteredAfter int64 = 3600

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
func (work *SeedingAttempt) updateSeeding(ctx context.Context, row *ent.Download, change func(*ent.DownloadUpdateOne), next time.Duration) error {
	return work.complete(ctx, func(tx *store.Tx) error {
		update := tx.Catalog.Download.UpdateOneID(row.ID).Where(download.VersionEQ(row.Version)).AddVersion(1)
		change(update)
		if err := update.Exec(ctx); err != nil {
			return err
		}
		if err := work.publish(ctx, tx, row.ID, row.Version+1); err != nil {
			return err
		}
		if next < 0 {
			return nil
		}
		return work.enqueueSeed(ctx, tx, row, next)
	})
}

func (work *SeedingAttempt) recordBlockedSeeding(ctx context.Context, row *ent.Download) error {
	return work.complete(ctx, func(tx *store.Tx) error {
		if row.RetentionDetail == DetailClientTargetChanged {
			return nil
		}
		if err := tx.Catalog.Download.UpdateOneID(row.ID).Where(download.VersionEQ(row.Version)).
			SetRetentionDetail(DetailClientTargetChanged).AddVersion(1).Exec(ctx); err != nil {
			return err
		}
		if err := RecordClientTargetBlocked(ctx, tx, row.ID, "seeding"); err != nil {
			return err
		}
		return work.publish(ctx, tx, row.ID, row.Version+1)
	})
}

// verifySeedTarget records a routing mismatch before health checks or client
// calls. A blocked attempt can complete successfully, so callers must check
// the verdict even when err is nil.
func (work *SeedingAttempt) verifySeedTarget(ctx context.Context, row *ent.Download) (bool, error) {
	err := VerifyTorrentTarget(ctx, work.store.Catalog, row.TorrentTarget)
	if errors.Is(err, ErrClientTargetChanged) {
		return false, work.recordBlockedSeeding(ctx, row)
	}
	return err == nil, err
}

// recordSeedAbsence records that the client's listing lacked a seeding
// Download (DLD-039). Once the store reports it vanished, the manager stops;
// otherwise it checks again after next. A concurrent writer moved the row
// when the CAS misses, so the check reruns at once with a fresh read.
func (work *SeedingAttempt) recordSeedAbsence(ctx context.Context, row *ent.Download, next time.Duration) error {
	return work.complete(ctx, func(tx *store.Tx) error {
		vanished, err := repo.RecordDownloadAbsence(ctx, tx, row.ID, row.Version, work.clock())
		switch {
		case errors.Is(err, downloadrow.ErrDownloadMoved):
			return work.enqueueSeed(ctx, tx, row, 0)
		case err != nil:
			return err
		case vanished:
			if row.Detail == model.DownloadTitleRemoved {
				if err := tx.Catalog.Download.DeleteOneID(row.ID).Exec(ctx); err != nil {
					return err
				}
			}
			return work.publish(ctx, tx, row.ID, row.Version+1)
		}
		return work.enqueueSeed(ctx, tx, row, next)
	})
}

// removeTorrent applies the pending removal. Data is deleted only when the
// payload is inside this Download's own save path; remove_data is demoted
// to remove (DLD-100) while a library file shares the data (unless the
// client policy allows it), and while another torrent in the client lists an
// overlapping content path (cross-seed).
func (work *SeedingAttempt) removeTorrent(ctx context.Context, row *ent.Download, connection *torrenttransport.Connection, settings *ent.TorrentClient, observed dlclient.Observation, requireHealthy bool) error {
	deleteData := *row.Removal == download.RemovalRemoveData
	detail := RemovalDetail(deleteData)
	if deleteData {
		savePath := connection.Adapter.SavePath(row.ID)
		content := filepath.Clean(observed.OutputPath)
		linked, err := work.libraryShares(ctx, row)
		if err != nil {
			return err
		}
		links, err := downloadLinksOf(ctx, work.store.Catalog, row.ID)
		if err != nil {
			return err
		}
		if verified, err := work.verifySeedTarget(ctx, row); !verified {
			return err
		}
		CrossSeeded, err := CrossSeeded(ctx, connection.Adapter, row.ClientID, content)
		if err != nil {
			// Without a complete listing the overlap is unknown: retry.
			poll := seedPoll(settings)
			return work.complete(ctx, func(tx *store.Tx) error { return work.enqueueSeed(ctx, tx, row, min(poll, time.Minute)) })
		}
		detached := row.Detail == model.DownloadTitleRemoved
		switch {
		case !filepath.IsAbs(content) || !pathmap.Within(savePath, content) || work.overlapsLibrary(ctx, savePath):
			deleteData, detail = false, RetentionKeptOutside
		case detached && links.inPlace:
			// An in-place catalogue file still names the payload itself,
			// including when removing its Title left it unmapped.
			deleteData, detail = false, RetentionKeptLinked
		case !detached && (linked || links.hardlink > 0) && (settings == nil || !settings.RemoveLinkedData):
			deleteData, detail = false, RetentionKeptLinked
		case CrossSeeded:
			deleteData, detail = false, retentionKeptCrossSeed
		}
	}
	if verified, err := work.verifySeedTarget(ctx, row); !verified {
		return err
	}
	if requireHealthy {
		subject := TorrentPolicySubject(connection.Adapter, "")
		status, _ := work.snapshots.policyHealth(ctx, work.clock().UTC(), row, subject, work.network, health.NetworkAction)
		if verified, err := work.verifySeedTarget(ctx, row); !verified {
			return err
		}
		if status.Degraded() {
			next := min(seedPoll(settings), health.NetworkRefresh)
			if row.RetentionDetail == DetailClientTargetChanged {
				return work.updateSeeding(ctx, row, func(update *ent.DownloadUpdateOne) {
					update.SetRetentionDetail(RetentionSeeding)
				}, next)
			}
			return work.complete(ctx, func(tx *store.Tx) error { return work.enqueueSeed(ctx, tx, row, next) })
		}
	}
	if err := connection.Adapter.Remove(ctx, dlclient.ClientRef(row.ClientID), deleteData); err != nil {
		settingsPoll := seedPoll(settings)
		return work.complete(ctx, func(tx *store.Tx) error { return work.enqueueSeed(ctx, tx, row, min(settingsPoll, time.Minute)) })
	}
	return work.recordRemoval(ctx, row, deleteData, detail)
}

func removalNeedsNetworkHealth(row *ent.Download) bool {
	if row.Detail == DetailSuperseded && KnownPublic(row.Private) {
		return false
	}
	switch row.RetentionDetail {
	case retentionGoalMet, retentionUnregistered:
		return true
	case DetailClientTargetChanged, RetentionSeeding:
		// A target change can replace the original policy detail. Keep
		// checking a pending removal unless the user explicitly ordered it.
		return row.Detail != DetailUserRemoved && row.Detail != DetailUserFailed
	default:
		return false
	}
}

// crossSeeded reports whether another torrent in the client, listed with
// ListScope=All, has a content path overlapping content (DLD-100).
func CrossSeeded(ctx context.Context, adapter dlclient.TorrentAdapter, own, content string) (bool, error) {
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
		if other == content || pathmap.Within(content, other) || pathmap.Within(other, content) {
			return true, nil
		}
	}
	return false, nil
}

func (work *SeedingAttempt) recordRemoval(ctx context.Context, row *ent.Download, deleteData bool, detail string) error {
	if row.Detail == model.DownloadTitleRemoved {
		return work.complete(ctx, func(tx *store.Tx) error {
			if err := tx.Catalog.Download.DeleteOneID(row.ID).Where(download.VersionEQ(row.Version)).Exec(ctx); err != nil {
				return err
			}
			return work.publish(ctx, tx, row.ID, row.Version+1)
		})
	}
	return work.updateSeeding(ctx, row, func(update *ent.DownloadUpdateOne) {
		update.SetRetention(download.RetentionRemoved).SetDataDeleted(deleteData).SetRetentionDetail(detail)
	}, -1)
}

func RegisterSeeding(db *store.Store, enqueue func(context.Context, *store.Tx, *ent.Download, time.Duration) error, register func(string, time.Duration, func(context.Context) (housekeeping.Result, error)) error) error {
	return register("downloads.torrent_seeding", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		err := db.Transact(ctx, func(tx *store.Tx) error {
			rows, err := tx.Catalog.Download.Query().Where(download.RetentionEQ(download.RetentionSeeding),
				download.PhaseIn(downloadrow.DownloadTerminalPhases...)).All(ctx)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if err := enqueue(ctx, tx, row, 0); err != nil {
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
func TorrentBody(row *ent.Download, policies []policy.Policy) map[string]any {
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
		d, completion := PolicyDownload(row, PolicySubject{Caps: dlclient.Caps{Protocol: dlclient.Torrent, Progress: true}}, nil)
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
