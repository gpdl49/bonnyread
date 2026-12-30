package catalog

import (
	"context"
	"io/fs"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// ValidateTVMonitoringBindings verifies the current root, path, slot and profile,
// including for idempotent monitoring operations that already have an ItemSlot.
func ValidateTVMonitoringBindings(ctx context.Context, tx *store.Tx, input model.TVMonitoringInput) error {
	catalog := tx.Catalog
	if input.Path == "." || strings.ContainsAny(input.Path, "\\\x00") || !fs.ValidPath(input.Path) {
		return model.ErrTVMonitoringPathInvalid
	}
	root, err := catalog.RootFolder.Get(ctx, input.RootFolderID)
	if ent.IsNotFound(err) || err == nil && root.ReadOnly {
		return model.ErrTVMonitoringRootUnavailable
	}
	if err != nil {
		return err
	}
	if root.MediaKind != rootfolder.MediaKindTv {
		return store.ErrTVRootKindMismatch
	}
	if root.SlotDefinitionID != nil && *root.SlotDefinitionID != input.SlotDefinitionID {
		return store.ErrTVRootSlotMismatch
	}
	slot, err := catalog.SlotDefinition.Query().Where(slotdefinition.IDEQ(input.SlotDefinitionID),
		slotdefinition.MediaKindEQ(slotdefinition.MediaKindTv)).Only(ctx)
	if ent.IsNotFound(err) {
		return model.ErrTVMonitoringSlotUnavailable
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
		return model.ErrTVMonitoringProfileUnavailable
	}
	return nil
}
