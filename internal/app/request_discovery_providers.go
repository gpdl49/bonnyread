package app

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvresolve"
	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
)

func (app *App) searchRequestMetadata(ctx context.Context, kind, query string) ([]requestpolicy.DiscoveryCandidate, error) {
	page, err := app.metadataSources.TMDb().SearchTV(ctx, query, 1)
	if err != nil {
		return nil, tvProviderProblem(err)
	}
	candidates := make([]requestpolicy.DiscoveryCandidate, 0, len(page.Results))
	for _, result := range page.Results {
		candidates = append(candidates, requestpolicy.DiscoveryCandidate{ID: result.ID, Title: result.Name, Year: result.Year()})
	}
	return candidates, nil
}

func (app *App) resolveRequestMetadata(ctx context.Context, kind, id string) (requestpolicy.DiscoveryReference, bool, error) {
	resolved, err := tvresolve.Resolve(ctx, app.metadataSources.TMDb(), app.metadataSources.TVDB(), metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Series, ID: id})
	if _, ok := errors.AsType[*tvresolve.SelectionRequired](err); ok {
		return requestpolicy.DiscoveryReference{}, true, nil
	}
	if err != nil {
		return requestpolicy.DiscoveryReference{}, false, tvProviderProblem(err)
	}
	return requestpolicy.DiscoveryReference{Provider: string(resolved.Ref.Source), Namespace: string(metadata.Series), ID: resolved.Ref.ID}, false, nil
}
