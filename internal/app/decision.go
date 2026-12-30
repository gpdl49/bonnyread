package app

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	httpapi "github.com/gpdl49/bonnyread/internal/api"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func writeReleaseDecisions(ctx context.Context, tx *store.Tx, movie *catalogrow.Movie, source releasedecision.Source, indexerID string, releases []model.Release) error {
	for _, release := range releases {
		if err := writeReleaseDecision(ctx, tx, movie, source, indexerID, release, nil); err != nil {
			return err
		}
	}
	return nil
}

func (app *App) ListReleaseDecisions(ctx context.Context, itemID string, params gen.ListReleaseDecisionsParams) (gen.ReleaseDecisionPage, error) {
	body := gen.ReleaseDecisionPage{Items: []gen.ReleaseDecision{}, NextCursor: nullable.NewNullNullable[string]()}
	id, err := strconv.ParseInt(itemID, 10, 64)
	if err != nil || id <= 0 {
		return body, problem(http.StatusNotFound, "not_found", "Movie not found")
	}
	movie, err := catalogrow.MovieByID(ctx, app.store.Catalog, id)
	if err != nil {
		return body, notFound(err, "Movie not found")
	}
	if err := authorizeMovie(ctx, app.store.Catalog, "library:read", movie); err != nil {
		return body, app.recordScopeDenied(ctx, err)
	}
	limit := valueOf(params.Limit)
	if limit < 1 || limit > 500 {
		limit = 50
	}
	prefix := fmt.Sprintf("release-decisions:%d:", id)
	var afterID int64
	if params.Cursor != nil {
		raw, decodeErr := base64.RawURLEncoding.DecodeString(*params.Cursor)
		rest, matches := strings.CutPrefix(string(raw), prefix)
		after, parseErr := strconv.ParseInt(rest, 10, 64)
		if decodeErr != nil || !matches || parseErr != nil || after <= 0 {
			return body, problem(http.StatusBadRequest, "cursor_mismatch", "Cursor does not match this movie's decisions")
		}
		afterID = after
	}
	rows, err := evaluation.ListReleaseDecisions(ctx, app.store.Catalog, movie.ID, afterID, limit+1)
	if err != nil {
		return body, err
	}
	if len(rows) > limit {
		rows = rows[:limit]
		token := base64.RawURLEncoding.EncodeToString([]byte(prefix + strconv.FormatInt(rows[len(rows)-1].ID, 10)))
		body.NextCursor = nullable.NewNullableWithValue(token)
	}
	for _, row := range rows {
		body.Items = append(body.Items, httpapi.ReleaseDecisionBody(row))
	}
	return body, nil
}

// R8 moves the movie decision adapter with movie acquisition.
func writeReleaseDecision(ctx context.Context, tx *store.Tx, movie *catalogrow.Movie, source releasedecision.Source, indexerID string, release model.Release, downloadID *string) error {
	identity := downloads.BlockIdentity(release.ID, indexerID)
	return evaluation.WriteReleaseDecision(ctx, tx, movie.ID, movie.Slot, identity.Key, source, identity.Indexer, release, downloadID)
}
