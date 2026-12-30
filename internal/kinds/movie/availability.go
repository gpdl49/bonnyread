package movie

import (
	"context"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/pendinggrab"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

// WakeAvailability re-evaluates queued searches and holds against a movie's
// current availability. The resolver also rechecks ordinary delay rules.
func (s *Search) WakeAvailability(ctx context.Context, tx *store.Tx, itemID int64) error {
	if err := tx.Catalog.SearchIntent.Update().Where(searchintent.ItemIDEQ(itemID),
		searchintent.StateEQ(searchintent.StateQueued), searchintent.LaneNEQ(searchintent.LaneUser)).
		ClearNotBefore().Exec(ctx); err != nil {
		return err
	}
	return s.ResolveHolds(ctx, tx, tx.Catalog.PendingGrab.Query().Where(pendinggrab.ItemIDEQ(itemID),
		pendinggrab.ReasonEQ(pendinggrab.ReasonDelay)))
}

// SetAvailability edits one movie slot, then wakes work affected by the new policy.
func (s *Search) SetAvailability(ctx context.Context, tx *store.Tx, principal access.Principal, rawID, slotID string, minimum titleslot.MinimumAvailability) error {
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 {
		return problem(404, "not_found", "Movie not found")
	}
	m, err := catalogrow.MovieByID(ctx, tx.Catalog, id)
	if err != nil {
		return notFound(err, "Movie not found")
	}
	if err := titleslot.MinimumAvailabilityValidator(minimum); err != nil {
		return problem(422, "validation_failed", "Choose a movie minimum availability")
	}
	target := m.TitleSlotID
	if slotID != "" {
		ts, err := tx.Catalog.TitleSlot.Query().Where(titleslot.TitleIDEQ(m.TitleID), titleslot.SlotDefinitionIDEQ(slotID)).Only(ctx)
		if err != nil {
			return notFound(err, "Movie slot not found")
		}
		auth, err := catalog.RootTarget(ctx, tx.Catalog, ts.RootFolderID)
		if err != nil {
			return err
		}
		if err := access.AuthorizeMutation(principal, "library:update", auth); err != nil {
			return err
		}
		target = ts.ID
	} else if err := catalog.Authorize(ctx, tx.Catalog, principal, "library:update", m); err != nil {
		return err
	}
	if err := tx.Catalog.TitleSlot.UpdateOneID(target).SetMinimumAvailability(minimum).Exec(ctx); err != nil {
		return err
	}
	return s.WakeAvailability(ctx, tx, id)
}
