package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"context"
	"fmt"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// QueueTVSearch records a queued search for an eligible slot. The caller
// enqueues its job in this Tx, with the search ID as the target.
func QueueTVSearch(ctx context.Context, tx *store.Tx, itemSlotID int64) (*ent.TVSearch, error) {
	if err := checkTVSlotAcquirable(ctx, tx, itemSlotID); err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	return tx.Catalog.TVSearch.Create().SetID(id.String()).SetItemSlotID(itemSlotID).Save(ctx)
}

// FinishTVSearch moves a queued search to succeeded or failed. Repeating the
// recorded result changes nothing.
func FinishTVSearch(ctx context.Context, tx *store.Tx, id string, result tvsearch.State) error {
	if result != tvsearch.StateSucceeded && result != tvsearch.StateFailed {
		return fmt.Errorf("invalid TV search result %q", result)
	}
	changed, err := tx.Catalog.TVSearch.Update().Where(tvsearch.IDEQ(id), tvsearch.StateEQ(tvsearch.StateQueued)).
		SetState(result).Save(ctx)
	if err != nil || changed == 1 {
		return err
	}
	row, err := tx.Catalog.TVSearch.Get(ctx, id)
	if err != nil {
		return err
	}
	if row.State != result {
		return store.ErrTVSearchFinished
	}
	return nil
}

// ClaimTVGrab selects a release for an eligible slot and reports whether it
// created the download. Repeating the active selection returns its row, even
// if the slot has since become ineligible. The caller evaluates the release,
// and its NZB URL must not contain the indexer's API key.
func ClaimTVGrab(ctx context.Context, tx *store.Tx, itemSlotID int64, release model.Release, replacing ...int64) (*ent.Download, bool, error) {
	return claimTVGrab(ctx, tx, itemSlotID, release, nil, replacing)
}

// TVTorrentClaim is the torrent part of a TV grab: the selected client's
// target identity and the seed obligation captured at grab (DLD-011).
type TVTorrentClaim struct {
	Target     string
	Obligation model.SeedObligation
	Private    *bool
}

// ClaimTVTorrentGrab is ClaimTVGrab for a managed torrent release. The new
// Download records the client target and seed obligation with its target.
func ClaimTVTorrentGrab(ctx context.Context, tx *store.Tx, itemSlotID int64, release model.Release, torrent TVTorrentClaim, replacing ...int64) (*ent.Download, bool, error) {
	if release.Protocol != model.ProtocolTorrent || torrent.Target == "" {
		return nil, false, store.ErrTVReleaseInvalid
	}
	return claimTVGrab(ctx, tx, itemSlotID, release, &torrent, replacing)
}

func claimTVGrab(ctx context.Context, tx *store.Tx, itemSlotID int64, release model.Release, torrent *TVTorrentClaim, replacing []int64) (*ent.Download, bool, error) {
	indexerID, ok := downloadrow.TVReleaseIndexer(release)
	if torrent != nil {
		indexerID, ok = tvTorrentReleaseIndexer(release)
	}
	if !ok {
		return nil, false, store.ErrTVReleaseInvalid
	}
	// A season pack of the same release is not this grab's Download (D30).
	prior, err := tx.Catalog.Download.Query().Where(download.ReleaseIDEQ(release.ID), downloadrow.NotTVPack(),
		download.HasTargetsWith(downloadtarget.ItemSlotIDEQ(itemSlotID), downloadtarget.OutcomeNEQ(downloadtarget.OutcomeSuperseded))).First(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, false, err
	}
	if prior != nil {
		if downloadrow.DownloadTerminal(prior.Phase) {
			return nil, false, store.ErrTVReleaseUsed
		}
		if err := store.CheckTVDownloadResumable(prior); err != nil {
			return nil, false, err
		}
		return prior, false, nil
	}
	if err := reserveTVSlot(ctx, tx, itemSlotID, replacing); err != nil {
		return nil, false, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, false, err
	}
	create := tx.Catalog.Download.Create().SetID(id.String()).
		SetReleaseID(release.ID).SetIndexerID(indexerID).SetReleaseTitle(release.Title).SetNzbURL(release.NZBURL).SetReleaseMetadata(release.Metadata)
	if release.SizeBytes > 0 {
		create.SetReleaseSizeBytes(release.SizeBytes)
	}
	if torrent != nil {
		obligation := torrent.Obligation
		create.SetTorrentTarget(torrent.Target).SetSeedObligation(&obligation)
		create.SetNillablePrivate(torrent.Private)
	}
	row, err := create.Save(ctx)
	if err != nil {
		return nil, false, err
	}
	if _, err := downloadrow.AddDownloadTargets(ctx, tx.Catalog, row.ID, itemSlotID); err != nil {
		return nil, false, err
	}
	return row, true, nil
}

