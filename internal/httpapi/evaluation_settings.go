package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type evaluationBackend interface {
	ListQualitySizes(context.Context) (gen.QualitySizes, error)
	ReplaceQualitySize(context.Context, string, gen.QualitySizeInput) (gen.QualitySize, error)
	GetFreeSpaceSettings(context.Context) (gen.FreeSpaceSettings, error)
	ReplaceFreeSpaceSettings(context.Context, gen.FreeSpaceSettings) (gen.FreeSpaceSettings, error)
	ListReleaseDecisions(context.Context, string, gen.ListReleaseDecisionsParams) (gen.ReleaseDecisionPage, error)
}

func (s *server) evaluationBackend() (evaluationBackend, error) {
	backend, ok := s.backend.(evaluationBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage evaluation settings or history."}
	}
	return backend, nil
}

func (s *server) ListQualitySizes(ctx context.Context, _ gen.ListQualitySizesRequestObject) (gen.ListQualitySizesResponseObject, error) {
	backend, err := s.evaluationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListQualitySizes(ctx)
	return gen.ListQualitySizes200JSONResponse(body), err
}

func (s *server) ReplaceQualitySize(ctx context.Context, req gen.ReplaceQualitySizeRequestObject) (gen.ReplaceQualitySizeResponseObject, error) {
	backend, err := s.evaluationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceQualitySize(ctx, req.QualityId, *req.Body)
	return gen.ReplaceQualitySize200JSONResponse(body), err
}

func (s *server) GetFreeSpaceSettings(ctx context.Context, _ gen.GetFreeSpaceSettingsRequestObject) (gen.GetFreeSpaceSettingsResponseObject, error) {
	backend, err := s.evaluationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetFreeSpaceSettings(ctx)
	return gen.GetFreeSpaceSettings200JSONResponse(body), err
}

func (s *server) ReplaceFreeSpaceSettings(ctx context.Context, req gen.ReplaceFreeSpaceSettingsRequestObject) (gen.ReplaceFreeSpaceSettingsResponseObject, error) {
	backend, err := s.evaluationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceFreeSpaceSettings(ctx, *req.Body)
	return gen.ReplaceFreeSpaceSettings200JSONResponse(body), err
}

func (s *server) ListReleaseDecisions(ctx context.Context, req gen.ListReleaseDecisionsRequestObject) (gen.ListReleaseDecisionsResponseObject, error) {
	backend, err := s.evaluationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListReleaseDecisions(ctx, req.ItemId, req.Params)
	return gen.ListReleaseDecisions200JSONResponse(body), err
}
