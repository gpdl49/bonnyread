package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// NativeIndexerDriverBackend lists the native tracker drivers
// (03-acquisition §2.3).
type NativeIndexerDriverBackend interface {
	ListNativeIndexerDrivers(context.Context) ([]gen.NativeIndexerDriver, error)
}

func (s *server) ListNativeIndexerDrivers(ctx context.Context, _ gen.ListNativeIndexerDriversRequestObject) (gen.ListNativeIndexerDriversResponseObject, error) {
	backend, ok := s.backend.(NativeIndexerDriverBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not list native indexer drivers."}
	}
	body, err := backend.ListNativeIndexerDrivers(ctx)
	return gen.ListNativeIndexerDrivers200JSONResponse(body), err
}
