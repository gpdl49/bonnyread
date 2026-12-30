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
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func tvCatalogID(value string) (int64, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != value {
		return 0, problem(http.StatusBadRequest, "validation_failed", "Choose a valid TV catalog ID.")
	}
	return id, nil
}

func (app *App) getTVSeriesDetails(ctx context.Context, value string) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:read", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	seriesID, err := tvCatalogID(value)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return tvSeriesDetailsReply(app.tvCatalogue().ReadSeriesDetails(ctx, seriesID))
}

func (app *App) setTVSeriesType(ctx context.Context, value, choice string) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:update", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	seriesID, err := tvCatalogID(value)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return tvSeriesDetailsReply(app.tvCatalogue().SetSeriesType(ctx, seriesID, choice))
}

func (app *App) refreshTVSeries(ctx context.Context, value string) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:update", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	seriesID, err := tvCatalogID(value)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return tvSeriesDetailsReply(app.tvCatalogue().RefreshSeries(ctx, seriesID,
		func(ctx context.Context, root *ent.MetadataRefresh) (refresh.Result, error) {
			return app.metadataRefreshJobs().Run(ctx, root)
		}))
}

func (app *App) setTVEpisodeMonitoring(ctx context.Context, series, episode string, monitored bool) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:update", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	seriesID, err := tvCatalogID(series)
	if err != nil {
		return httpapi.Reply{}, err
	}
	episodeID, err := tvCatalogID(episode)
	if err != nil {
		return httpapi.Reply{}, err
	}
	result, err := app.tvCatalogue().SetEpisodeMonitoring(ctx, seriesID, episodeID, monitored, func(root *ent.RootFolder) string {
		issue, _ := inspectRoot(root)
		return string(issue)
	}, app.resolveTVItemSlotHolds)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	return response(http.StatusOK, tvEpisodeReply(result))
}

func tvSeriesDetailsReply(details tv.SeriesDetails, err error) (httpapi.Reply, error) {
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	state := gen.TVSeriesTypeState{
		Selected:  gen.TVSeriesTypeStateSelected(details.SeriesType.Selected),
		Suggested: gen.TVSeriesTypeStateSuggested(details.SeriesType.Suggested),
	}
	if details.SeriesType.SuggestionOrigin != nil {
		origin := gen.TVSeriesTypeStateSuggestionOrigin(*details.SeriesType.SuggestionOrigin)
		state.SuggestionOrigin = &origin
	}
	result := gen.TVSeriesDetails{
		Series:               tvSeriesBody(details.Series.Entity, details.Series.TVDBID, details.Series.TitleID),
		MonitoringConfigured: details.MonitoringConfigured,
		Seasons:              make([]gen.TVSeason, 0, len(details.Seasons)),
		SeriesType:           state,
	}
	for _, row := range details.Seasons {
		season := gen.TVSeason{Id: row.ID, Number: row.Number, Title: row.Title, Episodes: make([]gen.TVEpisode, 0, len(row.Episodes))}
		for _, episode := range row.Episodes {
			season.Episodes = append(season.Episodes, tvEpisodeReply(episode))
		}
		result.Seasons = append(result.Seasons, season)
	}
	return response(http.StatusOK, result)
}

func tvEpisodeReply(row tv.Episode) gen.TVEpisode {
	result := gen.TVEpisode{Id: row.ID, Title: row.Title, Number: row.Number, AbsoluteNumber: row.AbsoluteNumber,
		AirDate: row.AirDate, ReleaseAt: row.ReleaseAt, Monitored: row.Monitored, Wanted: row.Wanted}
	if row.Coverage != nil {
		coverage := gen.TVEpisodeCoverage(*row.Coverage)
		result.Coverage = &coverage
	}
	return result
}

// R8d composes the catalogue's remaining wire adapters.
func tvSeriesRecord(ctx context.Context, catalog *ent.Client, seriesID int64) (*ent.ExternalID, error) {
	row, err := tv.SeriesRecord(ctx, catalog, seriesID)
	return row, tvProblem(err)
}

var (
	configuredTVPlacement = tv.ConfiguredPlacement
	configuredTVProfile   = tv.ConfiguredProfile
	withTVTitle           = tv.WithTitle
)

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
		SlotDefinitionID: tvMonitoringSlotID, RootFolderIDs: roots, Limit: call.Limit, Cursor: call.Cursor})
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
