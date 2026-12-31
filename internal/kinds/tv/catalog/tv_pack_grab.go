package catalog

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// ClaimTVPackGrab records a season pack grab as a Download in the same
// writer transaction as validation (D30). The Download's targets are the
// offer's gain episodes, one per slot (EVL-090); covered episodes that gain
// nothing are neither targets nor claims and stay only in the offer
// snapshot. Single and pack grabs both check the slots' InFlight targets
// under Store.Transact's writer lock. This method requires the caller's
// freshly revalidated offer. An interactive grab passes its season search
// job, that job's creation time and the requester; an automatic grab
// (EVL-093) passes none of them. The returned Download has its TVPack and
// targets loaded.
func ClaimTVPackGrab(ctx context.Context, tx *store.Tx, searchJobID int64, searchCreatedAt time.Time, requester string, release model.Release, replacing ...int64) (*ent.Download, error) {
	return claimTVPackGrab(ctx, tx, searchJobID, searchCreatedAt, requester, release, nil, replacing)
}

func ClaimTVTorrentPackGrab(ctx context.Context, tx *store.Tx, searchJobID int64, searchCreatedAt time.Time, requester string, release model.Release, torrent TVTorrentClaim, replacing ...int64) (*ent.Download, error) {
	if torrent.Target == "" {
		return nil, store.ErrTVReleaseInvalid
	}
	return claimTVPackGrab(ctx, tx, searchJobID, searchCreatedAt, requester, release, &torrent, replacing)
}

func claimTVPackGrab(ctx context.Context, tx *store.Tx, searchJobID int64, searchCreatedAt time.Time, requester string, release model.Release, torrent *TVTorrentClaim, replacing []int64) (*ent.Download, error) {
	indexerID, ok := downloadrow.TVReleaseIndexer(release)
	if torrent != nil {
		indexerID, ok = tvTorrentReleaseIndexer(release)
	}
	offer := release.TVPack
	automatic := searchJobID == 0 && searchCreatedAt.IsZero() && requester == ""
	interactive := searchJobID > 0 && !searchCreatedAt.IsZero() && requester != ""
	if !ok || offer == nil || len(offer.Targets) == 0 ||
		(!offer.FullSeason && len(offer.Targets) < 2) || automatic == interactive {
		return nil, store.ErrTVReleaseInvalid
	}
	prior, err := tx.Catalog.TVPackDownload.Query().Where(tvpackdownload.TitleSlotIDEQ(offer.TitleSlotID),
		tvpackdownload.HasDownloadWith(download.ReleaseIDEQ(release.ID))).WithDownload().All(ctx)
	if err != nil {
		return nil, err
	}
	for _, pack := range prior {
		old := pack.Edges.Download
		if old.Phase != download.PhaseAbandoned || old.Detail != downloads.DetailSuperseded {
			return nil, store.ErrTVReleaseUsed
		}
	}

	slotIDs, err := tvPackTargetIDs(ctx, tx, offer)
	if err != nil {
		return nil, err
	}
	gains := TVPackGainSlots(offer)
	// The slot locks serialize grabs of these slots before the busy check.
	if err := downloadrow.LockItemSlots(ctx, tx.Catalog, slotIDs...); err != nil {
		return nil, err
	}
	covered, err := tx.Catalog.CatalogFileLink.Query().Where(catalogfilelink.ItemSlotIDIn(gains...),
		catalogfilelink.HasFileWith(catalogfile.StateEQ(catalogfile.StatePresent))).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, target := range offer.Targets {
		if !target.Gain {
			continue
		}
		var ids []int64
		for _, link := range covered {
			if link.ItemSlotID == target.ItemSlotID {
				ids = append(ids, link.FileID)
			}
		}
		slices.Sort(ids)
		if !slices.Equal(ids, target.Replaces) {
			return nil, ErrTVPackFilesChanged
		}
	}
	query := tx.Catalog.DownloadTarget.Query().Where(downloadrow.InFlightTargets(gains...))
	if len(replacing) != 0 {
		query.Where(downloadtarget.IDNotIn(replacing...))
	}
	busy, err := query.Exist(ctx)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, store.ErrTVSlotBusy
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	create := tx.Catalog.Download.Create().SetID(id.String()).SetReleaseID(release.ID).SetIndexerID(indexerID).
		SetReleaseTitle(release.Title).SetNzbURL(release.NZBURL).SetReleaseMetadata(release.Metadata).SetDetail("")
	if release.SizeBytes > 0 {
		create.SetReleaseSizeBytes(release.SizeBytes)
	}
	if torrent != nil {
		create.SetTorrentTarget(torrent.Target).SetSeedObligation(&torrent.Obligation).SetNillablePrivate(torrent.Private)
	}
	row, err := create.Save(ctx)
	if err != nil {
		return nil, err
	}
	reservationKey := release.ID
	if len(prior) > 0 {
		reservationKey += "@" + row.ID
	}
	offer.Metadata = release.Metadata
	pack := tx.Catalog.TVPackDownload.Create().SetDownloadID(row.ID).SetTitleSlotID(offer.TitleSlotID).SetSeasonID(offer.SeasonID).
		SetRootFolderID(offer.RootID).SetPlacementPath(offer.Path).SetReleaseID(reservationKey).SetFullSeason(offer.FullSeason).
		SetOfferSnapshot(offer)
	if interactive {
		pack.SetSearchJobID(searchJobID).SetSearchCreatedAt(searchCreatedAt).SetRequesterID(requester)
	}
	if err := pack.Exec(ctx); err != nil {
		return nil, err
	}
	if _, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, row.ID, gains...); err != nil {
		return nil, err
	}
	return downloadrow.ReadTVPack(ctx, tx.Catalog, row.ID)
}