// reserveTVSlot checks that a slot may take a new grab and locks it: the
// slot lock serializes grabs of the slot before the busy check.
func reserveTVSlot(ctx context.Context, tx *store.Tx, itemSlotID int64, replacing []int64) error {
	if err := checkTVSlotAcquirable(ctx, tx, itemSlotID); err != nil {
		return err
	}
	if err := downloadrow.LockItemSlots(ctx, tx.Catalog, itemSlotID); err != nil {
		return err
	}
	query := tx.Catalog.DownloadTarget.Query().Where(downloadrow.InFlightTargets(itemSlotID))
	if len(replacing) != 0 {
		query.Where(downloadtarget.IDNotIn(replacing...))
	}
	busy, err := query.Exist(ctx)
	if err != nil {
		return err
	}
	if busy {
		return store.ErrTVSlotBusy
	}
	return nil
}

// AttachTVGrab applies the existing-Download attach rule (EVL-091) to a TV
// grab of releaseID for the ItemSlot. When a Download of the same release
// for the same Title is still submitting, downloading or extracting and does
// not target the slot yet, the slot becomes a pending target of that
// Download, which is returned. It returns nil when there is nothing to
// attach to; the caller then claims a new grab with ClaimTVGrab. The slot
// must be acquirable and free, as for a new grab.
func AttachTVGrab(ctx context.Context, tx *store.Tx, itemSlotID int64, releaseID string, replacing ...int64) (*ent.Download, error) {
	targeted, err := tx.Catalog.Download.Query().Where(download.ReleaseIDEQ(releaseID),
		download.HasTargetsWith(downloadtarget.ItemSlotIDEQ(itemSlotID), downloadtarget.OutcomeNEQ(downloadtarget.OutcomeSuperseded))).Exist(ctx)
	if err != nil || targeted {
		return nil, err
	}
	// An episode grab never joins a season pack, whose targets are fixed
	// by its offer (D30).
	open, err := tx.Catalog.Download.Query().Where(download.ReleaseIDEQ(releaseID), downloadrow.NotTVPack(), download.PhaseIn(downloadrow.DownloadAttachPhases...)).Exist(ctx)
	if err != nil || !open {
		return nil, err
	}
	if err := reserveTVSlot(ctx, tx, itemSlotID, replacing); err != nil {
		return nil, err
	}
	row, added, err := downloadrow.AttachDownloadTargets(ctx, tx.Catalog, releaseID, itemSlotID)
	if err != nil || len(added) == 0 {
		return nil, err
	}
	return row, nil
}

// tvTorrentReleaseIndexer is tvReleaseIndexer for a managed torrent release.
func tvTorrentReleaseIndexer(release model.Release) (string, bool) {
	raw, managed := strings.CutPrefix(release.ID, "managed:")
	indexerID, key, _ := strings.Cut(raw, ":")
	return indexerID, managed && release.Protocol == model.ProtocolTorrent && indexerID != "" && key != "" &&
		release.Title != "" && release.NZBURL != ""
}

// checkTVSlotAcquirable applies the wanted-episode rules except the air time,
// which the caller checks against its own clock, and requires a usable
// destination. The caller evaluates coverage and the current profile.
func checkTVSlotAcquirable(ctx context.Context, tx *store.Tx, id int64) error {
	slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(id)).
		WithItem(func(query *ent.ItemQuery) { query.WithEpisodeInfo() }).
		WithTitleSlot(func(query *ent.TitleSlotQuery) { query.WithTitle() }).Only(ctx)
	if err != nil {
		return err
	}
	episode, placement := slot.Edges.Item, slot.Edges.TitleSlot
	info, series := episode.Edges.EpisodeInfo, placement.Edges.Title
	if episode.Kind != item.KindEpisode || info == nil || episode.CatalogState != item.CatalogStateComplete ||
		series.MediaKind != title.MediaKindTv || !slot.Monitored || !placement.Monitored {
		return store.ErrTVSlotNotEligible
	}
	if slot.Coverage == itemslot.CoverageComplete {
		present, err := tx.Catalog.CatalogFileLink.Query().Where(catalogfilelink.ItemSlotIDEQ(id),
			catalogfilelink.HasFileWith(catalogfile.StateEQ(catalogfile.StatePresent))).Exist(ctx)
		if err != nil {
			return err
		}
		if !present {
			return store.ErrTVSlotNotEligible
		}
	}
	return ValidateTVMonitoringBindings(ctx, tx, model.TVMonitoringInput{RootFolderID: placement.RootFolderID,
		SlotDefinitionID: slot.SlotDefinitionID, QualityProfileID: placement.QualityProfileID, Path: placement.Path})
}
