package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// metadataSourceBackend reports the metadata sources in use (MET-096).
type metadataSourceBackend interface {
	ListMetadataSources(context.Context) (gen.MetadataSources, error)
}

func (s *server) ListMetadataSources(ctx context.Context, _ gen.ListMetadataSourcesRequestObject) (gen.ListMetadataSourcesResponseObject, error) {
	backend, ok := s.backend.(metadataSourceBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Metadata sources are unavailable."}
	}
	body, err := backend.ListMetadataSources(ctx)
	return gen.ListMetadataSources200JSONResponse(body), err
}
