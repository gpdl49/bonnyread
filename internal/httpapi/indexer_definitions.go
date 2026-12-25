package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// IndexerDefinitionBackend manages the Cardigann definition feed
// (03-acquisition §4, OPN-001).
type IndexerDefinitionBackend interface {
	GetIndexerDefinitionFeed(context.Context) (gen.IndexerDefinitionFeed, error)
	UpdateIndexerDefinitionPin(context.Context, string, gen.IndexerDefinitionPin) (gen.IndexerDefinitionFeed, error)
	ActivateIndexerDefinitionSet(context.Context, string) (gen.IndexerDefinitionFeed, error)
}

func (s *server) indexerDefinitionBackend() (IndexerDefinitionBackend, error) {
	backend, ok := s.backend.(IndexerDefinitionBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage indexer definitions."}
	}
	return backend, nil
}

func (s *server) GetIndexerDefinitionFeed(ctx context.Context, _ gen.GetIndexerDefinitionFeedRequestObject) (gen.GetIndexerDefinitionFeedResponseObject, error) {
	backend, err := s.indexerDefinitionBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetIndexerDefinitionFeed(ctx)
	return gen.GetIndexerDefinitionFeed200JSONResponse(body), err
}

func (s *server) UpdateIndexerDefinitionPin(ctx context.Context, req gen.UpdateIndexerDefinitionPinRequestObject) (gen.UpdateIndexerDefinitionPinResponseObject, error) {
	backend, err := s.indexerDefinitionBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.UpdateIndexerDefinitionPin(ctx, req.Params.IfMatch, *req.Body)
	return gen.UpdateIndexerDefinitionPin202JSONResponse(body), err
}

func (s *server) ActivateIndexerDefinitionSet(ctx context.Context, req gen.ActivateIndexerDefinitionSetRequestObject) (gen.ActivateIndexerDefinitionSetResponseObject, error) {
	backend, err := s.indexerDefinitionBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ActivateIndexerDefinitionSet(ctx, req.Commit)
	return gen.ActivateIndexerDefinitionSet200JSONResponse(body), err
}
