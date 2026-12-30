package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"
	"net/http"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) tvSearchResults(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	catalog := app.store.Catalog
	search, err := app.tvSearch().AuthorizedSearch(ctx, catalog, tv.SearchPermission, call.SearchID)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	releases, err := tv.ReadEpisodeSearchResults(ctx, catalog, search, call.IndexerID)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	bodies := searchResultBodies(releases, search.Edges.ItemSlot.SlotDefinitionID)
	body, err := pageBody(call, "tv-search:"+search.ID+":"+call.IndexerID, bodies)
	if err != nil {
		return httpapi.Reply{}, err
	}
	body["state"] = search.State
	return response(http.StatusOK, body)
}

func (app *App) createTVEpisodeSearch(ctx context.Context, tx *store.Tx, slot *ent.ItemSlot) (httpapi.Reply, error) {
	searchID, err := app.tvSearch().CreateEpisodeSearch(ctx, tx, slot, httpapi.RequestMetaFrom(ctx).Principal.UserID)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	return response(http.StatusAccepted, map[string]string{"searchId": searchID})
}
