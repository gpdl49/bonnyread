package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type downloadPathMappingsBackend interface {
	GetDownloadPathMappings(context.Context) (gen.DownloadPathMappings, error)
	ReplaceDownloadPathMappings(context.Context, gen.DownloadPathMappings) (gen.DownloadPathMappings, error)
}

func (s *server) downloadPathMappingsBackend() (downloadPathMappingsBackend, error) {
	backend, ok := s.backend.(downloadPathMappingsBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Remote path mappings are unavailable."}
	}
	return backend, nil
}

func (s *server) GetDownloadPathMappings(ctx context.Context, _ gen.GetDownloadPathMappingsRequestObject) (gen.GetDownloadPathMappingsResponseObject, error) {
	backend, err := s.downloadPathMappingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetDownloadPathMappings(ctx)
	return gen.GetDownloadPathMappings200JSONResponse(body), err
}

func (s *server) ReplaceDownloadPathMappings(ctx context.Context, req gen.ReplaceDownloadPathMappingsRequestObject) (gen.ReplaceDownloadPathMappingsResponseObject, error) {
	backend, err := s.downloadPathMappingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceDownloadPathMappings(ctx, *req.Body)
	return gen.ReplaceDownloadPathMappings200JSONResponse(body), err
}
