package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/movie"
	"github.com/gpdl49/bonnyread/internal/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/store/ent/titleslot"
)

// movieSlot returns the ItemSlot, with its TitleSlot, that the legacy movie
// is projected onto (D20, RDM-005). It returns nil for a movie that is not
// projected yet, for example a row an N-1 binary just wrote, or one without
// a root folder; callers then fall back to the legacy row.
func movieSlot(ctx context.Context, client *ent.Client, m *store.Movie) (*ent.ItemSlot, error) {
	if m.ItemID == 0 {
		return nil, nil
	}
	slot, err := client.ItemSlot.Query().Where(itemslot.ItemIDEQ(m.ItemID),
		itemslot.HasSlotDefinitionWith(slotdefinition.MediaKindEQ(slotdefinition.MediaKindMovie), slotdefinition.NameEQ(m.Slot))).
		WithTitleSlot().Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return slot, err
}

// projectMovieSlot re-projects every movie of a first-live slot string, so
// their TitleSlots follow a changed slot profile link (PRF-084).
func projectMovieSlot(ctx context.Context, tx *store.Tx, slot string) error {
	ids, err := tx.Catalog.Movie.Query().Where(movie.SlotEQ(slot)).IDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := store.ProjectMovie(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// projectMoviesUsingProfile re-projects the movies whose TitleSlot uses a
// quality profile, so a slot without a link moves off a deleted fallback.
func projectMoviesUsingProfile(ctx context.Context, tx *store.Tx, profileID int64) error {
	titles, err := tx.Catalog.TitleSlot.Query().Where(titleslot.QualityProfileIDEQ(profileID)).QueryTitle().
		Where(title.ItemIDNotNil()).All(ctx)
	if err != nil || len(titles) == 0 {
		return err
	}
	items := make([]int64, 0, len(titles))
	for _, row := range titles {
		items = append(items, *row.ItemID)
	}
	ids, err := tx.Catalog.Movie.Query().Where(movie.ItemIDIn(items...)).IDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := store.ProjectMovie(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// movieAPIIDs maps legacy movie ids to client-visible item ids (RDM-005),
// caching lookups for one request or transaction.
type movieAPIIDs struct {
	ctx    context.Context
	client *ent.Client
	cache  map[int]string
}

func newMovieAPIIDs(ctx context.Context, client *ent.Client) *movieAPIIDs {
	return &movieAPIIDs{ctx: ctx, client: client, cache: map[int]string{}}
}

// of returns the item id of the legacy movie, or "" when it is gone.
func (m *movieAPIIDs) of(movieID int) (string, error) {
	if id, ok := m.cache[movieID]; ok {
		return id, nil
	}
	id, err := store.MovieAPIID(m.ctx, m.client, movieID)
	if err != nil {
		return "", err
	}
	m.cache[movieID] = id
	return id, nil
}
