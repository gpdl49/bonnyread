package store

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// These commands run in the caller's Tx. The caller checks its River fence,
// enqueues follow-up jobs and publishes events in that same transaction.

var (
	ErrTVSlotNotEligible     = errors.New("the TV item slot is not eligible for acquisition")
	ErrTVSlotBusy            = errors.New("another download is active for the TV item slot")
	ErrTVReleaseUsed         = errors.New("a finished download already used this release for the TV item slot")
	ErrTVReleaseInvalid      = errors.New("a managed Usenet release is required")
	ErrTVSearchFinished      = errors.New("the TV search already finished with another result")
	ErrTVDownloadStale       = errors.New("the TV download changed since it was read")
	ErrTVDownloadRestored    = errors.New("the TV download was restored without its release URL and cannot resume")
	ErrTVAddIntentUsed       = errors.New("the TV download's one add request is already claimed")
	ErrTVAddIntentRequired   = errors.New("the TV download has no add intent")
	ErrTVTransitionForbidden = errors.New("TV download phase transition is not allowed")
	ErrTVJournalRequired     = errors.New("importing a TV download requires its journal")
	ErrTVJournalInvalid      = errors.New("the TV import journal is incomplete or invalid")
	ErrTVJournalImmutable    = errors.New("the TV import journal is already written")
)