var ErrTVPackFilesChanged = errors.New("The files this pack would replace have changed.")

// TVPackGainSlots returns the ItemSlots of an offer's gain episodes in
// offer order: a pack Download's targets (D30).
func TVPackGainSlots(offer *model.TVPackOffer) []int64 {
	var ids []int64
	for _, target := range offer.Targets {
		if target.Gain {
			ids = append(ids, target.ItemSlotID)
		}
	}
	return ids
}

// The store also guards the shape of the footprint supplied by the evaluator.
// A malformed target cannot reserve a slot in another placement or season.
func tvPackTargetIDs(ctx context.Context, tx *store.Tx, offer *model.TVPackOffer) ([]int64, error) {
	bySlot := make(map[int64]int, len(offer.Targets))
	episodeSeen := make(map[int]bool, len(offer.Targets))
	slotIDs := make([]int64, 0, len(offer.Targets))
	hasGain := false
	for _, target := range offer.Targets {
		if target.ItemSlotID <= 0 || target.Episode <= 0 || bySlot[target.ItemSlotID] > 0 ||
			episodeSeen[target.Episode] || !offer.FullSeason && !offer.DroppedAtGrab && !target.Gain {
			return nil, store.ErrTVReleaseInvalid
		}
		bySlot[target.ItemSlotID] = target.Episode
		episodeSeen[target.Episode] = true
		slotIDs = append(slotIDs, target.ItemSlotID)
		hasGain = hasGain || target.Gain
	}
	if !hasGain {
		return nil, store.ErrTVReleaseInvalid
	}
	slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDIn(slotIDs...), itemslot.MonitoredEQ(true), itemslot.SearchHoldEQ(false),
		itemslot.HasTitleSlotWith(titleslot.IDEQ(offer.TitleSlotID), titleslot.MonitoredEQ(true),
			titleslot.RootFolderIDEQ(offer.RootID), titleslot.PathEQ(offer.Path))).
		WithItem(func(q *ent.ItemQuery) { q.WithEpisodeInfo() }).All(ctx)
	if err != nil {
		return nil, err
	}
	if len(slots) != len(slotIDs) {
		return nil, store.ErrTVSlotNotEligible
	}
	for _, slot := range slots {
		info := slot.Edges.Item.Edges.EpisodeInfo
		if info == nil || info.SeasonID != offer.SeasonID || info.EpisodeNumber != bySlot[slot.ID] {
			return nil, store.ErrTVSlotNotEligible
		}
	}
	return slotIDs, nil
}

var (
	ErrTVPackJobActive    = errors.New("active TV pack job")
	ErrTVPackVersionStale = errors.New("stale TV pack version")
)

// RetryTVPackJob runs under Transact's writer lock. Both lanes must be idle.
// Bumping the Download's version through the compare-and-swap write also
// fences a superseded worker without changing its phase, intent, client
// identity, targets or placement journal (DLD-043).
func RetryTVPackJob(ctx context.Context, db *store.Store, tx *store.Tx, row *ent.Download, args river.JobArgs, kinds ...string) (*rivertype.JobRow, error) {
	jobs, err := db.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(kinds...).First(1).
		Where(`args ->> 'grabId' = @id AND finalized_at IS NULL`, river.NamedArgs{"id": row.ID}))
	if err != nil {
		return nil, err
	}
	if len(jobs.Jobs) != 0 {
		return nil, ErrTVPackJobActive
	}
	if row.TorrentTarget != "" {
		jobs, err := db.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(workflow.Args{}.Kind()).First(1).
			Where(`args ->> 'target' = @id AND args ->> 'action' IN (@submit, @observe) AND finalized_at IS NULL`,
				river.NamedArgs{"id": row.ID, "submit": workflow.TVSubmitAction, "observe": workflow.TVObserveAction}))
		if err != nil {
			return nil, err
		}
		if len(jobs.Jobs) != 0 {
			return nil, ErrTVPackJobActive
		}
	}
	_, err = downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase, nil)
	if errors.Is(err, downloadrow.ErrDownloadMoved) {
		return nil, ErrTVPackVersionStale
	}
	if err != nil {
		return nil, err
	}
	inserted, err := db.Queue.InsertTx(ctx, tx.SQL, args, nil)
	if err != nil {
		return nil, err
	}
	if inserted.UniqueSkippedAsDuplicate {
		return nil, ErrTVPackJobActive
	}
	return inserted.Job, nil
}
