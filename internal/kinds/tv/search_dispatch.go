package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

func (s *Search) StartQueuedSearch(ctx context.Context, tx *store.Tx, intent *ent.SearchIntent, slot *ent.ItemSlot, now time.Time) (string, string, error) {
	q := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(slot.ID))
	WithSearchSlot(q)
	loaded, err := q.Only(ctx)
	if err != nil {
		return "", "", err
	}
	wanted, err := s.episodeSearchWanted(ctx, tx.Catalog, loaded, now, false)
	if err != nil {
		return "", "", err
	}
	if !wanted {
		return "", "not_eligible", nil
	}
	search, err := tvcatalog.QueueTVSearch(ctx, tx, slot.ID)
	if err != nil {
		return "", "not_acquirable", nil
	}
	// Queue-dispatched TV searches grab on their own (EVL-093).
	_, err = s.enqueue(ctx, tx, workflow.Args{Action: tvSearchAction, Target: search.ID, Owner: s.owner(), Automatic: true, Backlog: intent.Lane == searchintent.LaneBacklog}, 0)
	return search.ID, "", err
}