// QueueTVSearch records a queued search for an eligible slot. The caller
// enqueues its job in this Tx, with the search ID as the target.
func (tx *Tx) QueueTVSearch(ctx context.Context, itemSlotID int64) (*ent.TVSearch, error) {
	if err := tx.checkTVSlotAcquirable(ctx, itemSlotID); err != nil {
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
func (tx *Tx) FinishTVSearch(ctx context.Context, id string, result tvsearch.State) error {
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
		return ErrTVSearchFinished
	}
	return nil
}

// CheckTVDownloadResumable returns ErrTVDownloadRestored for a row from a
// sanitized backup, which has no NZB URL. Its state and journal are history
// from another installation: it keeps its slot and no command changes it.
// Callers must check before they contact a client or place a file.
func CheckTVDownloadResumable(row *ent.Download) error {
	if row.NzbURL == "" {
		return ErrTVDownloadRestored
	}
	return nil
}

// ClaimTVGrab selects a release for an eligible slot and reports whether it
// created the download. Repeating the active selection returns its row, even
// if the slot has since become ineligible. The caller evaluates the release,
// and its NZB URL must not contain the indexer's API key.
func (tx *Tx) ClaimTVGrab(ctx context.Context, itemSlotID int64, release model.Release) (*ent.Download, bool, error) {
	return tx.claimTVGrab(ctx, itemSlotID, release, nil)
}

// TVTorrentClaim is the torrent part of a TV grab: the selected client's
// target identity and the seed obligation captured at grab (DLD-011).
type TVTorrentClaim struct {
	Target     string
	Obligation model.SeedObligation
}

// ClaimTVTorrentGrab is ClaimTVGrab for a managed torrent release. The new
// Download records the client target and seed obligation with its target.
func (tx *Tx) ClaimTVTorrentGrab(ctx context.Context, itemSlotID int64, release model.Release, torrent TVTorrentClaim) (*ent.Download, bool, error) {
	if release.Protocol != model.ProtocolTorrent || torrent.Target == "" {
		return nil, false, ErrTVReleaseInvalid
	}
	return tx.claimTVGrab(ctx, itemSlotID, release, &torrent)
}

func (tx *Tx) claimTVGrab(ctx context.Context, itemSlotID int64, release model.Release, torrent *TVTorrentClaim) (*ent.Download, bool, error) {
	indexerID, ok := tvReleaseIndexer(release)
	if torrent != nil {
		indexerID, ok = tvTorrentReleaseIndexer(release)
	}
	if !ok {
		return nil, false, ErrTVReleaseInvalid
	}
	// A season pack of the same release is not this grab's Download (D30).
	prior, err := tx.Catalog.Download.Query().Where(download.ReleaseIDEQ(release.ID), downloadrow.NotTVPack(),
		download.HasTargetsWith(downloadtarget.ItemSlotIDEQ(itemSlotID))).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, false, err
	}
	if prior != nil {
		if downloadrow.DownloadTerminal(prior.Phase) {
			return nil, false, ErrTVReleaseUsed
		}
		if err := CheckTVDownloadResumable(prior); err != nil {
			return nil, false, err
		}
		return prior, false, nil
	}
	if err := tx.reserveTVSlot(ctx, itemSlotID); err != nil {
		return nil, false, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, false, err
	}
	create := tx.Catalog.Download.Create().SetID(id.String()).
		SetReleaseID(release.ID).SetIndexerID(indexerID).SetReleaseTitle(release.Title).SetNzbURL(release.NZBURL)
	if release.SizeBytes > 0 {
		create.SetReleaseSizeBytes(release.SizeBytes)
	}
	if torrent != nil {
		obligation := torrent.Obligation
		create.SetTorrentTarget(torrent.Target).SetSeedObligation(&obligation)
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
func (tx *Tx) reserveTVSlot(ctx context.Context, itemSlotID int64) error {
	if err := tx.checkTVSlotAcquirable(ctx, itemSlotID); err != nil {
		return err
	}
	if err := downloadrow.LockItemSlots(ctx, tx.Catalog, itemSlotID); err != nil {
		return err
	}
	busy, err := tx.Catalog.DownloadTarget.Query().Where(downloadrow.InFlightTargets(itemSlotID)).Exist(ctx)
	if err != nil {
		return err
	}
	if busy {
		return ErrTVSlotBusy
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
func (tx *Tx) AttachTVGrab(ctx context.Context, itemSlotID int64, releaseID string) (*ent.Download, error) {
	targeted, err := tx.Catalog.Download.Query().Where(download.ReleaseIDEQ(releaseID),
		download.HasTargetsWith(downloadtarget.ItemSlotIDEQ(itemSlotID))).Exist(ctx)
	if err != nil || targeted {
		return nil, err
	}
	// An episode grab never joins a season pack, whose targets are fixed
	// by its offer (D30).
	open, err := tx.Catalog.Download.Query().Where(download.ReleaseIDEQ(releaseID), downloadrow.NotTVPack(), download.PhaseIn(downloadrow.DownloadAttachPhases...)).Exist(ctx)
	if err != nil || !open {
		return nil, err
	}
	if err := tx.reserveTVSlot(ctx, itemSlotID); err != nil {
		return nil, err
	}
	row, added, err := downloadrow.AttachDownloadTargets(ctx, tx.Catalog, releaseID, itemSlotID)
	if err != nil || len(added) == 0 {
		return nil, err
	}
	return row, nil
}

// tvReleaseIndexer returns the indexer ID in "managed:<indexer>:<key>".
func tvReleaseIndexer(release model.Release) (string, bool) {
	raw, managed := strings.CutPrefix(release.ID, "managed:")
	indexerID, key, _ := strings.Cut(raw, ":")
	usenet := release.Protocol == "" || release.Protocol == model.ProtocolUsenet
	return indexerID, managed && usenet && indexerID != "" && key != "" && release.Title != "" && release.NZBURL != ""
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
// destination.
func (tx *Tx) checkTVSlotAcquirable(ctx context.Context, id int64) error {
	slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(id)).
		WithItem(func(query *ent.ItemQuery) { query.WithEpisodeInfo() }).
		WithTitleSlot(func(query *ent.TitleSlotQuery) { query.WithTitle() }).Only(ctx)
	if err != nil {
		return err
	}
	episode, placement := slot.Edges.Item, slot.Edges.TitleSlot
	info, series := episode.Edges.EpisodeInfo, placement.Edges.Title
	if episode.Kind != item.KindEpisode || info == nil || episode.CatalogState != item.CatalogStateComplete ||
		series.MediaKind != title.MediaKindTv || !slot.Monitored || !placement.Monitored ||
		slot.Coverage == itemslot.CoverageComplete || (info.SeasonNumber == 0 && !series.IncludeSpecials) {
		return ErrTVSlotNotEligible
	}
	return tx.ValidateTVMonitoringBindings(ctx, TVMonitoringInput{RootFolderID: placement.RootFolderID,
		SlotDefinitionID: slot.SlotDefinitionID, QualityProfileID: placement.QualityProfileID, Path: placement.Path})
}

// ClaimTVAddIntent claims the download's only add request. Commit it before
// calling the client: after that commit no attempt can claim another one, and
// an unknown outcome can only be resolved by observation.
func (tx *Tx) ClaimTVAddIntent(ctx context.Context, id string, version int64) (*ent.Download, error) {
	updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, id, version, download.PhaseSubmitting, download.PhaseSubmitting, func(update *ent.DownloadUpdateOne) {
		update.Where(download.AddIntentEQ(false), download.NzbURLNEQ("")).SetAddIntent(true).SetDetail("add_intent_persisted")
	})
	if !errors.Is(err, downloadrow.ErrDownloadMoved) {
		return updated, err
	}
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := CheckTVDownloadResumable(row); err != nil {
		return nil, err
	}
	if row.AddIntent {
		return nil, ErrTVAddIntentUsed
	}
	return nil, ErrTVDownloadStale
}

// TVImportJournal pins one import. Paths are relative to the download
// directory and the root folder.
type TVImportJournal struct {
	RootFolderID string
	SourcePath   string
	LibraryPath  string
	SHA256       string
	SizeBytes    int64
}

// TVDownloadJournal returns a journaled download's import journal. The
// caller checks that RootFolderID is set.
func TVDownloadJournal(row *ent.Download) TVImportJournal {
	return TVImportJournal{RootFolderID: *row.RootFolderID, SourcePath: row.SourcePath,
		LibraryPath: row.LibraryPath, SHA256: row.Sha256, SizeBytes: row.SizeBytes}
}

// TVObservation is the next state of a download. Empty client IDs keep the
// recorded ones. Journal is set only when the import is first planned.
type TVObservation struct {
	Phase        download.Phase
	Detail       string
	ClientID     string
	HeldClientID string
	Journal      *TVImportJournal
}

// RecordTVObservation compares and swaps on the version that the caller read
// and reports whether anything changed. A terminal phase releases the slot.
// It refuses PhaseImported, which only CompleteTVImport records.
func (tx *Tx) RecordTVObservation(ctx context.Context, id string, version int64, next TVObservation) (*ent.Download, bool, error) {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return nil, false, err
	}
	if err := CheckTVDownloadResumable(row); err != nil {
		return nil, false, err
	}
	if row.Version != version {
		return nil, false, ErrTVDownloadStale
	}
	if err := download.PhaseValidator(next.Phase); err != nil {
		return nil, false, err
	}
	if !tvTransitionAllowed(row.Phase, next.Phase) {
		return nil, false, fmt.Errorf("%w: %s to %s", ErrTVTransitionForbidden, row.Phase, next.Phase)
	}
	if !row.AddIntent && next.Phase != download.PhaseSubmitting && next.Phase != download.PhaseFailed {
		return nil, false, ErrTVAddIntentRequired
	}
	writeJournal, err := tx.checkTVJournal(ctx, row, next)
	if err != nil {
		return nil, false, err
	}

	clientID, heldID := row.ClientID, row.HeldClientID
	if next.HeldClientID != "" {
		heldID = next.HeldClientID
	}
	// The ID of a held duplicate is not the ID of the download's own work.
	if next.ClientID != "" && next.ClientID != row.HeldClientID && next.ClientID != heldID {
		clientID = next.ClientID
	}
	if row.Phase == next.Phase && row.Detail == next.Detail && row.ClientID == clientID && row.HeldClientID == heldID && !writeJournal {
		return row, false, nil
	}
	updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, id, version, row.Phase, next.Phase, func(update *ent.DownloadUpdateOne) {
		update.SetDetail(next.Detail).SetClientID(clientID).SetHeldClientID(heldID)
		if writeJournal {
			update.SetRootFolderID(next.Journal.RootFolderID).SetSourcePath(next.Journal.SourcePath).
				SetLibraryPath(next.Journal.LibraryPath).SetSha256(next.Journal.SHA256).SetSizeBytes(next.Journal.SizeBytes)
		}
	})
	if errors.Is(err, downloadrow.ErrDownloadMoved) {
		return nil, false, ErrTVDownloadStale
	}
	if err != nil {
		return nil, false, err
	}
	return updated, true, nil
}

func tvPhaseTerminal(phase download.Phase) bool { return downloadrow.DownloadTerminal(phase) }

// tvTransitionAllowed implements the DLD-042 transitions for the phases that
// TV downloads use. A journaled import in progress ignores the client. No
// observation leads to imported: finishTVImport makes that transition.
func tvTransitionAllowed(from, to download.Phase) bool {
	switch {
	case tvPhaseTerminal(from), to == download.PhaseImported:
		return false
	case from == to:
		return true
	case from == download.PhaseImporting:
		return to == download.PhaseFailed || to == download.PhaseImportBlocked
	default:
		return to != download.PhaseSubmitting
	}
}

// checkTVJournal reports whether next writes the journal for the first time.
func (tx *Tx) checkTVJournal(ctx context.Context, row *ent.Download, next TVObservation) (bool, error) {
	journal := next.Journal
	if row.RootFolderID != nil {
		if journal != nil && *journal != TVDownloadJournal(row) {
			return false, ErrTVJournalImmutable
		}
		return false, nil
	}
	if journal == nil {
		if next.Phase == download.PhaseImporting {
			return false, ErrTVJournalRequired
		}
		return false, nil
	}
	digest, err := hex.DecodeString(journal.SHA256)
	if err != nil || len(digest) != 32 || journal.SizeBytes < 0 || next.Phase != download.PhaseImporting ||
		!tvJournalPath(journal.SourcePath) || !tvJournalPath(journal.LibraryPath) {
		return false, ErrTVJournalInvalid
	}
	// The plan must use the slot's current root, not one read earlier.
	slotID, err := downloadrow.DownloadItemSlot(ctx, tx.Catalog, row.ID)
	if err != nil {
		return false, err
	}
	slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(slotID)).
		WithTitleSlot(func(query *ent.TitleSlotQuery) { query.WithRootFolder() }).Only(ctx)
	if err != nil {
		return false, err
	}
	if root := slot.Edges.TitleSlot.Edges.RootFolder; root.ID != journal.RootFolderID || root.ReadOnly {
		return false, ErrTVJournalInvalid
	}
	return true, nil
}

func tvJournalPath(path string) bool {
	return path != "." && fs.ValidPath(path) && !strings.ContainsRune(path, 0)
}
