package storetest

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// SeedMovieSlot creates the catalogue rows required by lower-layer tests.
func SeedMovieSlot(t *testing.T, client *ent.Client, name, rootID, slot string) *ent.ItemSlot {
	t.Helper()
	ctx := t.Context()
	row := client.Item.Create().SetKind(item.KindMovie).SetTitle(name).SetCleanTitle(catalogrow.CleanTitle(name)).SetSortKey(0).SaveX(ctx)
	owner := client.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(row.ID).SaveX(ctx)
	definition := catalogrow.MovieSlotDefinitionID(slot)
	client.SlotDefinition.Create().SetID(definition).SetName(slot).SetMediaKind(slotdefinition.MediaKindMovie).
		SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("movie").SetDiscriminator(slot).ExecX(ctx)
	profile := client.QualityProfile.Query().Where(qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).
		Order(ent.Asc(qualityprofile.FieldID)).FirstIDX(ctx)
	placement := client.TitleSlot.Create().SetTitleID(owner.ID).SetSlotDefinitionID(definition).
		SetRootFolderID(rootID).SetPath(name).SetQualityProfileID(profile).SaveX(ctx)
	return client.ItemSlot.Create().SetItemID(row.ID).SetTitleSlotID(placement.ID).SetSlotDefinitionID(definition).SetMonitored(true).SaveX(ctx)
}
