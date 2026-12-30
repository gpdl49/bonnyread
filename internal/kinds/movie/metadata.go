package movie

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
)

func (s *Catalogue) Lookup(ctx context.Context, metadataID string) (acquisition.Movie, error) {
	if s.db != nil {
		known, err := catalog.MovieByExternalID(ctx, s.db, metadataID)
		if err != nil {
			return acquisition.Movie{}, err
		}
		if known != nil && known.ReleaseAt != nil {
			return acquisition.Movie{ID: metadataID, Title: known.Title, Year: known.ReleaseAt.Year(), RuntimeMinutes: known.RuntimeMin,
				ExternalIDs: []string{metadataID}}, nil
		}
	}
	id, native := strings.CutPrefix(metadataID, "tmdb:")
	if !native {
		found, err := s.legacyIndexer().Metadata(ctx, metadataID)
		if errors.Is(err, acquisition.ErrNotFound) {
			return acquisition.Movie{}, problem(404, "not_found", "Fixture movie not found")
		}
		if err != nil {
			return acquisition.Movie{}, problem(503, "provider_unavailable", "The fixture metadata provider is unavailable")
		}
		return found, nil
	}
	parsed, err := strconv.ParseInt(id, 10, 64)
	if err != nil || parsed <= 0 || strconv.FormatInt(parsed, 10) != id {
		return acquisition.Movie{}, problem(422, "validation_failed", "Choose a valid TMDb movie ID")
	}
	doc, err := s.tmdb.Fetch(ctx, metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Movie, ID: id}, metadata.FetchOpts{})
	if errors.Is(err, metadata.ErrNotFound) {
		return acquisition.Movie{}, problem(404, "not_found", "TMDb movie not found")
	}
	if err != nil {
		return acquisition.Movie{}, problem(503, "provider_unavailable", "TMDb metadata is unavailable")
	}
	record, ok := doc.(metadata.FetchResult)
	if !ok {
		return acquisition.Movie{}, problem(503, "provider_unavailable", "TMDb returned invalid movie metadata")
	}
	data, ok := record.Record.(*tmdb.Movie)
	if !ok || data == nil || strings.TrimSpace(data.Title) == "" {
		return acquisition.Movie{}, problem(503, "provider_unavailable", "TMDb returned invalid movie metadata")
	}
	year := data.Year()
	if year == 0 {
		return acquisition.Movie{}, problem(422, "validation_failed", "TMDb has no release year for this movie")
	}
	found := acquisition.Movie{ID: metadataID, Title: strings.TrimSpace(data.Title), Year: year, ExternalIDs: []string{metadataID}}
	if data.Runtime > 0 {
		found.RuntimeMinutes = &data.Runtime
	}
	imdb := data.ExternalIDs.IMDbID
	if imdb == "" {
		imdb = data.IMDbID
	}
	if externalID := libraryadoption.ExternalID("imdb:" + imdb); externalID != "" {
		found.ExternalIDs = append(found.ExternalIDs, externalID)
	}
	return found, nil
}
