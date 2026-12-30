package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

func (app *App) searchMovieMetadata(ctx context.Context, query string) (httpapi.Reply, error) {
	const permission = "library:read"
	// These provider results are independent of any local root or library group.
	allGroups, groups := access.ScopeFilter(requestPrincipal(ctx), permission).LibraryGroups(access.KindMovie)
	if !allGroups && len(groups) == 0 {
		return httpapi.Reply{}, &access.ScopeDenied{Permission: permission, Detail: "The credential does not grant access to movies."}
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return httpapi.Reply{}, problem(http.StatusBadRequest, "validation_failed", "Enter a movie title to search.")
	}

	page, err := app.metadataSources.TMDb().SearchMovies(ctx, query, 0, 1)
	if err != nil {
		var auth *metadata.AuthError
		if errors.As(err, &auth) {
			return httpapi.Reply{}, problem(http.StatusBadGateway, "upstream_auth_failed", "TMDb needs a valid credential.")
		}
		return httpapi.Reply{}, problem(http.StatusServiceUnavailable, "provider_unavailable", "TMDb movie lookup is unavailable.")
	}
	results := make([]gen.MovieMetadataResult, 0, len(page.Results))
	for _, movie := range page.Results {
		title := strings.TrimSpace(movie.Title)
		if movie.ID <= 0 || title == "" {
			continue
		}
		result := gen.MovieMetadataResult{MetadataId: "tmdb:" + strconv.FormatInt(movie.ID, 10), Title: title}
		if year := movie.Year(); year > 0 {
			result.Year = &year
		}
		results = append(results, result)
	}
	return response(http.StatusOK, gen.MovieMetadataResults{Results: results})
}
