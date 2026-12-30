package app

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/oapi-codegen/nullable"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) searchTVMetadata(ctx context.Context, title string) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:read", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	rows, err := app.tvCatalogue().SearchMetadata(ctx, title)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	return response(http.StatusOK, gen.TVMetadataResults{Results: tvMetadataCandidates(rows)})
}

func tvMetadataCandidates(rows []tv.MetadataCandidate) []gen.TVMetadataCandidate {
	results := make([]gen.TVMetadataCandidate, 0, len(rows))
	for _, row := range rows {
		results = append(results, gen.TVMetadataCandidate{MetadataId: row.MetadataID, Title: row.Title, Year: row.Year})
	}
	return results
}

func (app *App) addTVSeries(ctx context.Context, id string) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:create", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	series, tvdbID, err := app.ingestTVSeries(ctx, id)
	if err != nil {
		return httpapi.Reply{}, err
	}
	titles, err := tv.SeriesTitleIDs(ctx, app.store.Catalog, series.ID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return response(http.StatusOK, tvSeriesBody(series, tvdbID, titles[series.ID]))
}

func (app *App) ingestTVSeries(ctx context.Context, id string) (*ent.Entity, string, error) {
	series, tvdbID, err := app.tvCatalogue().IngestSeries(ctx, id)
	return series, tvdbID, tvProblem(err)
}

func (app *App) listTVSeries(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:read", access.Target{Kind: access.KindTV}); err != nil {
		return httpapi.Reply{}, err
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
			return httpapi.Reply{}, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this list.")
		}
	}
	rows, next, err := app.tvCatalogue().ReadSeriesPage(ctx, after, limit)
	if err != nil {
		return httpapi.Reply{}, err
	}
	result := gen.TVSeriesList{Items: make([]gen.TVSeries, 0, len(rows)), NextCursor: nullable.NewNullNullable[string]()}
	if next != 0 {
		value := "tv-series\x00" + strconv.FormatInt(next, 10)
		result.NextCursor = nullable.NewNullableWithValue(base64.RawURLEncoding.EncodeToString([]byte(value)))
	}
	for _, row := range rows {
		result.Items = append(result.Items, tvSeriesBody(row.Entity, row.TVDBID, row.TitleID))
	}
	return response(http.StatusOK, result)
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

func tvProblem(err error) error {
	if p, ok := errors.AsType[*tv.Problem](err); ok {
		if p.Candidates != nil {
			return &httpapi.Problem{Status: p.Status, Code: p.Code, Detail: p.Detail, Candidates: tvMetadataCandidates(p.Candidates)}
		}
		return problem(p.Status, p.Code, p.Detail)
	}
	return err
}

func tvProviderProblem(err error) error {
	return tvProblem(tv.ProviderProblem(err))
}
