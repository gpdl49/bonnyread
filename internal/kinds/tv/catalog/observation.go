package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

// ClaimTVAddIntent claims the download's only add request. Commit it before
// calling the client: after that commit no attempt can claim another one, and
// an unknown outcome can only be resolved by observation.
func ClaimTVAddIntent(ctx context.Context, tx *store.Tx, id string, version int64) (*ent.Download, error) {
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
	if err := store.CheckTVDownloadResumable(row); err != nil {
		return nil, err
	}
	if row.AddIntent {
		return nil, store.ErrTVAddIntentUsed
	}
	return nil, store.ErrTVDownloadStale
}

// RecordTVObservation compares and swaps on the version that the caller read
// and reports whether anything changed. A terminal phase releases the slot.
// It refuses PhaseImported, which only CompleteTVImport records.
func RecordTVObservation(ctx context.Context, tx *store.Tx, id string, version int64, next store.TVObservation) (*ent.Download, bool, error) {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return nil, false, err
	}
	if err := store.CheckTVDownloadResumable(row); err != nil {
		return nil, false, err
	}
	if row.Version != version {
		return nil, false, store.ErrTVDownloadStale
	}
	if err := download.PhaseValidator(next.Phase); err != nil {
		return nil, false, err
	}
	if !tvTransitionAllowed(row.Phase, next.Phase) {
		return nil, false, fmt.Errorf("%w: %s to %s", store.ErrTVTransitionForbidden, row.Phase, next.Phase)
	}
	if !row.AddIntent && next.Phase != download.PhaseSubmitting && next.Phase != download.PhaseFailed {
		return nil, false, store.ErrTVAddIntentRequired
	}
	writeJournal, err := checkTVJournal(ctx, tx, row, next)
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
		return nil, false, store.ErrTVDownloadStale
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
func checkTVJournal(ctx context.Context, tx *store.Tx, row *ent.Download, next store.TVObservation) (bool, error) {
	journal := next.Journal
	if row.RootFolderID != nil {
		if journal != nil && *journal != store.TVDownloadJournal(row) {
			return false, store.ErrTVJournalImmutable
		}
		return false, nil
	}
	if journal == nil {
		if next.Phase == download.PhaseImporting {
			return false, store.ErrTVJournalRequired
		}
		return false, nil
	}
	digest, err := hex.DecodeString(journal.SHA256)
	if err != nil || len(digest) != 32 || journal.SizeBytes < 0 || next.Phase != download.PhaseImporting ||
		!tvJournalPath(journal.SourcePath) || !tvJournalPath(journal.LibraryPath) {
		return false, store.ErrTVJournalInvalid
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
		return false, store.ErrTVJournalInvalid
	}
	return true, nil
}

func tvJournalPath(path string) bool {
	return path != "." && fs.ValidPath(path) && !strings.ContainsRune(path, 0)
}
