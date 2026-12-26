package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type recycleBinBackend interface {
	GetRecycleBinSettings(context.Context) (gen.RecycleBinSettings, error)
	ReplaceRecycleBinSettings(context.Context, gen.RecycleBinSettings) (gen.RecycleBinSettings, error)
}

func (s *server) recycleBinBackend() (recycleBinBackend, error) {
	backend, ok := s.backend.(recycleBinBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage a recycle bin."}
	}
	return backend, nil
}

func (s *server) GetRecycleBinSettings(ctx context.Context, _ gen.GetRecycleBinSettingsRequestObject) (gen.GetRecycleBinSettingsResponseObject, error) {
	backend, err := s.recycleBinBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetRecycleBinSettings(ctx)
	return gen.GetRecycleBinSettings200JSONResponse(body), err
}

func (s *server) ReplaceRecycleBinSettings(ctx context.Context, req gen.ReplaceRecycleBinSettingsRequestObject) (gen.ReplaceRecycleBinSettingsResponseObject, error) {
	backend, err := s.recycleBinBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceRecycleBinSettings(ctx, *req.Body)
	return gen.ReplaceRecycleBinSettings200JSONResponse(body), err
}
