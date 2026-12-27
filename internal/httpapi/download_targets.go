package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// downloadTargetsBackend serves the per-target queue, history and
// redownload (DLD-048).
type downloadTargetsBackend interface {
	ListDownloadTargets(context.Context, gen.ListDownloadTargetsParams) (gen.DownloadTargetPage, error)
	RedownloadDownloadTarget(context.Context, int64) (gen.DownloadTargetRedownload, error)
}

func (s *server) downloadTargetsBackend() (downloadTargetsBackend, error) {
	backend, ok := s.backend.(downloadTargetsBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Download targets are unavailable."}
	}
	return backend, nil
}

func (s *server) ListDownloadTargets(ctx context.Context, req gen.ListDownloadTargetsRequestObject) (gen.ListDownloadTargetsResponseObject, error) {
	backend, err := s.downloadTargetsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListDownloadTargets(ctx, req.Params)
	return gen.ListDownloadTargets200JSONResponse(body), err
}

func (s *server) RedownloadDownloadTarget(ctx context.Context, req gen.RedownloadDownloadTargetRequestObject) (gen.RedownloadDownloadTargetResponseObject, error) {
	backend, err := s.downloadTargetsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.RedownloadDownloadTarget(ctx, req.TargetId)
	return gen.RedownloadDownloadTarget202JSONResponse(body), err
}
