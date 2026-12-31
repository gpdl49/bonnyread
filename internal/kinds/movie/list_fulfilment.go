package movie

import (
	librarylists "github.com/gpdl49/bonnyread/internal/domain/library/lists"
	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// importListHTTP replaces the outbound client in tests.
func (s *Search) FulfilList(ctx context.Context, tx *store.Tx, in *ent.Intent) error {
	slot := in.Edges.SlotDefinition
	if slot.MediaKind != slotdefinition.MediaKindMovie || catalogrow.MovieSlotDefinitionID(slot.Name) != slot.ID {
		return librarylists.WaitFulfilment("slot %s is not a movie slot the movie model can place", slot.ID)
	}
	row, err := tx.Catalog.Item.Get(ctx, *in.ItemID)
	if err != nil {
		return err
	}
	if row.ReleaseAt == nil || row.CatalogState != "complete" {
		return librarylists.WaitFulfilment("movie %d has no release year yet", row.ID)
	}
	ids, err := tx.Catalog.ExternalID.Query().Where(externalid.ItemIDEQ(row.ID), externalid.StateEQ(externalid.StateActive)).All(ctx)
	if err != nil {
		return err
	}
	var external []string
	for _, id := range ids {
		external = append(external, id.Provider+":"+id.Value)
	}
	movie, err := moviecatalog.CreateMovie(ctx, tx, moviecatalog.MovieInput{Title: row.Title, Year: row.ReleaseAt.Year(), Slot: slot.Name,
		ExternalIDs: external, IntentRecorded: true})
	if errors.Is(err, moviecatalog.ErrMovieExists) || errors.Is(err, moviecatalog.ErrMovieHasNoSlot) {
		return librarylists.WaitFulfilment("%v", err)
	}
	if err != nil {
		return err
	}
	owner, err := tx.Catalog.Title.Query().Where(title.ItemIDEQ(movie.ID)).Only(ctx)
	if err != nil {
		return err
	}
	return libraryrepo.MarkIntentFulfilled(ctx, tx, in.ID, owner.ID, s.clock())
}
