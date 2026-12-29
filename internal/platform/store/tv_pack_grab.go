package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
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
func (tx *Tx) ClaimTVPackGrab(ctx context.Context, searchJobID int64, searchCreatedAt time.Time, requester string, release model.Release) (*ent.Download, error) {
	indexerID, ok := tvReleaseIndexer(release)
	offer := release.TVPack
	automatic := searchJobID == 0 && searchCreatedAt.IsZero() && requester == ""
	interactive := searchJobID > 0 && !searchCreatedAt.IsZero() && requester != ""
	if !ok || release.Protocol != model.ProtocolUsenet || offer == nil || len(offer.Targets) == 0 ||
		(!offer.FullSeason && len(offer.Targets) < 2) || automatic == interactive {
		return nil, ErrTVReleaseInvalid
	}
	prior, err := tx.Catalog.TVPackDownload.Query().Where(tvpackdownload.TitleSlotIDEQ(offer.TitleSlotID),
		tvpackdownload.ReleaseIDEQ(release.ID)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if prior {
		return nil, ErrTVReleaseUsed
	}

	slotIDs, err := tx.tvPackTargetIDs(ctx, offer)
	if err != nil {
		return nil, err
	}
	gains := TVPackGainSlots(offer)
	// The slot locks serialize grabs of these slots before the busy check.
	if err := tx.LockItemSlots(ctx, slotIDs...); err != nil {
		return nil, err
	}
	busy, err := tx.Catalog.DownloadTarget.Query().Where(InFlightTargets(gains...)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, ErrTVSlotBusy
	}

	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	create := tx.Catalog.Download.Create().SetID(id.String()).SetReleaseID(release.ID).SetIndexerID(indexerID).
		SetReleaseTitle(release.Title).SetNzbURL(release.NZBURL).SetDetail("")
	if release.SizeBytes > 0 {
		create.SetReleaseSizeBytes(release.SizeBytes)
	}
	row, err := create.Save(ctx)
	if err != nil {
		return nil, err
	}
	pack := tx.Catalog.TVPackDownload.Create().SetDownloadID(row.ID).SetTitleSlotID(offer.TitleSlotID).SetSeasonID(offer.SeasonID).
		SetRootFolderID(offer.RootID).SetPlacementPath(offer.Path).SetReleaseID(release.ID).SetFullSeason(offer.FullSeason).
		SetOfferSnapshot(offer)
	if interactive {
		pack.SetSearchJobID(searchJobID).SetSearchCreatedAt(searchCreatedAt).SetRequesterID(requester)
	}
	if err := pack.Exec(ctx); err != nil {
		return nil, err
	}
	if _, err := tx.AddDownloadTargets(ctx, row.ID, gains...); err != nil {
		return nil, err
	}
	return ReadTVPack(ctx, tx.Catalog, row.ID)
}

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

// ReadTVPack reads a season pack Download with its provenance and its
// targets in ItemSlot order. A Download that is not a pack is not found.
func ReadTVPack(ctx context.Context, client *ent.Client, id string) (*ent.Download, error) {
	return client.Download.Query().Where(download.IDEQ(id), download.HasTvPack()).WithTvPack().
		WithTargets(func(q *ent.DownloadTargetQuery) { q.Order(downloadtarget.ByItemSlotID()) }).Only(ctx)
}

// NotTVPack excludes season pack Downloads, which have their own submission
// and import workers.
func NotTVPack() predicate.Download { return download.Not(download.HasTvPack()) }

// The store also guards the shape of the footprint supplied by the evaluator.
// A malformed target cannot reserve a slot in another placement or season.
func (tx *Tx) tvPackTargetIDs(ctx context.Context, offer *model.TVPackOffer) ([]int64, error) {
	bySlot := make(map[int64]int, len(offer.Targets))
	episodeSeen := make(map[int]bool, len(offer.Targets))
	slotIDs := make([]int64, 0, len(offer.Targets))
	hasGain := false
	for _, target := range offer.Targets {
		if target.ItemSlotID <= 0 || target.Episode <= 0 || bySlot[target.ItemSlotID] > 0 ||
			episodeSeen[target.Episode] || !offer.FullSeason && !target.Gain {
			return nil, ErrTVReleaseInvalid
		}
		bySlot[target.ItemSlotID] = target.Episode
		episodeSeen[target.Episode] = true
		slotIDs = append(slotIDs, target.ItemSlotID)
		hasGain = hasGain || target.Gain
	}
	if !hasGain {
		return nil, ErrTVReleaseInvalid
	}
	slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDIn(slotIDs...), itemslot.MonitoredEQ(true),
		itemslot.HasTitleSlotWith(titleslot.IDEQ(offer.TitleSlotID), titleslot.MonitoredEQ(true),
			titleslot.RootFolderIDEQ(offer.RootID), titleslot.PathEQ(offer.Path))).
		WithItem(func(q *ent.ItemQuery) { q.WithEpisodeInfo() }).All(ctx)
	if err != nil {
		return nil, err
	}
	if len(slots) != len(slotIDs) {
		return nil, ErrTVSlotNotEligible
	}
	for _, slot := range slots {
		info := slot.Edges.Item.Edges.EpisodeInfo
		if info == nil || info.SeasonID != offer.SeasonID || info.EpisodeNumber != bySlot[slot.ID] {
			return nil, ErrTVSlotNotEligible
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
func (store *Store) RetryTVPackJob(ctx context.Context, tx *Tx, row *ent.Download, args river.JobArgs, kinds ...string) (*rivertype.JobRow, error) {
	jobs, err := store.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(kinds...).First(1).
		Where(`args ->> 'grabId' = @id AND finalized_at IS NULL`, river.NamedArgs{"id": row.ID}))
	if err != nil {
		return nil, err
	}
	if len(jobs.Jobs) != 0 {
		return nil, ErrTVPackJobActive
	}
	_, err = tx.ChangeDownload(ctx, row.ID, row.Version, row.Phase, row.Phase, nil)
	if errors.Is(err, ErrDownloadMoved) {
		return nil, ErrTVPackVersionStale
	}
	if err != nil {
		return nil, err
	}
	inserted, err := store.Queue.InsertTx(ctx, tx.SQL, args, nil)
	if err != nil {
		return nil, err
	}
	if inserted.UniqueSkippedAsDuplicate {
		return nil, ErrTVPackJobActive
	}
	return inserted.Job, nil
}
