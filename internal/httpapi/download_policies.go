package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// downloadPoliciesBackend serves the download policy engine's settings and
// history (05-downloads §8, §9).
type downloadPoliciesBackend interface {
	GetDownloadPolicies(context.Context) (gen.DownloadPolicies, error)
	ReplaceDownloadPolicies(context.Context, gen.DownloadPolicies) (gen.DownloadPolicies, error)
	GetFileContentPolicies(context.Context) (gen.FileContentPolicies, error)
	ReplaceFileContentPolicies(context.Context, gen.FileContentPolicies) (gen.FileContentPolicies, error)
	ListDownloadEvents(context.Context, string) (gen.DownloadEvents, error)
	GetImportReasonPolicies(context.Context) (gen.ImportReasonPolicies, error)
	ReplaceImportReasonPolicies(context.Context, gen.ImportReasonPoliciesInput) (gen.ImportReasonPolicies, error)
}

func (s *server) downloadPoliciesBackend() (downloadPoliciesBackend, error) {
	backend, ok := s.backend.(downloadPoliciesBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Download policies are unavailable."}
	}
	return backend, nil
}

func (s *server) GetDownloadPolicies(ctx context.Context, _ gen.GetDownloadPoliciesRequestObject) (gen.GetDownloadPoliciesResponseObject, error) {
	backend, err := s.downloadPoliciesBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetDownloadPolicies(ctx)
	return gen.GetDownloadPolicies200JSONResponse(body), err
}

func (s *server) ReplaceDownloadPolicies(ctx context.Context, req gen.ReplaceDownloadPoliciesRequestObject) (gen.ReplaceDownloadPoliciesResponseObject, error) {
	backend, err := s.downloadPoliciesBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceDownloadPolicies(ctx, *req.Body)
	return gen.ReplaceDownloadPolicies200JSONResponse(body), err
}

func (s *server) GetFileContentPolicies(ctx context.Context, _ gen.GetFileContentPoliciesRequestObject) (gen.GetFileContentPoliciesResponseObject, error) {
	backend, err := s.downloadPoliciesBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetFileContentPolicies(ctx)
	return gen.GetFileContentPolicies200JSONResponse(body), err
}

func (s *server) ReplaceFileContentPolicies(ctx context.Context, req gen.ReplaceFileContentPoliciesRequestObject) (gen.ReplaceFileContentPoliciesResponseObject, error) {
	backend, err := s.downloadPoliciesBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceFileContentPolicies(ctx, *req.Body)
	return gen.ReplaceFileContentPolicies200JSONResponse(body), err
}

func (s *server) ListDownloadEvents(ctx context.Context, req gen.ListDownloadEventsRequestObject) (gen.ListDownloadEventsResponseObject, error) {
	backend, err := s.downloadPoliciesBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListDownloadEvents(ctx, req.DownloadId.String())
	return gen.ListDownloadEvents200JSONResponse(body), err
}

func (s *server) GetImportReasonPolicies(ctx context.Context, _ gen.GetImportReasonPoliciesRequestObject) (gen.GetImportReasonPoliciesResponseObject, error) {
	backend, err := s.downloadPoliciesBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetImportReasonPolicies(ctx)
	return gen.GetImportReasonPolicies200JSONResponse(body), err
}

func (s *server) ReplaceImportReasonPolicies(ctx context.Context, req gen.ReplaceImportReasonPoliciesRequestObject) (gen.ReplaceImportReasonPoliciesResponseObject, error) {
	backend, err := s.downloadPoliciesBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceImportReasonPolicies(ctx, *req.Body)
	return gen.ReplaceImportReasonPolicies200JSONResponse(body), err
}
