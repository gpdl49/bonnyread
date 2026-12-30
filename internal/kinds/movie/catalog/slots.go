package catalog

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// movieSlot returns the ItemSlot, with its TitleSlot, that the legacy movie
// is projected onto (D20, RDM-005). It returns nil for a movie that is not
// projected yet, for example a row an N-1 binary just wrote, or one without
// a root folder; callers then fall back to the legacy row.
func movieSlot(ctx context.Context, client *ent.Client, m *store.Movie) (*ent.ItemSlot, error) {
	if m.ID == 0 {
		return nil, nil
	}
	slot, err := client.ItemSlot.Query().Where(itemslot.ItemIDEQ(m.ID),
		itemslot.HasSlotDefinitionWith(slotdefinition.MediaKindEQ(slotdefinition.MediaKindMovie), slotdefinition.NameEQ(m.Slot))).
		WithTitleSlot().Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return slot, err
}

// projectMovieSlot refreshes every movie of a first-live slot string, so
// their TitleSlots follow a changed slot profile link (PRF-084).
func projectMovieSlot(ctx context.Context, tx *store.Tx, slot string) error {
	ids, err := store.MoviesOfSlot(ctx, tx.Catalog, slot)
	if err != nil {
		return err
	}
	return refreshMovies(ctx, tx, ids)
}

// projectMoviesUsingProfile refreshes the movies whose TitleSlot uses a
// quality profile, so a slot without a link moves off a deleted fallback.
func projectMoviesUsingProfile(ctx context.Context, tx *store.Tx, profileID int64) error {
	ids, err := store.MoviesUsingProfile(ctx, tx.Catalog, profileID)
	if err != nil {
		return err
	}
	return refreshMovies(ctx, tx, ids)
}

func refreshMovies(ctx context.Context, tx *store.Tx, ids []int64) error {
	for _, id := range ids {
		if _, err := store.RefreshMovie(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}
