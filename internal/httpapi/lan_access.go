package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// lanAccessBackend serves "Allow access from other devices" (DEP-003).
type lanAccessBackend interface {
	GetLanAccess(context.Context) (gen.LanAccess, error)
	ReplaceLanAccess(context.Context, gen.LanAccessInput) (gen.LanAccess, error)
}

func (s *server) lanAccessBackend() (lanAccessBackend, error) {
	backend, ok := s.backend.(lanAccessBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage LAN access."}
	}
	return backend, nil
}

func (s *server) GetLanAccess(ctx context.Context, _ gen.GetLanAccessRequestObject) (gen.GetLanAccessResponseObject, error) {
	backend, err := s.lanAccessBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetLanAccess(ctx)
	return gen.GetLanAccess200JSONResponse(body), err
}

func (s *server) ReplaceLanAccess(ctx context.Context, req gen.ReplaceLanAccessRequestObject) (gen.ReplaceLanAccessResponseObject, error) {
	backend, err := s.lanAccessBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceLanAccess(ctx, *req.Body)
	return gen.ReplaceLanAccess200JSONResponse(body), err
}
