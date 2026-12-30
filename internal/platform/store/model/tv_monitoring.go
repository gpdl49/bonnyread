package model

import "errors"

// TVMonitoringInput identifies one episode and slot. The root, profile and
// path supply the bindings when that series does not yet have a TitleSlot.
type TVMonitoringInput struct {
	SeriesID         int64
	EpisodeID        int64
	QualityProfileID int64
	RootFolderID     string
	SlotDefinitionID string
	Path             string
	Monitored        bool
	// IntentRecorded says that the caller records the Intent for a new
	// placement itself, as a user request or a list entry. Otherwise a new
	// placement records a manual Intent (DOM-052, DOM-065).
	IntentRecorded bool
	// RequestedBy is the user who added the series by hand, if known.
	RequestedBy string
}

var (
	ErrTVEpisodeNotInSeries           = errors.New("episode does not belong to the series")
	ErrTVMonitoringRootUnavailable    = errors.New("a writable TV root folder is required")
	ErrTVMonitoringSlotUnavailable    = errors.New("the TV slot definition is unavailable")
	ErrTVMonitoringProfileUnavailable = errors.New("a TV quality profile for the slot is required")
	ErrTVMonitoringPathInvalid        = errors.New("the TV title path must be relative to its root")
)
