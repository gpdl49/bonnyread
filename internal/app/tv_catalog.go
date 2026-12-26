package app

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/metadata"
	"github.com/gpdl49/bonnyread/internal/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/metadata/tvresolve"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/store/ent/externalid"
)

func (app *App) searchTVMetadata(ctx context.Context, title string) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:read", httpapi.Target{Kind: httpapi.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return httpapi.Reply{}, problem(http.StatusBadRequest, "validation_failed", "Enter a TV series title to search.")
	}
	page, err := app.tmdb.SearchTV(ctx, title, 1)
	if err != nil {
		return httpapi.Reply{}, tvProviderProblem(err)
	}
	results := make([]gen.TVMetadataCandidate, 0, len(page.Results))
	seen := make(map[int64]bool, len(page.Results))
	for _, series := range page.Results {
		name := strings.TrimSpace(series.Name)
		if series.ID <= 0 || name == "" || seen[series.ID] {
			continue
		}
		seen[series.ID] = true
		candidate := gen.TVMetadataCandidate{MetadataId: "tmdb:" + strconv.FormatInt(series.ID, 10), Title: name}
		if year := series.Year(); year > 0 {
			candidate.Year = &year
		}
		results = append(results, candidate)
	}
	return response(http.StatusOK, gen.TVMetadataResults{Results: results})
}

func (app *App) addTVSeries(ctx context.Context, id string) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:create", httpapi.Target{Kind: httpapi.KindTV}); err != nil {
		return httpapi.Reply{}, err
	}
	series, tvdbID, err := app.ingestTVSeries(ctx, id)
	if err != nil {
		return httpapi.Reply{}, err
	}
	return response(http.StatusOK, tvSeriesBody(series, tvdbID))
}

// ingestTVSeries resolves a `tmdb:` or `tvdb:` series id to TVDB, assembles
// its snapshot and ingests it into the catalog. It returns the series and its
// TVDB id. The caller authorizes.
func (app *App) ingestTVSeries(ctx context.Context, id string) (*ent.Entity, string, error) {
	source, value, _ := strings.Cut(id, ":")
	ref := metadata.Ref{Source: metadata.SourceID(source), Kind: metadata.Series, ID: value}
	numericID, err := strconv.ParseInt(value, 10, 64)
	if err != nil || numericID <= 0 || strconv.FormatInt(numericID, 10) != value || (ref.Source != tmdb.SourceID && ref.Source != tvdb.SourceID) {
		return nil, "", problem(http.StatusUnprocessableEntity, "validation_failed", "Choose a valid TMDb or TVDB series ID.")
	}
	var imdbID string
	var tmdbID int64
	if ref.Source == tmdb.SourceID {
		tmdbID = numericID
		resolved, err := tvresolve.Resolve(ctx, app.tmdb, app.tvdb, ref)
		if selection, ok := errors.AsType[*tvresolve.SelectionRequired](err); ok {
			candidates := make([]gen.TVMetadataCandidate, 0, len(selection.Candidates))
			for _, match := range selection.Candidates {
				id := "tvdb:" + match.Ref.ID
				title := strings.TrimSpace(match.Name)
				if title == "" {
					title = "TVDB series " + match.Ref.ID
				}
				candidates = append(candidates, gen.TVMetadataCandidate{MetadataId: id, Title: title})
			}
			return nil, "", &httpapi.Problem{Status: http.StatusConflict, Code: "metadata_selection_required",
				Detail: "Choose a TVDB series to add.", Candidates: candidates}
		}
		if err != nil {
			return nil, "", tvProviderProblem(err)
		}
		ref, imdbID = resolved.Ref, resolved.IMDbID
	}
	snapshot, err := app.tvAssembler.Assemble(ctx, ref)
	if err != nil {
		return nil, "", tvProviderProblem(err)
	}
	snapshot.Series.IMDbID = imdbID
	series, _, err := tvassemble.Ingest(ctx, app.store, snapshot)
	if errors.Is(err, store.ErrTVCatalogDiffers) {
		return nil, "", problem(http.StatusConflict, "conflict", "This series already exists with different catalog metadata.")
	}
	if err != nil {
		return nil, "", err
	}
	if tvdbID, err := strconv.ParseInt(ref.ID, 10, 64); err == nil {
		app.projectSceneMappings(ctx, tvdbID) // MET-030
	}
	app.trackTVSeries(ctx, series.ID, snapshot, tmdbID)
	return series, ref.ID, nil
}

func (app *App) listTVSeries(ctx context.Context, call httpapi.Call) (httpapi.Reply, error) {
	if err := authorizeTarget(ctx, "library:read", httpapi.Target{Kind: httpapi.KindTV}); err != nil {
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
	rows, err := app.store.Catalog.ExternalID.Query().Where(
		externalid.ProviderEQ(string(tvdb.SourceID)), externalid.NamespaceEQ(string(metadata.Series)), externalid.StateEQ(externalid.StateActive),
		externalid.HasEntityWith(entity.KindEQ(entity.KindSeries)), externalid.IDGT(after),
	).WithEntity().Order(externalid.ByID()).Limit(limit + 1).All(ctx)
	if err != nil {
		return httpapi.Reply{}, err
	}
	result := gen.TVSeriesList{Items: make([]gen.TVSeries, 0, min(len(rows), limit)), NextCursor: nullable.NewNullNullable[string]()}
	if len(rows) > limit {
		value := "tv-series\x00" + strconv.FormatInt(rows[limit-1].ID, 10)
		result.NextCursor = nullable.NewNullableWithValue(base64.RawURLEncoding.EncodeToString([]byte(value)))
		rows = rows[:limit]
	}
	for _, row := range rows {
		series, err := row.Edges.EntityOrErr()
		if err != nil {
			return httpapi.Reply{}, err
		}
		result.Items = append(result.Items, tvSeriesBody(series, row.Value))
	}
	return response(http.StatusOK, result)
}

func tvSeriesBody(series *ent.Entity, tvdbID string) gen.TVSeries {
	return gen.TVSeries{Id: strconv.FormatInt(series.ID, 10), MetadataId: "tvdb:" + tvdbID, Title: series.Title, Year: series.Year}
}

func tvProviderProblem(err error) error {
	if errors.Is(err, metadata.ErrNotFound) {
		return problem(http.StatusNotFound, "not_found", "The provider could not find this TV series.")
	}
	if auth, ok := errors.AsType[*metadata.AuthError](err); ok {
		if auth.Credential.Source == tvdb.SourceID {
			return problem(http.StatusBadGateway, "upstream_auth_failed", "TVDB needs a valid credential.")
		}
		return problem(http.StatusBadGateway, "upstream_auth_failed", "TMDb needs a valid credential.")
	}
	return problem(http.StatusServiceUnavailable, "provider_unavailable", "The TV metadata provider is unavailable.")
}
