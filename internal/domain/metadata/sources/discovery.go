package sources

import (
	"context"
	"errors"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

type DiscoveryQuery struct {
	Kind     metadata.EntityKind
	List     metadata.DiscoverList
	Filter   *metadata.DiscoverFilter
	Related  string // TMDb ID
	Relation metadata.Relation
	Page     int
}

var ErrInvalidRelatedID = errors.New("invalid related TMDb ID")

func (sources *Sources) Discover(ctx context.Context, query DiscoveryQuery) (metadata.DiscoverPage, error) {
	if query.Page == 0 {
		query.Page = 1
	}
	var discoverer metadata.Discoverer
	if sources != nil {
		discoverer = sources.discoverer
	}
	var page metadata.DiscoverPage
	var err error
	switch {
	case query.Filter != nil:
		filter := *query.Filter
		filter.Page = query.Page
		page, err = discoverer.Discover(ctx, query.Kind, filter)
	case query.Related != "":
		id, parseErr := strconv.ParseInt(query.Related, 10, 64)
		if parseErr != nil || id <= 0 {
			return metadata.DiscoverPage{}, ErrInvalidRelatedID
		}
		ref := metadata.Ref{Source: tmdb.SourceID, Kind: query.Kind, ID: query.Related}
		page, err = discoverer.Related(ctx, ref, query.Relation, query.Page)
	default:
		page, err = discoverer.List(ctx, query.Kind, query.List, query.Page)
	}
	return page, err
}

type SlotStatus struct {
	SlotID    string
	Monitored bool
	Status    string
}

// LibraryStatus maps TMDb IDs to the slots their catalog title is in. The
// join is ExternalID(provider tmdb) → item (movie) or entity (series) →
// Title → TitleSlot, with each slot's status counted over its ItemSlots
// (DOM-090 without the released refinement). No status is stored (MET-102).
func LibraryStatus(ctx context.Context, client *ent.Client, kind metadata.EntityKind, ids []string) (map[string][]SlotStatus, error) {
	out := map[string][]SlotStatus{}
	if len(ids) == 0 {
		return out, nil
	}
	namespaces := []string{"movie"}
	if kind == metadata.Series {
		namespaces = []string{"tv", "series"}
	}
	rows, err := client.ExternalID.Query().Where(externalid.ProviderEQ(string(tmdb.SourceID)),
		externalid.NamespaceIn(namespaces...), externalid.ValueIn(ids...), externalid.StateEQ(externalid.StateActive)).All(ctx)
	if err != nil || len(rows) == 0 {
		return out, err
	}
	byOwner := map[int64]string{}
	owners := make([]int64, 0, len(rows))
	for _, row := range rows {
		owner := row.ItemID
		if kind == metadata.Series {
			owner = row.EntityID
		}
		if owner != nil {
			byOwner[*owner] = row.Value
			owners = append(owners, *owner)
		}
	}
	titles := client.Title.Query()
	if kind == metadata.Series {
		titles.Where(title.KindEQ(title.KindSeries), title.EntityIDIn(owners...))
	} else {
		titles.Where(title.KindEQ(title.KindMovie), title.ItemIDIn(owners...))
	}
	found, err := titles.All(ctx)
	if err != nil || len(found) == 0 {
		return out, err
	}
	byTitle := map[int64]string{}
	titleIDs := make([]int64, 0, len(found))
	for _, row := range found {
		owner := row.ItemID
		if kind == metadata.Series {
			owner = row.EntityID
		}
		if owner != nil {
			byTitle[row.ID] = byOwner[*owner]
			titleIDs = append(titleIDs, row.ID)
		}
	}
	slots, err := client.TitleSlot.Query().Where(titleslot.TitleIDIn(titleIDs...)).
		Order(titleslot.ByTitleID(), titleslot.BySlotDefinitionID()).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, slot := range slots {
		items, err := client.ItemSlot.Query().Where(itemslot.TitleSlotIDEQ(slot.ID)).
			Select(itemslot.FieldCoverage, itemslot.FieldMonitored).All(ctx)
		if err != nil {
			return nil, err
		}
		// A series slot is monitored through its TitleSlot; a movie slot also
		// needs its one ItemSlot monitored.
		monitored := slot.Monitored && kind == metadata.Series
		covered := 0
		for _, item := range items {
			if item.Coverage == itemslot.CoverageComplete {
				covered++
			}
			if kind == metadata.Movie && slot.Monitored && item.Monitored {
				monitored = true
			}
		}
		status := "partial"
		switch {
		case covered == 0:
			status = "none"
		case covered == len(items):
			status = "complete"
		}
		tmdbID := byTitle[slot.TitleID]
		out[tmdbID] = append(out[tmdbID], SlotStatus{SlotID: slot.SlotDefinitionID, Monitored: monitored, Status: status})
	}
	return out, nil
}
