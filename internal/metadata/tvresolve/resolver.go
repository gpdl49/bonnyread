// Package tvresolve maps TMDb TV requests to canonical TVDB series (MET-103).
package tvresolve

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/metadata"
	"github.com/gpdl49/bonnyread/internal/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/metadata/tvdb"
)

// SelectionRequired tells the caller to ask an administrator to pick a series.
// An empty candidate list means the administrator needs to look up the series.
type SelectionRequired struct {
	Candidates []metadata.Candidate
}

func (*SelectionRequired) Error() string { return "a TVDB series must be selected manually" }

// Resolve returns a TVDB series using TMDb's explicit TVDB ID or a unique
// TVDB series match for the IMDb title ID. Provider failures remain retryable
// errors, while an unresolved or ambiguous mapping requires manual selection.
func Resolve(ctx context.Context, source metadata.Fetcher, target metadata.Searcher, series metadata.Ref) (metadata.Ref, error) {
	if series.Source != tmdb.SourceID || series.Kind != metadata.Series || !canonicalID(series.ID) {
		return metadata.Ref{}, errors.New("TV resolution requires a TMDb series reference")
	}
	doc, err := source.Fetch(ctx, series, metadata.FetchOpts{})
	if err != nil {
		return metadata.Ref{}, err
	}
	result, ok := doc.(metadata.FetchResult)
	if !ok || result.NotModified {
		return metadata.Ref{}, errors.New("TMDb returned no series document")
	}
	data, ok := result.Record.(*tmdb.TV)
	if !ok || data == nil || strconv.FormatInt(data.ID, 10) != series.ID {
		return metadata.Ref{}, errors.New("TMDb returned a different series document")
	}
	if id := data.ExternalIDs.TVDBID; id > 0 {
		return metadata.Ref{Source: tvdb.SourceID, Kind: metadata.Series, ID: strconv.FormatInt(id, 10)}, nil
	}
	imdbID := data.ExternalIDs.IMDbID
	digits, hasPrefix := strings.CutPrefix(imdbID, "tt")
	if !hasPrefix || strings.Trim(digits, "0") == "" || strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return metadata.Ref{}, &SelectionRequired{}
	}
	matches, err := target.Search(ctx, metadata.Query{RemoteID: imdbID})
	if errors.Is(err, metadata.ErrNotFound) {
		return metadata.Ref{}, &SelectionRequired{}
	}
	if err != nil {
		return metadata.Ref{}, err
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
		return candidates[0].Ref, nil
	}
	return metadata.Ref{}, &SelectionRequired{Candidates: candidates}
}

func canonicalID(id string) bool {
	value, err := strconv.ParseInt(id, 10, 64)
	return err == nil && value > 0 && strconv.FormatInt(value, 10) == id
}
