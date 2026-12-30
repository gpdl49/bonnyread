package downloadrow

import (
	"context"
	"errors"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// A Download feeds one or more (Item, slot) targets and has no slot of its
// own (D20, DLD-047). These helpers keep the target columns consistent and
// define the in-flight incumbent once (EVL-061).

// ErrDownloadTargetsMissing reports a Download without targets where one is
// required.
var ErrDownloadTargetsMissing = errors.New("the download has no targets")

// DownloadTerminalPhases are the phases after which a Download feeds nothing.
var DownloadTerminalPhases = []download.Phase{download.PhaseImported, download.PhaseFailed, download.PhaseAbandoned}

// DownloadTerminal reports whether phase is terminal.
func DownloadTerminal(phase download.Phase) bool {
	return slices.Contains(DownloadTerminalPhases, phase)
}

// DownloadNonTerminal matches Downloads that can still feed their targets.
// import_blocked counts (EVL-061).
func DownloadNonTerminal() predicate.Download { return download.PhaseNotIn(DownloadTerminalPhases...) }

// InFlightTargets matches the InFlight incumbents of the ItemSlots: pending
// targets of non-terminal Downloads (EVL-061).
func InFlightTargets(itemSlotIDs ...int64) predicate.DownloadTarget {
	return downloadtarget.And(downloadtarget.ItemSlotIDIn(itemSlotIDs...), downloadtarget.OutcomeEQ(downloadtarget.OutcomePending),
		downloadtarget.HasDownloadWith(DownloadNonTerminal()))
}

// LockItemSlots bumps each ItemSlot version in slot-definition and item order.
// The writes also take row locks on PostgreSQL (EVL-093).
func LockItemSlots(ctx context.Context, catalog *ent.Client, ids ...int64) error {
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	if len(ids) < 2 {
		for _, id := range ids {
			return catalog.ItemSlot.UpdateOneID(id).AddVersion(1).Exec(ctx)
		}
		return nil
	}
	ordered, err := catalog.ItemSlot.Query().Where(itemslot.IDIn(ids...)).
		Order(itemslot.BySlotDefinitionID(), itemslot.ByItemID()).IDs(ctx)
	if err != nil {
		return err
	}
	if len(ordered) != len(ids) {
		return &ent.NotFoundError{}
	}
	for _, id := range ordered {
		if err := catalog.ItemSlot.UpdateOneID(id).AddVersion(1).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

// AddDownloadTargets records one pending target per ItemSlot for the
// Download. A slot it already targets is skipped.
func AddDownloadTargets(ctx context.Context, catalog *ent.Client, downloadID string, itemSlotIDs ...int64) ([]*ent.DownloadTarget, error) {
	ids := slices.Compact(slices.Sorted(slices.Values(itemSlotIDs)))
	slots, err := catalog.ItemSlot.Query().Where(itemslot.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, err
	}
	if len(slots) != len(ids) {
		return nil, &ent.NotFoundError{}
	}
	existing, err := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(downloadID)).All(ctx)
	if err != nil {
		return nil, err
	}
	creates := make([]*ent.DownloadTargetCreate, 0, len(slots))
	for _, slot := range slots {
		if slices.ContainsFunc(existing, func(t *ent.DownloadTarget) bool { return t.ItemSlotID == slot.ID }) {
			continue
		}
		creates = append(creates, catalog.DownloadTarget.Create().SetDownloadID(downloadID).
			SetItemID(slot.ItemID).SetSlotDefinitionID(slot.SlotDefinitionID).SetItemSlotID(slot.ID))
	}
	if len(creates) == 0 {
		return nil, nil
	}
	return catalog.DownloadTarget.CreateBulk(creates...).Save(ctx)
}

// DownloadItemSlotIDs returns the ItemSlots a Download targets, in id order.
func DownloadItemSlotIDs(ctx context.Context, client *ent.Client, downloadID string) ([]int64, error) {
	var ids []int64
	err := client.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(downloadID)).
		Order(ent.Asc(downloadtarget.FieldItemSlotID)).Select(downloadtarget.FieldItemSlotID).Scan(ctx, &ids)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, ErrDownloadTargetsMissing
	}
	return ids, nil
}

// DownloadItemSlot returns the ItemSlot of a Download's first target: the
// first remaining slot. Targets attached later (EVL-091) come after it.
func DownloadItemSlot(ctx context.Context, client *ent.Client, downloadID string) (int64, error) {
	first, err := client.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(downloadID),
		downloadtarget.OutcomeNEQ(downloadtarget.OutcomeSuperseded)).
		Order(ent.Asc(downloadtarget.FieldID)).First(ctx)
	if ent.IsNotFound(err) {
		return 0, ErrDownloadTargetsMissing
	}
	if err != nil {
		return 0, err
	}
	return first.ItemSlotID, nil
}

// ErrDownloadItemsDiffer is returned by DownloadItemID for a Download whose
// targets name more than one item, such as a season pack.
var ErrDownloadItemsDiffer = errors.New("download targets more than one item")

