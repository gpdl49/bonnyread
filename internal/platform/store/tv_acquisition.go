package store

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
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
