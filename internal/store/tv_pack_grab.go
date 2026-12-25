package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvdownload"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrab"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrabtarget"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

// ClaimTVPackGrab reserves slots in the same writer transaction as validation.
// Single and pack claims both check the other table under Store.Transact's
// writer lock. This method requires the caller's freshly revalidated offer.
func (tx *Tx) ClaimTVPackGrab(ctx context.Context, searchJobID int64, searchCreatedAt time.Time, requester string, release model.Release) (*ent.TVPackGrab, error) {
	indexerID, ok := tvReleaseIndexer(release)
	offer := release.TVPack
	if !ok || release.Protocol != model.ProtocolUsenet || offer == nil || len(offer.Targets) == 0 ||
		(!offer.FullSeason && len(offer.Targets) < 2) {
		return nil, ErrTVReleaseInvalid
	}
	prior, err := tx.Catalog.TVPackGrab.Query().Where(tvpackgrab.TitleSlotIDEQ(offer.TitleSlotID),
		tvpackgrab.ReleaseIDEQ(release.ID)).Exist(ctx)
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
	busy, err := tx.Catalog.TVDownload.Query().Where(tvdownload.ActiveItemSlotIDIn(slotIDs...)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, ErrTVSlotBusy
	}
	busy, err = tx.Catalog.TVPackGrabTarget.Query().Where(tvpackgrabtarget.ItemSlotIDIn(slotIDs...)).Exist(ctx)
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
	row, err := tx.Catalog.TVPackGrab.Create().SetID(id.String()).SetSearchJobID(searchJobID).SetSearchCreatedAt(searchCreatedAt).SetRequesterID(requester).
		SetTitleSlotID(offer.TitleSlotID).SetSeasonID(offer.SeasonID).SetRootFolderID(offer.RootID).SetPlacementPath(offer.Path).
		SetReleaseID(release.ID).SetIndexerID(indexerID).SetReleaseTitle(release.Title).SetReleaseSizeBytes(max(release.SizeBytes, 0)).
		SetNzbURL(release.NZBURL).SetFullSeason(offer.FullSeason).SetOfferSnapshot(offer).Save(ctx)
	if err != nil {
		return nil, err
	}
	creates := make([]*ent.TVPackGrabTargetCreate, 0, len(offer.Targets))
	for _, target := range offer.Targets {
		creates = append(creates, tx.Catalog.TVPackGrabTarget.Create().SetGrabID(row.ID).
			SetItemSlotID(target.ItemSlotID).SetEpisode(target.Episode).SetGain(target.Gain))
	}
	row.Edges.Targets, err = tx.Catalog.TVPackGrabTarget.CreateBulk(creates...).Save(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Catalog.ItemSlot.Update().Where(itemslot.IDIn(slotIDs...)).AddVersion(1).Save(ctx); err != nil {
		return nil, err
	}
	return row, nil
}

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
// Bumping the reservation version also fences a superseded worker without
// changing its phase, intent, client identity, claims or placement journal.
func (store *Store) RetryTVPackJob(ctx context.Context, tx *Tx, row *ent.TVPackGrab, args river.JobArgs, kinds ...string) (*rivertype.JobRow, error) {
	jobs, err := store.Queue.JobListTx(ctx, tx.SQL, river.NewJobListParams().Kinds(kinds...).First(1).
		Where(`args ->> 'grabId' = @id AND finalized_at IS NULL`, river.NamedArgs{"id": row.ID}))
	if err != nil {
		return nil, err
	}
	if len(jobs.Jobs) != 0 {
		return nil, ErrTVPackJobActive
	}
	err = tx.Catalog.TVPackGrab.UpdateOneID(row.ID).Where(tvpackgrab.VersionEQ(row.Version)).AddVersion(1).Exec(ctx)
	if ent.IsNotFound(err) {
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
