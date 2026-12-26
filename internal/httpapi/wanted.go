package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// WantedBackend answers the derived library queries (02-domain-model.md
// §2.12). Implementations apply the caller's library scope.
type WantedBackend interface {
	ListWantedMissing(context.Context, gen.ListWantedMissingParams) (gen.WantedPage, error)
	ListWantedCutoffUnmet(context.Context, gen.ListWantedCutoffUnmetParams) (gen.WantedPage, error)
	GetLibraryAvailability(context.Context, gen.GetLibraryAvailabilityParams) (gen.Availability, error)
}

func (s *server) wantedBackend() (WantedBackend, error) {
	backend, ok := s.backend.(WantedBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not answer wanted queries."}
	}
	return backend, nil
}

func (s *server) ListWantedMissing(ctx context.Context, req gen.ListWantedMissingRequestObject) (gen.ListWantedMissingResponseObject, error) {
	backend, err := s.wantedBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListWantedMissing(ctx, req.Params)
	return gen.ListWantedMissing200JSONResponse(body), err
}

func (s *server) ListWantedCutoffUnmet(ctx context.Context, req gen.ListWantedCutoffUnmetRequestObject) (gen.ListWantedCutoffUnmetResponseObject, error) {
	backend, err := s.wantedBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListWantedCutoffUnmet(ctx, req.Params)
	return gen.ListWantedCutoffUnmet200JSONResponse(body), err
}

func (s *server) GetLibraryAvailability(ctx context.Context, req gen.GetLibraryAvailabilityRequestObject) (gen.GetLibraryAvailabilityResponseObject, error) {
	backend, err := s.wantedBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetLibraryAvailability(ctx, req.Params)
	return gen.GetLibraryAvailability200JSONResponse(body), err
}
