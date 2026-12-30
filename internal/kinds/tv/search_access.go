package tv

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

func AuthorizeAcquisitionSlot(ctx context.Context, catalog *ent.Client, permission string, slot *ent.ItemSlot, authorize func(context.Context, string, access.Target) error) error {
	target, err := AcquisitionTarget(ctx, catalog, slot)
	if err != nil {
		return err
	}
	return authorize(ctx, permission, target)
}

func AcquisitionTarget(ctx context.Context, catalog *ent.Client, slot *ent.ItemSlot) (access.Target, error) {
	target := access.Target{Kind: access.KindTV}
	if slot == nil {
		return target, nil
	}
	groups, err := identity.RootLibraryGroups(ctx, catalog, []string{slot.Edges.TitleSlot.RootFolderID})
	target.LibraryGroups = groups
	return target, err
}

// Resolve and authorize the current placement before looking up an idempotent
// response. A replay must satisfy the same library scope as a new search.
func (s *Search) EpisodeSearchSlot(ctx context.Context, catalog *ent.Client, series, episode string) (*ent.ItemSlot, error) {
	seriesID, err := ParseCatalogID(series)
	if err != nil {
		return nil, err
	}
	episodeID, err := ParseCatalogID(episode)
	if err != nil {
		return nil, err
	}
	row, err := catalog.Item.Query().Where(item.IDEQ(episodeID), item.KindEQ(item.KindEpisode), item.HasEpisodeInfo(),
		item.HasContainerWith(entity.KindEQ(entity.KindSeason), entity.HasParentWith(entity.KindEQ(entity.KindSeries), entity.IDEQ(seriesID)))).
		WithEpisodeInfo().Only(ctx)
	if err != nil {
		return nil, notFound(err, "Episode not found in this TV series.")
	}
	slot, err := catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(episodeID), itemslot.SlotDefinitionIDEQ(MonitoringSlotID)).
		WithTitleSlot(WithTitle).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	if err := AuthorizeAcquisitionSlot(ctx, catalog, SearchPermission, slot, s.authorize); err != nil {
		return nil, err
	}
	if slot == nil {
		return nil, problem(http.StatusConflict, "conflict", "Monitor this TV episode before searching for it.")
	}
	slot.Edges.Item = row
	return slot, nil
}

func (s *Search) AuthorizedSearch(ctx context.Context, catalog *ent.Client, permission, id string) (*ent.TVSearch, error) {
	search, err := LoadSearch(ctx, catalog, id)
	if err != nil {
		return nil, notFound(err, "Search not found.")
	}
	if err := AuthorizeAcquisitionSlot(ctx, catalog, permission, search.Edges.ItemSlot, s.authorize); err != nil {
		return nil, err
	}
	return search, nil
}

func (s *Search) AuthorizeGrab(ctx context.Context, catalog *ent.Client, id string) (*ent.TVSearch, error) {
	return s.AuthorizedSearch(ctx, catalog, GrabPermission, id)
}

func (s *Search) AuthorizeSearch(ctx context.Context, id string) (*ent.TVSearch, error) {
	return s.AuthorizedSearch(ctx, s.db.Catalog, SearchPermission, id)
}
