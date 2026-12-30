package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
)

func tvCatalogID(value string) (int64, error) {
	id, err := tv.ParseCatalogID(value)
	return id, tvProblem(err)
}

func (app *App) setTVEpisodeMonitoring(ctx context.Context, series, episode string, monitored bool) (httpapi.Reply, error) {
	return app.tvAPI().SetEpisodeMonitoring(ctx, series, episode, monitored)
}

// listTVWanted lists missing episodes of the TV monitoring slot. It keeps
// its contract and reads the shared missing query (DOM-088).
func (app *App) listTVWanted(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:read", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	roots, err := wantedRoots(ctx, app.store.Catalog, access.KindTV)
	if err != nil {
		return httpapi.Reply{}, err
	}
	page, err := app.wantedQueries(app.store.Catalog).Missing(ctx, wanted.Filter{MediaKind: access.KindTV,
		SlotDefinitionID: tv.MonitoringSlotID, RootFolderIDs: roots, Limit: call.Limit, Cursor: call.Cursor})
	if errors.Is(err, wanted.ErrCursor) {
		return httpapi.Reply{}, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
	}
	if err != nil {
		return httpapi.Reply{}, err
	}
	result := gen.TVWantedPage{Items: make([]gen.TVWantedEpisode, 0, len(page.Items)), NextCursor: nullable.NewNullNullable[string]()}
	if page.NextCursor != "" {
		result.NextCursor = nullable.NewNullableWithValue(page.NextCursor)
	}
	for _, row := range page.Items {
		coverage := gen.TVEpisodeCoverage(row.Coverage)
		result.Items = append(result.Items, gen.TVWantedEpisode{SeriesId: strconv.FormatInt(row.SeriesID, 10),
			SeriesTitle: row.SeriesTitle, SeasonNumber: valueOf(row.SeasonNumber), Episode: gen.TVEpisode{
				Id: strconv.FormatInt(row.ItemID, 10), Title: row.ItemTitle, Number: valueOf(row.EpisodeNumber),
				AbsoluteNumber: row.AbsoluteNumber, AirDate: row.AirDate, ReleaseAt: row.ReleaseAt,
				Monitored: row.Monitored, Coverage: &coverage, Wanted: true}})
	}
	return response(http.StatusOK, result)
}