// DownloadItemIDs returns the distinct items of the Download's targets in id
// order; a Download has no item column of its own (DLD-047).
func DownloadItemIDs(ctx context.Context, client *ent.Client, downloadID string) ([]int64, error) {
	var ids []int64
	err := client.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(downloadID)).Unique(true).
		Order(ent.Asc(downloadtarget.FieldItemID)).Select(downloadtarget.FieldItemID).Scan(ctx, &ids)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, ErrDownloadTargetsMissing
	}
	return ids, nil
}

// DownloadItemID returns the one item of a Download that targets a single
// item, such as a movie download.
func DownloadItemID(ctx context.Context, client *ent.Client, downloadID string) (int64, error) {
	ids, err := DownloadItemIDs(ctx, client, downloadID)
	if err != nil {
		return 0, err
	}
	if len(ids) != 1 {
		return 0, ErrDownloadItemsDiffer
	}
	return ids[0], nil
}

// ImportDownloadTarget marks the Download's target for the ItemSlot imported
// into file and records the Download on the file (DLD-047,
// MediaFile.download_id).
func ImportDownloadTarget(ctx context.Context, catalog *ent.Client, downloadID string, itemSlotID, fileID int64) error {
	changed, err := catalog.DownloadTarget.Update().Where(downloadtarget.DownloadIDEQ(downloadID), downloadtarget.ItemSlotIDEQ(itemSlotID)).
		SetOutcome(downloadtarget.OutcomeImported).SetMediaFileID(fileID).ClearReason().Save(ctx)
	if err != nil {
		return err
	}
	if changed == 0 {
		return ErrDownloadTargetsMissing
	}
	return catalog.CatalogFile.UpdateOneID(fileID).SetDownloadID(downloadID).Exec(ctx)
}

// DownloadAttachPhases are the phases in which a new grab of the same
// release attaches targets instead of creating a Download (EVL-091, OPN-116).
var DownloadAttachPhases = []download.Phase{download.PhaseSubmitting, download.PhaseDownloading, download.PhaseExtracting}

// ErrDownloadTitleMismatch reports ItemSlots of more than one Title in one
// grab; a release selected for several Titles is one grab per Title (EVL-092).
var ErrDownloadTitleMismatch = errors.New("a grab's targets must belong to one title")

// AttachDownloadTargets attaches the ItemSlots as pending targets of the
// Download of releaseID for the same Title that is still submitting,
// downloading or extracting (EVL-091, ACQ-133), so the release is fetched once. It locks
// the slots first (EVL-093). It returns a nil Download when there is none to
// attach to; the caller then creates one. Slots the Download already targets
// are not added again.
func AttachDownloadTargets(ctx context.Context, catalog *ent.Client, releaseID string, itemSlotIDs ...int64) (*ent.Download, []*ent.DownloadTarget, error) {
	if len(itemSlotIDs) == 0 {
		return nil, nil, ErrDownloadTargetsMissing
	}
	var titles []int64
	err := catalog.ItemSlot.Query().Where(itemslot.IDIn(itemSlotIDs...)).QueryTitleSlot().
		Unique(true).Select(titleslot.FieldTitleID).Scan(ctx, &titles)
	if err != nil {
		return nil, nil, err
	}
	titles = slices.Compact(slices.Sorted(slices.Values(titles)))
	if len(titles) != 1 {
		return nil, nil, ErrDownloadTitleMismatch
	}
	if err := LockItemSlots(ctx, catalog, itemSlotIDs...); err != nil {
		return nil, nil, err
	}
	row, err := catalog.Download.Query().Where(download.ReleaseIDEQ(releaseID), download.PhaseIn(DownloadAttachPhases...), NotTVPack(),
		download.HasTargetsWith(downloadtarget.HasItemSlotWith(itemslot.HasTitleSlotWith(titleslot.TitleIDEQ(titles[0]))))).
		Where(download.Not(download.HasTargetsWith(downloadtarget.ItemSlotIDIn(itemSlotIDs...),
			downloadtarget.OutcomeEQ(downloadtarget.OutcomeSuperseded)))).
		Order(ent.Asc(download.FieldID)).First(ctx)
	if ent.IsNotFound(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	added, err := AddDownloadTargets(ctx, catalog, row.ID, itemSlotIDs...)
	if err != nil {
		return nil, nil, err
	}
	return row, added, nil
}

// NotTVPack excludes season pack Downloads, which have their own submission
// and import workers.
func NotTVPack() predicate.Download { return download.Not(download.HasTvPack()) }

// TargetsItemKind matches Downloads with a target of an item kind. A Download
// feeds one Title, so all its targets share a kind.
func TargetsItemKind(kind item.Kind) predicate.Download {
	return download.HasTargetsWith(downloadtarget.HasItemWith(item.KindEQ(kind)))
}

// NotTVDownload excludes TV episode Downloads from movie-only paths.
func NotTVDownload() predicate.Download { return download.Not(TargetsItemKind(item.KindEpisode)) }
