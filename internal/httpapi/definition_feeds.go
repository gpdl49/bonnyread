package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// DefinitionFeedBackend manages runtime-fetched indexer definition feeds
// (03-acquisition §4, OPN-001).
type DefinitionFeedBackend interface {
	ListDefinitionFeeds(context.Context) ([]gen.DefinitionFeed, error)
	UpdateDefinitionFeedPin(context.Context, string, string, gen.DefinitionFeedPin) (gen.DefinitionFeed, error)
	UpdateDefinitionFeed(context.Context, string, string, gen.DefinitionFeedUpdate) (gen.DefinitionFeed, error)
	RefreshDefinitionFeed(context.Context, string) (gen.DefinitionFeed, error)
}

func (s *server) definitionFeedBackend() (DefinitionFeedBackend, error) {
	backend, ok := s.backend.(DefinitionFeedBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage indexer definition feeds."}
	}
	return backend, nil
}

func (s *server) ListDefinitionFeeds(ctx context.Context, _ gen.ListDefinitionFeedsRequestObject) (gen.ListDefinitionFeedsResponseObject, error) {
	backend, err := s.definitionFeedBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListDefinitionFeeds(ctx)
	return gen.ListDefinitionFeeds200JSONResponse(body), err
}

func (s *server) UpdateDefinitionFeedPin(ctx context.Context, req gen.UpdateDefinitionFeedPinRequestObject) (gen.UpdateDefinitionFeedPinResponseObject, error) {
	backend, err := s.definitionFeedBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.UpdateDefinitionFeedPin(ctx, req.Feed, req.Params.IfMatch, *req.Body)
	return gen.UpdateDefinitionFeedPin202JSONResponse(body), err
}

func (s *server) UpdateDefinitionFeed(ctx context.Context, req gen.UpdateDefinitionFeedRequestObject) (gen.UpdateDefinitionFeedResponseObject, error) {
	backend, err := s.definitionFeedBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.UpdateDefinitionFeed(ctx, req.Feed, req.Params.IfMatch, *req.Body)
	return gen.UpdateDefinitionFeed202JSONResponse(body), err
}

func (s *server) RefreshDefinitionFeed(ctx context.Context, req gen.RefreshDefinitionFeedRequestObject) (gen.RefreshDefinitionFeedResponseObject, error) {
	backend, err := s.definitionFeedBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.RefreshDefinitionFeed(ctx, req.Feed)
	return gen.RefreshDefinitionFeed202JSONResponse(body), err
}
