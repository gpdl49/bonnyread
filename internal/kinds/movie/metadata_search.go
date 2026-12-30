package movie

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

type MetadataResult struct {
	MetadataID string
	Title      string
	Year       *int
}

func (s *Catalogue) SearchMetadata(ctx context.Context, principal access.Principal, query string) ([]MetadataResult, error) {
	const permission = "library:read"
	// These provider results are independent of any local root or library group.
	allGroups, groups := access.ScopeFilter(principal, permission).LibraryGroups(access.KindMovie)
	if !allGroups && len(groups) == 0 {
		return nil, &access.ScopeDenied{Permission: permission, Detail: "The credential does not grant access to movies."}
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, problem(http.StatusBadRequest, "validation_failed", "Enter a movie title to search.")
	}

	page, err := s.tmdb.SearchMovies(ctx, query, 0, 1)
	if err != nil {
		var auth *metadata.AuthError
		if errors.As(err, &auth) {
			return nil, problem(http.StatusBadGateway, "upstream_auth_failed", "TMDb needs a valid credential.")
		}
		return nil, problem(http.StatusServiceUnavailable, "provider_unavailable", "TMDb movie lookup is unavailable.")
	}
	results := make([]MetadataResult, 0, len(page.Results))
	for _, movie := range page.Results {
		title := strings.TrimSpace(movie.Title)
		if movie.ID <= 0 || title == "" {
			continue
		}
		result := MetadataResult{MetadataID: "tmdb:" + strconv.FormatInt(movie.ID, 10), Title: title}
		if year := movie.Year(); year > 0 {
			result.Year = &year
		}
		results = append(results, result)
	}
	return results, nil
}
