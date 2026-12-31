package api

import (
	"context"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type TVCatalogue interface {
	SearchMetadata(context.Context, string) ([]metadata.SearchResult, error)
	IngestSeries(context.Context, string) (*ent.Entity, string, error)
	SeriesTitleIDs(context.Context, ...int64) (map[int64]int64, error)
	ReadSeriesPage(context.Context, int64, int) ([]library.TVSeries, int64, error)
	ParseCatalogID(string) (int64, error)
	ReadSeriesDetails(context.Context, int64) (library.TVSeriesDetails, error)
	SetSeriesType(context.Context, int64, string) (library.TVSeriesDetails, error)
	RefreshSeries(context.Context, int64, func(context.Context, *ent.MetadataRefresh) (refresh.Result, error)) (library.TVSeriesDetails, error)
	SetEpisodeMonitoring(context.Context, int64, int64, bool, func(*ent.RootFolder) string, func(context.Context, *store.Tx, ...int64) error) (library.TVEpisode, error)
}

type TVAPI struct {
	catalogue    func() TVCatalogue
	search       func() TVSearch
	problem      func(error) error
	refresh      func(context.Context, *ent.MetadataRefresh) (refresh.Result, error)
	inspectRoot  func(*ent.RootFolder) string
	resolveHolds func(context.Context, *store.Tx, ...int64) error
}

func NewTVAPI(catalogue func() TVCatalogue, search func() TVSearch, problem func(error) error,
	refresh func(context.Context, *ent.MetadataRefresh) (refresh.Result, error),
	inspectRoot func(*ent.RootFolder) string, resolveHolds func(context.Context, *store.Tx, ...int64) error,
) *TVAPI {
	return &TVAPI{catalogue: catalogue, search: search, problem: problem, refresh: refresh, inspectRoot: inspectRoot, resolveHolds: resolveHolds}
}

func (api *TVAPI) SearchMetadata(ctx context.Context, title string) (Reply, error) {
	if err := AuthorizeTarget(ctx, "library:read", access.Target{Kind: access.KindTV}); err != nil {
		return Reply{}, err
	}
	rows, err := api.catalogue().SearchMetadata(ctx, title)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	return Response(http.StatusOK, gen.TVMetadataResults{Results: TVMetadataCandidates(rows)})
}

func TVMetadataCandidates(rows []metadata.SearchResult) []gen.TVMetadataCandidate {
	results := make([]gen.TVMetadataCandidate, 0, len(rows))
	for _, row := range rows {
		results = append(results, gen.TVMetadataCandidate{MetadataId: row.MetadataID, Title: row.Title, Year: row.Year})
	}
	return results
}

func (api *TVAPI) AddSeries(ctx context.Context, id string) (Reply, error) {
	if err := AuthorizeTarget(ctx, "library:create", access.Target{Kind: access.KindTV}); err != nil {
		return Reply{}, err
	}
	series, tvdbID, err := api.catalogue().IngestSeries(ctx, id)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	titles, err := api.catalogue().SeriesTitleIDs(ctx, series.ID)
	if err != nil {
		return Reply{}, err
	}
	return Response(http.StatusOK, tvSeriesBody(series, tvdbID, titles[series.ID]))
}

func (api *TVAPI) ListSeries(ctx context.Context, call Call) (Reply, error) {
	if err := AuthorizeTarget(ctx, "library:read", access.Target{Kind: access.KindTV}); err != nil {
		return Reply{}, err
	}
	limit := call.Limit
	if limit < 1 || limit > 500 {
		limit = 50
	}
	var after int64
	if call.Cursor != "" {
		raw, decodeErr := base64.RawURLEncoding.DecodeString(call.Cursor)
		scope, value, _ := strings.Cut(string(raw), "\x00")
		var parseErr error
		after, parseErr = strconv.ParseInt(value, 10, 64)
		if decodeErr != nil || scope != "tv-series" || parseErr != nil || after <= 0 {
			return Reply{}, &Problem{Status: http.StatusBadRequest, Code: "cursor_mismatch", Detail: "Cursor does not match this list."}
		}
	}
	rows, next, err := api.catalogue().ReadSeriesPage(ctx, after, limit)
	if err != nil {
		return Reply{}, err
	}
	result := gen.TVSeriesList{Items: make([]gen.TVSeries, 0, len(rows)), NextCursor: nullable.NewNullNullable[string]()}
	if next != 0 {
		value := "tv-series\x00" + strconv.FormatInt(next, 10)
		result.NextCursor = nullable.NewNullableWithValue(base64.RawURLEncoding.EncodeToString([]byte(value)))
	}
	for _, row := range rows {
		result.Items = append(result.Items, tvSeriesBody(row.Entity, row.TVDBID, row.TitleID))
	}
	return Response(http.StatusOK, result)
}

// tvSeriesBody is a series; titleID is its library Title, or 0 when it has none.
func tvSeriesBody(series *ent.Entity, tvdbID string, titleID int64) gen.TVSeries {
	body := gen.TVSeries{Id: strconv.FormatInt(series.ID, 10), MetadataId: "tvdb:" + tvdbID, Title: series.Title, Year: series.Year}
	if titleID != 0 {
		id := strconv.FormatInt(titleID, 10)
		body.TitleId = &id
	}
	return body
}

func (api *TVAPI) GetSeriesDetails(ctx context.Context, value string) (Reply, error) {
	if err := AuthorizeTarget(ctx, "library:read", access.Target{Kind: access.KindTV}); err != nil {
		return Reply{}, err
	}
	seriesID, err := api.catalogue().ParseCatalogID(value)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	return api.seriesDetailsReply(api.catalogue().ReadSeriesDetails(ctx, seriesID))
}

func (api *TVAPI) SetSeriesType(ctx context.Context, value, choice string) (Reply, error) {
	if err := AuthorizeTarget(ctx, "library:update", access.Target{Kind: access.KindTV}); err != nil {
		return Reply{}, err
	}
	seriesID, err := api.catalogue().ParseCatalogID(value)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	return api.seriesDetailsReply(api.catalogue().SetSeriesType(ctx, seriesID, choice))
}

func (api *TVAPI) RefreshSeries(ctx context.Context, value string) (Reply, error) {
	if err := AuthorizeTarget(ctx, "library:update", access.Target{Kind: access.KindTV}); err != nil {
		return Reply{}, err
	}
	seriesID, err := api.catalogue().ParseCatalogID(value)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	return api.seriesDetailsReply(api.catalogue().RefreshSeries(ctx, seriesID, api.refresh))
}

func (api *TVAPI) SetEpisodeMonitoring(ctx context.Context, series, episode string, monitored bool) (Reply, error) {
	if err := AuthorizeTarget(ctx, "library:update", access.Target{Kind: access.KindTV}); err != nil {
		return Reply{}, err
	}
	seriesID, err := api.catalogue().ParseCatalogID(series)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	episodeID, err := api.catalogue().ParseCatalogID(episode)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	result, err := api.catalogue().SetEpisodeMonitoring(ctx, seriesID, episodeID, monitored, api.inspectRoot, api.resolveHolds)
	if err != nil {
		return Reply{}, api.problem(err)
	}
	return Response(http.StatusOK, tvEpisodeReply(result))
}

func (api *TVAPI) seriesDetailsReply(details library.TVSeriesDetails, err error) (Reply, error) {
	if err != nil {
		return Reply{}, api.problem(err)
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
	return Response(http.StatusOK, result)
}

func tvEpisodeReply(row library.TVEpisode) gen.TVEpisode {
	result := gen.TVEpisode{Id: row.ID, Title: row.Title, Number: row.Number, AbsoluteNumber: row.AbsoluteNumber,
		AirDate: row.AirDate, ReleaseAt: row.ReleaseAt, Monitored: row.Monitored, SearchHold: new(row.SearchHold), ItemSlotId: row.ItemSlotID, Wanted: row.Wanted}
	if len(row.FileIDs) != 0 {
		result.FileIds = &row.FileIDs
	}

	if row.Coverage != nil {
		coverage := gen.TVEpisodeCoverage(*row.Coverage)
		result.Coverage = &coverage
	}
	return result
}
