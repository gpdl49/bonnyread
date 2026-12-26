package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type metadataWriterBackend interface {
	GetMetadataWriterSettings(context.Context) (gen.MetadataWriterSettings, error)
	ReplaceMetadataWriterSettings(context.Context, gen.MetadataWriterSettings) (gen.MetadataWriterSettings, error)
}

func (s *server) metadataWriterBackend() (metadataWriterBackend, error) {
	backend, ok := s.backend.(metadataWriterBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage metadata writers."}
	}
	return backend, nil
}

func (s *server) GetMetadataWriterSettings(ctx context.Context, _ gen.GetMetadataWriterSettingsRequestObject) (gen.GetMetadataWriterSettingsResponseObject, error) {
	backend, err := s.metadataWriterBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetMetadataWriterSettings(ctx)
	return gen.GetMetadataWriterSettings200JSONResponse(body), err
}

func (s *server) ReplaceMetadataWriterSettings(ctx context.Context, req gen.ReplaceMetadataWriterSettingsRequestObject) (gen.ReplaceMetadataWriterSettingsResponseObject, error) {
	backend, err := s.metadataWriterBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceMetadataWriterSettings(ctx, *req.Body)
	return gen.ReplaceMetadataWriterSettings200JSONResponse(body), err
}
