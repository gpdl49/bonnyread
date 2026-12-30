package catalog

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

var (
	ErrTVEpisodeNotInSeries           = errors.New("episode does not belong to the series")
	ErrTVMonitoringRootUnavailable    = errors.New("a writable TV root folder is required")
	ErrTVMonitoringSlotUnavailable    = errors.New("the TV slot definition is unavailable")
	ErrTVMonitoringProfileUnavailable = errors.New("a TV quality profile for the slot is required")
	ErrTVMonitoringPathInvalid        = errors.New("the TV title path must be relative to its root")
)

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

// ValidateTVMonitoringBindings verifies the current root, path, slot and profile,
// including for idempotent monitoring operations that already have an ItemSlot.
func (tx *Tx) ValidateTVMonitoringBindings(ctx context.Context, input TVMonitoringInput) error {
	catalog := tx.Catalog
	if input.Path == "." || strings.ContainsAny(input.Path, "\\\x00") || !fs.ValidPath(input.Path) {
		return ErrTVMonitoringPathInvalid
	}
	root, err := catalog.RootFolder.Get(ctx, input.RootFolderID)
	if ent.IsNotFound(err) || err == nil && root.ReadOnly {
		return ErrTVMonitoringRootUnavailable
	}
	if err != nil {
		return err
	}
	if root.MediaKind != rootfolder.MediaKindTv {
		return ErrTVRootKindMismatch
	}
	if root.SlotDefinitionID != nil && *root.SlotDefinitionID != input.SlotDefinitionID {
		return ErrTVRootSlotMismatch
	}
	slot, err := catalog.SlotDefinition.Query().Where(slotdefinition.IDEQ(input.SlotDefinitionID),
		slotdefinition.MediaKindEQ(slotdefinition.MediaKindTv)).Only(ctx)
	if ent.IsNotFound(err) {
		return ErrTVMonitoringSlotUnavailable
	}
	if err != nil {
		return err
	}
	compatible, err := catalog.QualityProfile.Query().Where(qualityprofile.IDEQ(input.QualityProfileID),
		qualityprofile.MediaKindEQ(qualityprofile.MediaKindTv), qualityprofile.FamilyEQ(qualityprofile.Family(slot.QualityFamily))).Exist(ctx)
	if err != nil {
		return err
	}
	if !compatible {
		return ErrTVMonitoringProfileUnavailable
	}
	return nil
}
