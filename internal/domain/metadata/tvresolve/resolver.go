// Package tvresolve maps TMDb TV requests to canonical TVDB series (MET-103).
package tvresolve

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
)

// SelectionRequired tells the caller to ask an administrator to pick a series.
// An empty candidate list means the administrator needs to look up the series.
type SelectionRequired struct {
	Candidates []metadata.Candidate
}

func (*SelectionRequired) Error() string { return "a TVDB series must be selected manually" }

// Resolution carries a canonical series and its optional IMDb catalog link.
type Resolution struct {
	Ref    metadata.Ref
	IMDbID string
}

// Resolve returns a TVDB series using TMDb's explicit TVDB ID or a unique
// TVDB series match for the IMDb title ID. Provider failures remain retryable
// errors, while an unresolved or ambiguous mapping requires manual selection.
func Resolve(ctx context.Context, source metadata.Fetcher, target metadata.Searcher, series metadata.Ref) (Resolution, error) {
	if series.Source != tmdb.SourceID || series.Kind != metadata.Series || !canonicalID(series.ID) {
		return Resolution{}, errors.New("TV resolution requires a TMDb series reference")
	}
	doc, err := source.Fetch(ctx, series, metadata.FetchOpts{})
	if err != nil {
		return Resolution{}, err
	}
	result, ok := doc.(metadata.FetchResult)
	if !ok || result.NotModified {
		return Resolution{}, errors.New("TMDb returned no series document")
	}
	data, ok := result.Record.(*tmdb.TV)
	if !ok || data == nil || strconv.FormatInt(data.ID, 10) != series.ID {
		return Resolution{}, errors.New("TMDb returned a different series document")
	}
	ids := data.Enrichment().ExternalIDs
	imdbID := ids.IMDbID
	digits, hasPrefix := strings.CutPrefix(imdbID, "tt")
	if !hasPrefix || strings.Trim(digits, "0") == "" || strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		imdbID = ""
	}
	if ids.TVDBID > 0 {
		ref := metadata.Ref{Source: tvdb.SourceID, Kind: metadata.Series, ID: strconv.FormatInt(ids.TVDBID, 10)}
		return Resolution{Ref: ref, IMDbID: imdbID}, nil
	}
	if imdbID == "" {
		return Resolution{}, &SelectionRequired{}
	}
	matches, err := target.Search(ctx, metadata.Query{RemoteID: imdbID})
	if errors.Is(err, metadata.ErrNotFound) {
		return Resolution{}, &SelectionRequired{}
	}
	if err != nil {
		return Resolution{}, err
	}
	var candidates []metadata.Candidate
	seen := make(map[metadata.Ref]bool)
	for _, match := range matches {
		ref := match.Ref
		if ref.Source == tvdb.SourceID && ref.Kind == metadata.Series && canonicalID(ref.ID) && !seen[ref] {
			candidates = append(candidates, match)
			seen[ref] = true
		}
	}
	if len(candidates) == 1 {
		return Resolution{Ref: candidates[0].Ref, IMDbID: imdbID}, nil
	}
	return Resolution{}, &SelectionRequired{Candidates: candidates}
}

func canonicalID(id string) bool {
	value, err := strconv.ParseInt(id, 10, 64)
	return err == nil && value > 0 && strconv.FormatInt(value, 10) == id
}
