package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// IndexerCaptchaBackend presents and answers Cardigann login captchas
// (03-acquisition ACQ-122).
type IndexerCaptchaBackend interface {
	GetIndexerCaptcha(context.Context, string) (gen.IndexerCaptcha, error)
	SolveIndexerCaptcha(context.Context, string, string) (gen.Indexer, string, error)
}

func (s *server) indexerCaptchaBackend() (IndexerCaptchaBackend, error) {
	backend, ok := s.backend.(IndexerCaptchaBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not handle indexer captchas."}
	}
	return backend, nil
}

func (s *server) GetIndexerCaptcha(ctx context.Context, req gen.GetIndexerCaptchaRequestObject) (gen.GetIndexerCaptchaResponseObject, error) {
	backend, err := s.indexerCaptchaBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetIndexerCaptcha(ctx, req.IndexerId.String())
	return gen.GetIndexerCaptcha200JSONResponse(body), err
}

func (s *server) SolveIndexerCaptcha(ctx context.Context, req gen.SolveIndexerCaptchaRequestObject) (gen.SolveIndexerCaptchaResponseObject, error) {
	backend, err := s.indexerCaptchaBackend()
	if err != nil {
		return nil, err
	}
	body, tag, err := backend.SolveIndexerCaptcha(ctx, req.IndexerId.String(), req.Body.Answer)
	return gen.SolveIndexerCaptcha200JSONResponse{Body: body, Headers: gen.SolveIndexerCaptcha200ResponseHeaders{ETag: &tag}}, err
}
