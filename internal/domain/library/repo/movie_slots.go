package repo

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// MoviesOfSlot returns the item ids of the movies in a first-live slot.
func MoviesOfSlot(ctx context.Context, client *ent.Client, slot string) ([]int64, error) {
	return catalogrow.MovieItemIDs(ctx, client, itemslot.HasSlotDefinitionWith(slotdefinition.NameEQ(slot)))
}

// MoviesUsingProfile returns the item ids of the movies whose TitleSlot uses
// a quality profile.
func MoviesUsingProfile(ctx context.Context, client *ent.Client, profileID int64) ([]int64, error) {
	return catalogrow.MovieItemIDs(ctx, client, itemslot.HasTitleSlotWith(titleslot.QualityProfileIDEQ(profileID)))
}
