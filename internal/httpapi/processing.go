package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// processingBackend serves the external processing hold (05-downloads §11,
// DLD-075–DLD-081).
type processingBackend interface {
	GetProcessingRules(context.Context) (gen.ProcessingRules, error)
	ReplaceProcessingRules(context.Context, gen.ProcessingRules) (gen.ProcessingRules, error)
	GetDownloadProcessing(context.Context, string) (gen.ProcessingHold, error)
	ResolveDownloadProcessing(context.Context, string, gen.ProcessingCallback) (gen.ProcessingHold, error)
}

func (s *server) processingBackend() (processingBackend, error) {
	backend, ok := s.backend.(processingBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Processing holds are unavailable."}
	}
	return backend, nil
}

func (s *server) GetProcessingRules(ctx context.Context, _ gen.GetProcessingRulesRequestObject) (gen.GetProcessingRulesResponseObject, error) {
	backend, err := s.processingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetProcessingRules(ctx)
	return gen.GetProcessingRules200JSONResponse(body), err
}

func (s *server) ReplaceProcessingRules(ctx context.Context, req gen.ReplaceProcessingRulesRequestObject) (gen.ReplaceProcessingRulesResponseObject, error) {
	backend, err := s.processingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceProcessingRules(ctx, *req.Body)
	return gen.ReplaceProcessingRules200JSONResponse(body), err
}

func (s *server) GetDownloadProcessing(ctx context.Context, req gen.GetDownloadProcessingRequestObject) (gen.GetDownloadProcessingResponseObject, error) {
	backend, err := s.processingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetDownloadProcessing(ctx, req.DownloadId.String())
	return gen.GetDownloadProcessing200JSONResponse(body), err
}

func (s *server) ResolveDownloadProcessing(ctx context.Context, req gen.ResolveDownloadProcessingRequestObject) (gen.ResolveDownloadProcessingResponseObject, error) {
	backend, err := s.processingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ResolveDownloadProcessing(ctx, req.DownloadId.String(), *req.Body)
	return gen.ResolveDownloadProcessing200JSONResponse(body), err
}
